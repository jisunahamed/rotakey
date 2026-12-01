package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

var businessKeyHash = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")

type businessUserKey struct {
	UserID, ExternalID, Hash, Status string
	Cipher                           []byte
	Expires                          *time.Time
}

func (s *Server) findBusinessKey(ctx context.Context, business, external, hash string) (businessUserKey, error) {
	var k businessUserKey
	e := s.db.QueryRow(ctx, `SELECT u.id,u.external_id,k.hash,k.status,k.secret_cipher,k.expires_at
 FROM business_keys k JOIN business_users u ON u.id=k.user_id AND u.business_id=k.business_id
 WHERE k.business_id=$1 AND (($3<>'' AND k.hash=$3) OR ($3='' AND u.external_id=$2 AND k.status IN ('active','disabled','revocation_pending')))`, business, external, hash).Scan(&k.UserID, &k.ExternalID, &k.Hash, &k.Status, &k.Cipher, &k.Expires)
	return k, e
}

func businessManagementPath(p string) bool {
	for _, prefix := range []string{"v1/keys", "v1/users", "v1/usage", "v1/requests", "v1/workspaces", "v1/guardrails", "v1/presets", "v1/activity", "v1/management/manifest"} {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}

func (s *Server) handleBusinessManagement(w http.ResponseWriter, r *http.Request, b businessProfile, p string) {
	parts := strings.Split(p, "/")
	switch {
	case p == "v1/byok":
		s.businessBYOKConfig(w, r, b)
		return
	case p == "v1/keys" && r.Method == "POST":
		s.provisionBusinessKey(w, r, b, "")
		return
	case p == "v1/keys" && r.Method == "GET":
		s.listBusinessKeys(w, r, b)
		return
	case len(parts) == 3 && parts[1] == "keys" && businessKeyHash.MatchString(parts[2]):
		s.manageBusinessKey(w, r, b, parts[2])
		return
	case p == "v1/users" && r.Method == "GET":
		s.listBusinessUsers(w, r, b.ID)
		return
	case len(parts) == 3 && parts[1] == "users" && r.Method == "GET":
		s.getBusinessUser(w, r, b.ID, parts[2])
		return
	case len(parts) == 4 && parts[1] == "users" && parts[3] == "rotate-key" && r.Method == "POST":
		s.provisionBusinessKey(w, r, b, parts[2])
		return
	case len(parts) == 4 && parts[1] == "requests" && parts[3] == "usage" && r.Method == "GET":
		s.getBusinessUsage(w, r, b.ID, parts[2])
		return
	case p == "v1/usage" && r.Method == "GET":
		s.businessUsageList(w, r, b.ID)
		return
	case p == "v1/management/manifest" && r.Method == "GET":
		writeJSON(w, 200, map[string]any{
			"workspace_id": b.Workspace, "workspace_writes": b.Writes, "workspace_operations": businessWorkspaceRoutes,
			"key_operations": []string{"POST /v1/keys", "GET /v1/keys", "GET /v1/keys/{hash}", "PATCH /v1/keys/{hash}", "DELETE /v1/keys/{hash}"},
			"rotakey_operations": []string{"GET /v1/users", "GET /v1/users/{external_user_id}", "POST /v1/users/{external_user_id}/rotate-key", "GET /v1/usage", "GET /v1/requests/{request_id}/usage",
				"PUT /v1/byok", "GET /v1/byok", "DELETE /v1/byok", "PUT /v1/catalog/webhook", "GET /v1/catalog/webhook", "DELETE /v1/catalog/webhook"},
		})
		return
	}
	s.manageBusinessWorkspace(w, r, b, p)
}

type businessProvision struct {
	ExternalID  string     `json:"external_user_id"`
	Name        string     `json:"name"`
	Limit       float64    `json:"limit"`
	Reset       string     `json:"limit_reset,omitempty"`
	Expires     *time.Time `json:"expires_at,omitempty"`
	IncludeBYOK *bool      `json:"include_byok_in_limit,omitempty"`
}

func validBusinessExternalID(id string) bool {
	return validBusinessPath(id) && len(id) <= 180 && !strings.ContainsAny(id, "/ \r\n\t")
}

func validBusinessLimit(v float64) bool { return v > 0 && !math.IsInf(v, 0) && !math.IsNaN(v) }

func (s *Server) provisionBusinessKey(w http.ResponseWriter, r *http.Request, b businessProfile, rotate string) {
	var in businessProvision
	if decodeJSON(w, r, 32<<10, &in) != nil {
		return
	}
	if rotate != "" {
		if in.ExternalID != "" && in.ExternalID != rotate {
			writeError(w, 400, "invalid_user", "The user IDs must match.")
			return
		}
		in.ExternalID = rotate
	}
	if !validBusinessExternalID(in.ExternalID) || !validBusinessLimit(in.Limit) || len(in.Name) > 100 || (in.Expires != nil && !in.Expires.After(time.Now())) {
		writeError(w, 400, "invalid_key_request", "Provide a valid external user ID, positive USD limit and optional future expiry.")
		return
	}
	if in.Reset != "" && in.Reset != "daily" && in.Reset != "weekly" && in.Reset != "monthly" {
		writeError(w, 400, "invalid_limit_reset", "Use daily, weekly or monthly.")
		return
	}
	idem := r.Header.Get("Idempotency-Key")
	if len(idem) < 8 || len(idem) > 200 {
		writeError(w, 400, "idempotency_key_required", "Send a stable Idempotency-Key of 8 to 200 characters.")
		return
	}
	idemHash := hashAPIKey(idem)
	payloadHash := hashAPIKey(string(encodeBusinessJSON([]any{rotate, in})))
	ctx := r.Context()
	tx, e := s.db.Begin(ctx)
	if e != nil {
		businessDBError(w)
		return
	}
	defer tx.Rollback(ctx)
	userID, e := newID("bu")
	if e != nil {
		businessDBError(w)
		return
	}
	if rotate == "" {
		if _, e = tx.Exec(ctx, `INSERT INTO business_users(id,business_id,external_id) VALUES($1,$2,$3) ON CONFLICT(business_id,external_id) DO NOTHING`, userID, b.ID, in.ExternalID); e != nil {
			businessDBError(w)
			return
		}
	}
	if e = tx.QueryRow(ctx, `SELECT id FROM business_users WHERE business_id=$1 AND external_id=$2 FOR UPDATE`, b.ID, in.ExternalID).Scan(&userID); e != nil {
		businessNotFound(w)
		return
	}
	var state string
	var recordedHash, replay []byte
	var fresh bool
	e = tx.QueryRow(ctx, `SELECT p.state,p.payload_hash,p.response_cipher,
 p.updated_at>NOW()-INTERVAL '24 hours' AND EXISTS (
 SELECT 1 FROM business_keys k WHERE k.business_id=p.business_id AND k.hash=p.key_hash AND k.status='active'
 AND (k.expires_at IS NULL OR k.expires_at>NOW()))
 FROM business_provisions p WHERE p.business_id=$1 AND p.idempotency_hash=$2`, b.ID, idemHash).Scan(&state, &recordedHash, &replay, &fresh)
	if e == nil {
		if !bytes.Equal(recordedHash, payloadHash) {
			writeError(w, 409, "idempotency_conflict", "This key was used for a different operation.")
			return
		}
		if state == "complete" && fresh && len(replay) > 0 {
			plain, e := s.vault.Decrypt(replay)
			if e != nil {
				businessDBError(w)
				return
			}
			writeBusinessRaw(w, 201, plain)
			return
		}
		if state == "creating" || state == "pending_reconciliation" {
			writeBusinessPending(w, userID)
			return
		}
		writeError(w, 409, "operation_closed", "This provisioning operation is closed. Check the user and use a new operation.")
		return
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		businessDBError(w)
		return
	}
	var oldHash string
	e = tx.QueryRow(ctx, `SELECT hash FROM business_keys WHERE user_id=$1 AND status IN ('active','disabled','revocation_pending')`, userID).Scan(&oldHash)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		businessDBError(w)
		return
	}
	if rotate == "" && oldHash != "" {
		writeJSON(w, 409, map[string]any{"error": map[string]string{"code": "user_key_exists", "message": "The user already has a current key."}, "user_id": userID, "external_user_id": in.ExternalID, "key_hash": oldHash})
		return
	}
	operation, e := newID("rotakey")
	if e != nil {
		businessDBError(w)
		return
	}
	inserted, e := tx.Exec(ctx, `INSERT INTO business_provisions(business_id,idempotency_hash,user_id,payload_hash,upstream_name,state) VALUES($1,$2,$3,$4,$5,'creating') ON CONFLICT DO NOTHING`, b.ID, idemHash, userID, payloadHash, operation)
	if e != nil {
		businessDBError(w)
		return
	}
	if inserted.RowsAffected() == 0 {
		writeError(w, 409, "provisioning_conflict", "A provisioning operation already exists. Retry with its original idempotency key.")
		return
	}
	if e = tx.Commit(ctx); e != nil {
		businessDBError(w)
		return
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 65*time.Second)
	defer cancel()
	if oldHash != "" && !s.revokeBusinessKey(work, b, oldHash) {
		s.setProvisionState(work, b.ID, idemHash, "failed")
		writeError(w, 503, "revocation_pending", "The old key revocation must settle before rotation can continue.")
		return
	}
	upstreamName := operation
	if in.Name != "" {
		upstreamName += " " + in.Name
	}
	payload := map[string]any{"name": upstreamName, "workspace_id": b.Workspace, "limit": in.Limit}
	if in.Reset != "" {
		payload["limit_reset"] = in.Reset
	}
	if in.Expires != nil {
		payload["expires_at"] = in.Expires.UTC()
	}
	if in.IncludeBYOK != nil {
		payload["include_byok_in_limit"] = *in.IncludeBYOK
	}
	status, body, e := s.businessManagement(work, b, "POST", "/v1/keys", nil, encodeBusinessJSON(payload))
	if e != nil || status >= 500 || status == 0 {
		s.setProvisionState(work, b.ID, idemHash, "pending_reconciliation")
		s.logBusiness(work, b.ID, "key.provision_pending", userID, 202)
		writeBusinessPending(w, userID)
		return
	}
	if status/100 != 2 {
		s.setProvisionState(work, b.ID, idemHash, "failed")
		s.logBusiness(work, b.ID, "key.provision_rejected", userID, status)
		writeError(w, status, "upstream_key_rejected", "OpenRouter rejected key creation. Check the workspace and management key permissions.")
		return
	}
	var created struct {
		Key  string `json:"key"`
		Data struct {
			Hash      string `json:"hash"`
			Workspace string `json:"workspace_id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &created) != nil || created.Key == "" || !businessKeyHash.MatchString(created.Data.Hash) || !strings.EqualFold(created.Data.Workspace, b.Workspace) {
		s.setProvisionState(work, b.ID, idemHash, "pending_reconciliation")
		writeBusinessPending(w, userID)
		return
	}
	response := map[string]json.RawMessage{}
	_ = json.Unmarshal(body, &response)
	response["user_id"] = encodeBusinessJSON(userID)
	response["external_user_id"] = encodeBusinessJSON(in.ExternalID)
	plain := encodeBusinessJSON(response)
	cipher, e := s.vault.Encrypt([]byte(created.Key))
	if e != nil {
		writeBusinessPending(w, userID)
		return
	}
	delivery, e := s.vault.Encrypt(plain)
	if e != nil {
		writeBusinessPending(w, userID)
		return
	}
	finish, e := s.db.Begin(work)
	if e != nil {
		writeBusinessPending(w, userID)
		return
	}
	defer finish.Rollback(work)
	_, e = finish.Exec(work, `INSERT INTO business_keys(business_id,hash,user_id,secret_cipher,status,spend_limit,expires_at) VALUES($1,$2,$3,$4,'active',$5,$6)`, b.ID, created.Data.Hash, userID, cipher, in.Limit, in.Expires)
	if e == nil {
		_, e = finish.Exec(work, `UPDATE business_provisions SET state='complete',response_cipher=$3,key_hash=$4,updated_at=NOW() WHERE business_id=$1 AND idempotency_hash=$2`, b.ID, idemHash, delivery, created.Data.Hash)
	}
	if e == nil {
		e = finish.Commit(work)
	}
	if e != nil {
		writeBusinessPending(w, userID)
		return
	}
	s.logBusiness(work, b.ID, "key.provisioned", userID, 201)
	writeBusinessRaw(w, 201, plain)
}

func writeBusinessPending(w http.ResponseWriter, userID string) {
	w.Header().Set("Retry-After", "10")
	writeJSON(w, 202, map[string]string{"status": "pending_reconciliation", "user_id": userID})
}
func writeBusinessRaw(w http.ResponseWriter, status int, data []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
func (s *Server) setProvisionState(ctx context.Context, business string, id []byte, state string) {
	_, _ = s.db.Exec(ctx, `UPDATE business_provisions SET state=$3,updated_at=NOW() WHERE business_id=$1 AND idempotency_hash=$2`, business, id, state)
}

func (s *Server) revokeBusinessKey(ctx context.Context, b businessProfile, hash string) bool {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	result, e := s.db.Exec(ctx, `UPDATE business_keys SET status='revocation_pending' WHERE business_id=$1 AND hash=$2 AND status IN ('active','disabled','revocation_pending')`, b.ID, hash)
	if e != nil {
		return false
	}
	if result.RowsAffected() == 0 {
		return true
	}
	status, _, e := s.businessManagement(ctx, b, "DELETE", "/v1/keys/"+url.PathEscape(hash), nil, nil)
	if e != nil || (status/100 != 2 && status != 404) {
		return false
	}
	_, e = s.db.Exec(ctx, `WITH revoked AS (
 UPDATE business_keys SET status='revoked' WHERE business_id=$1 AND hash=$2 AND status='revocation_pending' RETURNING hash
 ) UPDATE business_provisions SET response_cipher=NULL WHERE business_id=$1 AND key_hash IN (SELECT hash FROM revoked)`, b.ID, hash)
	if e == nil {
		s.logBusiness(ctx, b.ID, "key.revoked", hash, status)
	}
	return e == nil
}

func (s *Server) manageBusinessKey(w http.ResponseWriter, r *http.Request, b businessProfile, hash string) {
	path := "/v1/keys/" + hash
	k, e := s.findBusinessKey(r.Context(), b.ID, "", hash)
	if e != nil {
		businessNotFound(w)
		return
	}
	switch r.Method {
	case "DELETE":
		if !s.revokeBusinessKey(context.WithoutCancel(r.Context()), b, hash) {
			w.Header().Set("Retry-After", "30")
			writeJSON(w, 202, map[string]string{"status": "revocation_pending"})
			return
		}
		writeJSON(w, 200, map[string]any{"deleted": true})
		return
	case "GET":
		status, body, e := s.businessManagement(r.Context(), b, "GET", path, nil, nil)
		if e != nil {
			writeError(w, 502, "upstream_unavailable", "OpenRouter metadata is unavailable.")
			return
		}
		writeBusinessRaw(w, status, body)
		return
	case "PATCH":
	default:
		writeError(w, 405, "method_not_allowed", "This method is unavailable.")
		return
	}
	if k.Status == "revoked" || k.Status == "revocation_pending" {
		writeError(w, 409, "key_unavailable", "The key is revoked or revocation is pending.")
		return
	}
	var input map[string]json.RawMessage
	if decodeJSON(w, r, 32<<10, &input) != nil {
		return
	}
	var spend *float64
	var disabled *bool
	for field, raw := range input {
		switch field {
		case "limit":
			if json.Unmarshal(raw, &spend) != nil || spend == nil || !validBusinessLimit(*spend) {
				writeError(w, 400, "invalid_limit", "A positive USD limit is required.")
				return
			}
		case "disabled":
			if json.Unmarshal(raw, &disabled) != nil || disabled == nil {
				writeError(w, 400, "invalid_status", "Disabled must be a boolean.")
				return
			}
		case "name", "limit_reset", "include_byok_in_limit":
		default:
			writeError(w, 400, "unsupported_field", "Unsupported key update field.")
			return
		}
	}
	if disabled != nil && *disabled {
		result, err := s.db.Exec(r.Context(), `UPDATE business_keys SET status='disabled' WHERE business_id=$1 AND hash=$2 AND status IN ('active','disabled')`, b.ID, hash)
		if err != nil {
			businessDBError(w)
			return
		}
		if result.RowsAffected() == 0 {
			writeError(w, 409, "key_unavailable", "The key changed before it could be disabled.")
			return
		}
	}
	status, body, e := s.businessManagement(r.Context(), b, "PATCH", path, nil, encodeBusinessJSON(input))
	if e != nil {
		writeError(w, 502, "upstream_unavailable", "Key update could not be confirmed.")
		return
	}
	if status/100 == 2 {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Second)
		defer cancel()
		var next *string
		if disabled != nil {
			v := "active"
			if *disabled {
				v = "disabled"
			}
			next = &v
		}
		if _, e = s.db.Exec(ctx, `UPDATE business_keys SET status=COALESCE($3,status),spend_limit=COALESCE($4,spend_limit) WHERE business_id=$1 AND hash=$2 AND status IN ('active','disabled')`, b.ID, hash, next, spend); e != nil {
			businessDBError(w)
			return
		}
	}
	s.logBusiness(r.Context(), b.ID, "key.updated", k.UserID, status)
	writeBusinessRaw(w, status, body)
}

const businessUserIsActive = `(EXISTS(SELECT 1 FROM business_keys k WHERE k.user_id=u.id AND k.business_id=u.business_id
 AND k.status='active' AND (k.expires_at IS NULL OR k.expires_at>NOW())) OR
 EXISTS(SELECT 1 FROM business_byok k WHERE k.business_id=u.business_id AND k.external_id=u.external_id))`

const businessUsersQuery = `SELECT u.id,u.external_id,u.created_at,k.hash,
 CASE WHEN k.status='active' AND k.expires_at<=NOW() THEN 'expired' ELSE COALESCE(k.status,p.state) END,
 k.spend_limit::text,k.expires_at,EXISTS(SELECT 1 FROM business_byok k WHERE k.business_id=u.business_id AND k.external_id=u.external_id)
 FROM business_users u LEFT JOIN LATERAL (SELECT hash,status,spend_limit,expires_at FROM business_keys
 WHERE user_id=u.id AND business_id=u.business_id ORDER BY created_at DESC,hash LIMIT 1) k ON TRUE
 LEFT JOIN LATERAL (SELECT state FROM business_provisions WHERE user_id=u.id AND business_id=u.business_id ORDER BY updated_at DESC LIMIT 1) p ON TRUE
 WHERE u.business_id=$1`

func scanBusinessUser(row interface{ Scan(...any) error }) (map[string]any, error) {
	var id, external string
	var hash, state, limit *string
	var created time.Time
	var expires *time.Time
	var byok bool
	e := row.Scan(&id, &external, &created, &hash, &state, &limit, &expires, &byok)
	return map[string]any{"user_id": id, "external_user_id": external, "created_at": created, "key_hash": hash, "status": state, "limit": limit, "expires_at": expires, "byok_configured": byok}, e
}
func (s *Server) getBusinessUser(w http.ResponseWriter, r *http.Request, business, external string) {
	item, e := scanBusinessUser(s.db.QueryRow(r.Context(), businessUsersQuery+" AND u.external_id=$2", business, external))
	if e != nil {
		businessNotFound(w)
		return
	}
	writeJSON(w, 200, item)
}
func (s *Server) listBusinessUsers(w http.ResponseWriter, r *http.Request, business string) {
	limit, offset := businessPage(r)
	rows, e := s.db.Query(r.Context(), businessUsersQuery+" ORDER BY u.created_at DESC,u.id LIMIT $2 OFFSET $3", business, limit, offset)
	if e != nil {
		businessDBError(w)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		v, e := scanBusinessUser(rows)
		if e != nil {
			businessDBError(w)
			return
		}
		items = append(items, v)
	}
	if rows.Err() != nil {
		businessDBError(w)
		return
	}
	var count, active int
	e = s.db.QueryRow(r.Context(), `SELECT count(*),count(*) FILTER (WHERE `+businessUserIsActive+`) FROM business_users u WHERE u.business_id=$1`, business).Scan(&count, &active)
	if e != nil {
		businessDBError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"data": items, "user_count": count, "active_user_count": active, "offset": offset})
}
func (s *Server) listBusinessKeys(w http.ResponseWriter, r *http.Request, b businessProfile) {
	limit, offset := businessPage(r)
	rows, e := s.db.Query(r.Context(), `SELECT k.hash,k.status,k.spend_limit::text,k.expires_at,u.external_id,u.id
 FROM business_keys k JOIN business_users u ON u.business_id=k.business_id AND u.id=k.user_id
 WHERE k.business_id=$1 ORDER BY k.created_at DESC,k.hash LIMIT $2 OFFSET $3`, b.ID, limit, offset)
	if e != nil {
		businessDBError(w)
		return
	}
	items := []map[string]any{}
	for rows.Next() {
		var hash, status, cap, external, id string
		var expires *time.Time
		if rows.Scan(&hash, &status, &cap, &expires, &external, &id) != nil {
			rows.Close()
			businessDBError(w)
			return
		}
		items = append(items, map[string]any{"hash": hash, "status": status, "limit": cap, "expires_at": expires, "external_user_id": external, "user_id": id})
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		businessDBError(w)
		return
	}
	upstream, e := s.listBusinessUpstreamKeys(r.Context(), b)
	if e == nil {
		for _, item := range items {
			if metadata, ok := upstream[item["hash"].(string)]; ok {
				for _, field := range []string{"name", "usage", "usage_daily", "usage_weekly", "usage_monthly", "limit_remaining", "limit_reset", "disabled", "created_at", "updated_at"} {
					if v, exists := metadata[field]; exists {
						item[field] = v
					}
				}
			}
		}
	}
	writeJSON(w, 200, map[string]any{"data": items, "offset": offset, "upstream_metadata_available": e == nil})
}

func (s *Server) listBusinessUpstreamKeys(ctx context.Context, b businessProfile) (map[string]map[string]any, error) {
	result := map[string]map[string]any{}
	for offset := 0; offset < 10000; {
		status, data, e := s.businessManagement(ctx, b, "GET", "/v1/keys", url.Values{"workspace_id": {b.Workspace}, "offset": {strconv.Itoa(offset)}, "include_disabled": {"true"}}, nil)
		if e != nil || status != 200 {
			return nil, errors.New("upstream key list unavailable")
		}
		var envelope struct {
			Data []map[string]any `json:"data"`
		}
		if json.Unmarshal(data, &envelope) != nil || envelope.Data == nil {
			return nil, errors.New("invalid upstream key list")
		}
		for _, k := range envelope.Data {
			hash, _ := k["hash"].(string)
			workspace, _ := k["workspace_id"].(string)
			if businessKeyHash.MatchString(hash) && strings.EqualFold(workspace, b.Workspace) {
				result[hash] = k
			}
		}
		if len(envelope.Data) == 0 {
			return result, nil
		}
		offset += len(envelope.Data)
	}
	return nil, errors.New("upstream key list exceeded the reconciliation limit")
}
