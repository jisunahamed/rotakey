package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type businessProfile struct {
	ID, Name, Workspace   string
	Management, TokenHash []byte
	Verified              *time.Time
	Writes                bool
	MaxRunning            int
}

const businessColumns = "id,name,workspace_id::text,management_cipher,token_hash,verified_at,workspace_writes,max_running"

var businessUUID = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

func (s *Server) loadBusiness(ctx context.Context, id string) (businessProfile, error) {
	var b businessProfile
	err := s.db.QueryRow(ctx, "SELECT "+businessColumns+" FROM businesses WHERE id=$1", id).Scan(&b.ID, &b.Name, &b.Workspace, &b.Management, &b.TokenHash, &b.Verified, &b.Writes, &b.MaxRunning)
	return b, err
}

func (s *Server) registerBusiness(mux *http.ServeMux) {
	admin := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireAdmin(h)) }
	admin("GET /api/admin/businesses", s.listBusinesses)
	admin("GET /api/admin/businesses/catalog-status", func(w http.ResponseWriter, r *http.Request) { s.servePartnerCatalog(w, r, true, "") })
	admin("GET /api/admin/businesses/catalog-models", s.adminBusinessCatalogModels)
	admin("PUT /api/admin/businesses/catalog-identity", s.updateBusinessCatalogIdentity)
	admin("POST /api/admin/businesses", s.createBusiness)
	admin("PATCH /api/admin/businesses/{id}", s.updateBusiness)
	admin("POST /api/admin/businesses/{id}/verify", s.verifyBusiness)
	admin("POST /api/admin/businesses/{id}/token", s.businessToken)
	admin("DELETE /api/admin/businesses/{id}/token", s.businessToken)
	admin("GET /api/admin/businesses/{id}/users", func(w http.ResponseWriter, r *http.Request) {
		s.listBusinessUsers(w, r, r.PathValue("id"))
	})
	admin("GET /api/admin/businesses/{id}/usage", func(w http.ResponseWriter, r *http.Request) {
		s.businessUsageList(w, r, r.PathValue("id"))
	})
	admin("GET /api/admin/businesses/{id}/audit", s.businessAuditList)
	admin("GET /api/admin/businesses/{id}/catalog-webhook", s.adminBusinessCatalogWebhook)
	admin("PUT /api/admin/businesses/{id}/catalog-webhook", s.adminBusinessCatalogWebhook)
	admin("GET /api/admin/businesses/{id}/keys/{hash}", func(w http.ResponseWriter, r *http.Request) {
		b, err := s.loadBusiness(r.Context(), r.PathValue("id"))
		hash := r.PathValue("hash")
		if err != nil || !businessKeyHash.MatchString(hash) {
			businessNotFound(w)
			return
		}
		s.manageBusinessKey(w, r, b, hash)
	})
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		mux.HandleFunc(method+" /business/{business}/{path...}", s.handleBusiness)
	}
}

func (s *Server) listBusinesses(w http.ResponseWriter, r *http.Request) {
	rows, e := s.db.Query(r.Context(), `SELECT b.id,b.name,b.workspace_id::text,b.verified_at,b.token_hash IS NOT NULL,b.workspace_writes,b.max_running,
 (SELECT count(*) FROM business_users u WHERE u.business_id=b.id),
 (SELECT count(*) FROM business_users u WHERE u.business_id=b.id AND `+businessUserIsActive+`),
 (SELECT sum(cost_usd)::text FROM business_usage u WHERE u.business_id=b.id)
 FROM businesses b ORDER BY b.created_at DESC`)
	if e != nil {
		businessDBError(w)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, name, workspace string
		var verified *time.Time
		var hasToken, writes bool
		var cap, count, active int
		var cost *string
		if rows.Scan(&id, &name, &workspace, &verified, &hasToken, &writes, &cap, &count, &active, &cost) != nil {
			businessDBError(w)
			return
		}
		items = append(items, map[string]any{"id": id, "name": name, "workspace_id": workspace, "verified_at": verified, "has_token": hasToken, "workspace_writes": writes, "max_running": cap, "user_count": count, "active_user_count": active, "observed_cost_usd": cost, "base_path": "/business/" + id})
	}
	if rows.Err() != nil {
		businessDBError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"data": items})
}

type businessSettings struct {
	Name       string `json:"name"`
	Workspace  string `json:"workspace_id"`
	Management string `json:"management_key"`
	Writes     *bool  `json:"workspace_writes"`
	MaxRunning *int   `json:"max_running"`
}

func (s *Server) createBusiness(w http.ResponseWriter, r *http.Request) {
	var in businessSettings
	if decodeJSON(w, r, 16<<10, &in) != nil {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 120 || !businessUUID.MatchString(in.Workspace) || strings.TrimSpace(in.Management) == "" {
		writeError(w, 400, "invalid_business", "Provide a business name, workspace UUID and management key.")
		return
	}
	cap := 32
	if in.MaxRunning != nil {
		cap = *in.MaxRunning
	}
	if cap < 1 || cap > 1000 {
		writeError(w, 400, "invalid_business", "Maximum running requests must be between 1 and 1000.")
		return
	}
	cipher, e := s.vault.Encrypt([]byte(strings.TrimSpace(in.Management)))
	if e != nil {
		businessDBError(w)
		return
	}
	id, e := newID("biz")
	if e != nil {
		businessDBError(w)
		return
	}
	_, e = s.db.Exec(r.Context(), `INSERT INTO businesses(id,name,workspace_id,management_cipher,workspace_writes,max_running) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(workspace_id) DO NOTHING`, id, in.Name, in.Workspace, cipher, in.Writes != nil && *in.Writes, cap)
	if e != nil {
		businessDBError(w)
		return
	}
	if _, e = s.loadBusiness(r.Context(), id); e != nil {
		writeError(w, 409, "workspace_in_use", "This workspace already belongs to a business.")
		return
	}
	s.logBusiness(r.Context(), id, "business.created", "", 201)
	writeJSON(w, 201, map[string]string{"id": id, "base_path": "/business/" + id})
}

func (s *Server) updateBusiness(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	b, e := s.loadBusiness(r.Context(), id)
	if e != nil {
		businessNotFound(w)
		return
	}
	var in businessSettings
	if decodeJSON(w, r, 16<<10, &in) != nil {
		return
	}
	if in.Workspace != "" && !strings.EqualFold(in.Workspace, b.Workspace) {
		writeError(w, 400, "workspace_immutable", "Create a separate business for another workspace.")
		return
	}
	cap := b.MaxRunning
	if in.MaxRunning != nil {
		cap = *in.MaxRunning
	}
	name := valueOr(strings.TrimSpace(in.Name), b.Name)
	if cap < 1 || cap > 1000 || len(name) > 120 {
		writeError(w, 400, "invalid_business", "Invalid business name or concurrency.")
		return
	}
	management := b.Management
	verified := b.Verified
	if in.Management != "" {
		management, e = s.vault.Encrypt([]byte(strings.TrimSpace(in.Management)))
		if e != nil {
			businessDBError(w)
			return
		}
		verified = nil
	}
	_, e = s.db.Exec(r.Context(), `UPDATE businesses SET name=$2,management_cipher=$3,verified_at=$4,workspace_writes=COALESCE($5,workspace_writes),max_running=$6 WHERE id=$1`, id, name, management, verified, in.Writes, cap)
	if e != nil {
		businessDBError(w)
		return
	}
	s.logBusiness(r.Context(), id, "business.updated", "", 200)
	writeJSON(w, 200, map[string]bool{"updated": true})
}

func (s *Server) businessToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var token string
	var hash []byte
	if r.Method == http.MethodPost {
		var e error
		token, e = newID("rk_biz")
		if e != nil {
			businessDBError(w)
			return
		}
		hash = hashAPIKey(token)
	}
	result, e := s.db.Exec(r.Context(), `UPDATE businesses SET token_hash=$2 WHERE id=$1`, id, hash)
	if e != nil {
		businessDBError(w)
		return
	}
	if result.RowsAffected() == 0 {
		businessNotFound(w)
		return
	}
	s.logBusiness(r.Context(), id, "business.token."+strings.ToLower(r.Method), "", 200)
	w.Header().Set("Cache-Control", "no-store")
	if token == "" {
		w.WriteHeader(204)
		return
	}
	writeJSON(w, 200, map[string]string{"token": token})
}

func (s *Server) verifyBusiness(w http.ResponseWriter, r *http.Request) {
	b, e := s.loadBusiness(r.Context(), r.PathValue("id"))
	if e != nil {
		businessNotFound(w)
		return
	}
	status, _, e := s.businessManagement(r.Context(), b, http.MethodGet, "/v1/keys", url.Values{"workspace_id": {b.Workspace}}, nil)
	if e != nil || status/100 != 2 {
		s.logBusiness(r.Context(), b.ID, "business.verify", "", 502)
		writeError(w, 502, "verification_failed", "OpenRouter rejected the workspace metadata check or could not be reached.")
		return
	}
	result, e := s.db.Exec(r.Context(), `UPDATE businesses SET verified_at=NOW() WHERE id=$1 AND management_cipher=$2`, b.ID, b.Management)
	if e != nil {
		businessDBError(w)
		return
	}
	if result.RowsAffected() == 0 {
		writeError(w, 409, "credential_changed", "The Management Key changed during verification. Verify the new credential.")
		return
	}
	s.logBusiness(r.Context(), b.ID, "business.verify", "", 200)
	writeJSON(w, 200, map[string]any{"verified": true, "write_access": "unverified"})
}

func businessDBError(w http.ResponseWriter) {
	writeError(w, 503, "business_unavailable", "The business operation could not be recorded.")
}
func businessNotFound(w http.ResponseWriter) {
	writeError(w, 404, "not_found", "The requested business resource was not found.")
}

func (s *Server) logBusiness(ctx context.Context, id, action, subject string, status int) {
	s.logBusinessDetails(ctx, id, action, subject, status, nil)
}

func (s *Server) logBusinessCatalog(ctx context.Context, id, action string, catalog partnerCatalog, status int) {
	s.logBusinessDetails(ctx, id, action, catalog.Revision, status, encodeBusinessJSON(map[string]any{
		"revision": catalog.Revision, "model_count": catalog.ModelCount, "event_id": catalogWebhookEventID(id, catalog),
	}))
}

func (s *Server) logBusinessDetails(ctx context.Context, id, action, subject string, status int, details json.RawMessage) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if _, e := s.db.Exec(ctx, `INSERT INTO business_audit(business_id,action,subject,status,details) VALUES($1,$2,$3,$4,$5)`, id, action, subject, status, details); e != nil {
		s.logger.Warn("business audit write failed", "business_id", id, "action", action)
	}
}

func (s *Server) businessAuditList(w http.ResponseWriter, r *http.Request) {
	rows, e := s.db.Query(r.Context(), `SELECT id,action,subject,status,created_at,details FROM business_audit WHERE business_id=$1 ORDER BY id DESC LIMIT 100`, r.PathValue("id"))
	if e != nil {
		businessDBError(w)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var action, subject string
		var status int
		var at time.Time
		var id int64
		var details json.RawMessage
		if rows.Scan(&id, &action, &subject, &status, &at, &details) != nil {
			businessDBError(w)
			return
		}
		items = append(items, map[string]any{"id": id, "action": action, "subject": subject, "status": status, "created_at": at, "details": details})
	}
	if rows.Err() != nil {
		businessDBError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"data": items})
}

var businessHTTP = &http.Client{
	Transport:     safeTransport(false),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func (s *Server) businessHTTPClient() *http.Client {
	if s.businessClient != nil {
		return s.businessClient
	}
	return businessHTTP
}

func businessUpstream(ctx context.Context, method, path string, query url.Values, key []byte, body io.Reader) (*http.Request, error) {
	if !strings.HasPrefix(path, "/v1/") && !strings.HasPrefix(path, "/alpha/") {
		return nil, fmt.Errorf("invalid API path")
	}
	req, e := http.NewRequestWithContext(ctx, method, "https://openrouter.ai/api"+path, body)
	if e != nil {
		return nil, e
	}
	req.URL.RawQuery = query.Encode()
	req.Header.Set("Authorization", "Bearer "+string(key))
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}

func (s *Server) businessManagement(ctx context.Context, b businessProfile, method, path string, query url.Values, body []byte) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	secret, e := s.vault.Decrypt(b.Management)
	if e != nil {
		return 0, nil, e
	}
	r, e := businessUpstream(ctx, method, path, query, secret, bytes.NewReader(body))
	if e != nil {
		return 0, nil, e
	}
	res, e := s.businessHTTPClient().Do(r)
	if e != nil {
		return 0, nil, e
	}
	defer res.Body.Close()
	data, truncated, e := boundedBody(res.Body, 8<<20)
	if truncated && e == nil {
		e = fmt.Errorf("management response too large")
	}
	return res.StatusCode, data, e
}

func (s *Server) handleBusiness(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	bearer, apiKey, e := gatewayKeysFromHeaders(r.Header)
	token := valueOr(bearer, apiKey)
	if e != nil || token == "" || (bearer != "" && apiKey != "" && bearer != apiKey) {
		businessError(w, r, 401, "authentication_error", "A valid business API token is required.")
		return
	}
	b, e := s.loadBusiness(r.Context(), r.PathValue("business"))
	if e != nil || len(b.TokenHash) == 0 || !secureEqual(hashAPIKey(token), b.TokenHash) {
		businessError(w, r, 401, "authentication_error", "A valid business API token is required.")
		return
	}
	p := r.PathValue("path")
	if !validBusinessPath(p) {
		businessNotFound(w)
		return
	}
	if r.Method == http.MethodGet && (p == "v1/catalog/models" || p == "v1/catalog/status") {
		s.servePartnerCatalog(w, r, p == "v1/catalog/status", b.ID)
		return
	}
	if businessManagementPath(p) || p == "v1/catalog/webhook" || p == "v1/byok" {
		allowed, e := s.allowBusinessManagement(r.Context(), b.ID)
		if e != nil {
			businessDBError(w)
			return
		}
		if !allowed {
			w.Header().Set("Retry-After", "60")
			writeError(w, 429, "rate_limit_exceeded", "Business management rate limit reached.")
			return
		}
		if p == "v1/catalog/webhook" {
			s.businessCatalogWebhook(w, r, b)
		} else {
			s.handleBusinessManagement(w, r, b, p)
		}
		return
	}
	s.handleBusinessInference(w, r, b, p)
}

func validBusinessPath(path string) bool {
	if path == "" || strings.ContainsAny(path, "\\%?#") {
		return false
	}
	for _, p := range strings.Split(path, "/") {
		if p == "" || p == "." || p == ".." {
			return false
		}
	}
	return true
}

func businessError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if strings.HasPrefix(r.PathValue("path"), "v1/messages") {
		writeAnthropicError(w, r, status, anthropicErrorType(status), message)
		return
	}
	writeError(w, status, code, message)
}

func (s *Server) allowBusinessManagement(ctx context.Context, id string) (bool, error) {
	now := time.Now().Unix() / 60
	key := "business:management:" + id + ":" + strconv.FormatInt(now, 10)
	pipe := s.redis.TxPipeline()
	count := pipe.Incr(ctx, key)
	pipe.Expire(ctx, key, 2*time.Minute)
	_, e := pipe.Exec(ctx)
	return e == nil && count.Val() <= 120, e
}

func businessPage(r *http.Request) (int, int) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	return limit, max(0, offset)
}

func encodeBusinessJSON(value any) []byte { raw, _ := json.Marshal(value); return raw }
