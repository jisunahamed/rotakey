package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const businessSourceHeader = "X-Rotakey-Model-Source"

type businessBYOK struct {
	baseURL, revision string
	secret            []byte
	catalog           []byte
	updated           time.Time
}

func (s *Server) readBusinessBYOK(ctx context.Context, business, user string) (businessBYOK, error) {
	var cfg businessBYOK
	err := s.db.QueryRow(ctx, `SELECT base_url,revision,secret_cipher,catalog,updated_at
 FROM business_byok WHERE business_id=$1 AND external_id=$2`, business, user).
		Scan(&cfg.baseURL, &cfg.revision, &cfg.secret, &cfg.catalog, &cfg.updated)
	return cfg, err
}

func (s *Server) businessBYOKConfig(w http.ResponseWriter, r *http.Request, b businessProfile) {
	user := r.Header.Get("X-Rotakey-User-Id")
	if !validBusinessExternalID(user) {
		businessError(w, r, 400, "user_id_required", "Send a valid X-Rotakey-User-Id.")
		return
	}
	switch r.Method {
	case http.MethodGet:
		cfg, err := s.readBusinessBYOK(r.Context(), b.ID, user)
		if err == nil {
			writeJSON(w, 200, map[string]any{"base_url": cfg.baseURL, "updated_at": cfg.updated, "data": json.RawMessage(cfg.catalog)})
		} else if errors.Is(err, pgx.ErrNoRows) {
			businessNotFound(w)
		} else {
			businessDBError(w)
		}
	case http.MethodDelete:
		if _, err := s.db.Exec(r.Context(), `DELETE FROM business_byok WHERE business_id=$1 AND external_id=$2`, b.ID, user); err != nil {
			businessDBError(w)
			return
		}
		w.WriteHeader(204)
	case http.MethodPut:
		var input struct {
			BaseURL string `json:"base_url"`
			APIKey  string `json:"api_key"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if json.NewDecoder(r.Body).Decode(&input) != nil || len(input.APIKey) == 0 || len(input.APIKey) > 8192 || strings.ContainsAny(input.APIKey, "\r\n\x00") {
			businessError(w, r, 400, "invalid_byok", "Supply a base_url and api_key.")
			return
		}
		base, err := validateProviderURL(input.BaseURL, false)
		if err != nil {
			businessError(w, r, 400, "invalid_byok_url", err.Error())
			return
		}
		if base.Path == "" {
			base.Path = "/v1"
		}
		cfg, err := s.fetchBusinessBYOKModels(r.Context(), base.String(), input.APIKey)
		if err != nil {
			businessError(w, r, 422, "byok_discovery_failed", "The provider did not return a valid authorized model catalog.")
			return
		}
		cipher, err := s.vault.Encrypt([]byte(input.APIKey))
		revision, idErr := newID("byok")
		userID, userErr := newID("busr")
		if err != nil || idErr != nil || userErr != nil {
			businessDBError(w)
			return
		}
		var updatedAt time.Time
		err = s.db.QueryRow(r.Context(), `WITH register_user AS (
 INSERT INTO business_users(id,business_id,external_id) VALUES($7,$1,$2) ON CONFLICT(business_id,external_id) DO NOTHING
 ) INSERT INTO business_byok(business_id,external_id,revision,base_url,secret_cipher,catalog)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (business_id,external_id) DO UPDATE SET revision=EXCLUDED.revision,
 base_url=EXCLUDED.base_url,secret_cipher=EXCLUDED.secret_cipher,catalog=EXCLUDED.catalog,updated_at=NOW()
 RETURNING updated_at`, b.ID, user, revision, base.String(), cipher, cfg, userID).Scan(&updatedAt)
		if err != nil {
			businessDBError(w)
			return
		}
		writeJSON(w, 200, map[string]any{"base_url": base.String(), "updated_at": updatedAt, "data": json.RawMessage(cfg)})
	default:
		businessNotFound(w)
	}
}

func (s *Server) fetchBusinessBYOKModels(ctx context.Context, baseURL, key string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", baseURL+"/models", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := s.businessHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, truncated, err := boundedBody(res.Body, 4<<20)
	if err != nil || truncated || res.StatusCode != 200 {
		return nil, errors.New("provider catalog is unavailable")
	}
	var envelope struct{ Data []json.RawMessage }
	if json.Unmarshal(raw, &envelope) != nil || envelope.Data == nil {
		return nil, errors.New("invalid provider catalog")
	}
	for _, row := range envelope.Data {
		var model struct{ ID string }
		if json.Unmarshal(row, &model) != nil || strings.TrimSpace(model.ID) == "" {
			return nil, errors.New("invalid provider model ID")
		}
	}
	return json.Marshal(envelope.Data)
}

func (s *Server) dispatchBusinessBYOK(w http.ResponseWriter, r *http.Request, b businessProfile, route businessInferenceRoute, path string, log *logInput) {
	user := r.Header.Get("X-Rotakey-User-Id")
	if !validBusinessExternalID(user) {
		businessError(w, r, 400, "user_id_required", "Send a valid X-Rotakey-User-Id.")
		return
	}
	cfg, err := s.readBusinessBYOK(r.Context(), b.ID, user)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			businessNotFound(w)
		} else {
			businessDBError(w)
		}
		return
	}
	if route.Mode == "catalog" {
		writeJSON(w, 200, map[string]any{"object": "list", "data": json.RawMessage(cfg.catalog)})
		return
	}
	if log == nil || path == "/v1/batches" {
		businessNotFound(w)
		return
	}
	log.Credential.Label = user
	limit := businessLimit(s.cfg.MaxMessageBytes, 32<<20)
	if strings.HasPrefix(path, "/v1/audio/") {
		limit = businessLimit(s.cfg.MaxAudioBytes, 26<<20)
	}
	raw, err := readRequestBody(w, r, limit)
	if err != nil {
		businessError(w, r, 413, "request_too_large", "Request exceeds the configured limit.")
		return
	}
	var model string
	media := r.Header.Get("Content-Type")
	if strings.HasPrefix(media, "multipart/form-data") {
		if data, err := audioPayload(raw, media); err == nil {
			model, _ = data["model"].(string)
		}
	} else {
		var payload struct{ Model string }
		if json.Unmarshal(raw, &payload) == nil {
			model = payload.Model
		}
	}
	log.Route.Model.PublicAlias = model
	if !businessBYOKHasModel(cfg.catalog, model) {
		businessError(w, r, 404, "byok_model_not_found", "The model is absent from this user's private catalog.")
		return
	}
	queuedAt := time.Now()
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	s.updateActiveRequest(log.RequestID, func(active *RequestLog) {
		active.ModelAlias, active.CredentialLabel = model, user
		active.QueuedAt, active.WaitReason = &queuedAt, "business_admission"
	})
	admission, release, err := s.enterBusinessAdmission(r.Context(), b, businessUserKey{ExternalID: user, Hash: cfg.revision}, true)
	if err != nil {
		if r.Context().Err() == nil {
			businessError(w, r, 503, "temporarily_unavailable", "The private key changed or admission is unavailable.")
		}
		return
	}
	defer release()
	s.updateActiveRequest(log.RequestID, func(active *RequestLog) {
		active.QueueWaitMS = time.Since(queuedAt).Milliseconds()
		active.QueuedAt, active.WaitReason = nil, ""
		active.State, active.Running = "running", true
	})
	secret, err := s.vault.Decrypt(cfg.secret)
	if err != nil {
		businessDBError(w)
		return
	}
	ctx, cancel := context.WithTimeout(admission, 15*time.Minute)
	defer cancel()
	target := cfg.baseURL + strings.TrimPrefix(path, "/v1")
	if strings.HasPrefix(path, "/alpha/") {
		target = strings.TrimSuffix(cfg.baseURL, "/v1") + path
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target, bytes.NewReader(raw))
	if err != nil {
		businessDBError(w)
		return
	}
	req.Header.Set("Authorization", "Bearer "+string(secret))
	if strings.HasPrefix(path, "/v1/messages") {
		req.Header.Set("X-Api-Key", string(secret))
	}
	forwardBusinessInferenceHeaders(req.Header, r.Header)
	res, err := s.businessHTTPClient().Do(req)
	if err != nil {
		if r.Context().Err() == nil {
			log.ErrorCode = "submission_unknown"
			businessError(w, r, 502, "upstream_unavailable", "The private provider response could not be reached.")
		}
		return
	}
	defer res.Body.Close()
	copyOpenRouterHeaders(w.Header(), res.Header)
	w.WriteHeader(res.StatusCode)
	observer := newOpenRouterObserver(strings.Contains(res.Header.Get("Content-Type"), "text/event-stream"), 2<<20)
	err = relaySuccessfulStream(w, io.TeeReader(res.Body, observer), nil)
	observer.finish()
	recordBusinessResponse(log, r, res, observer, err)
}

func businessBYOKHasModel(catalog []byte, id string) bool {
	if id == "" {
		return false
	}
	var models []struct{ ID string }
	if json.Unmarshal(catalog, &models) != nil {
		return false
	}
	for _, model := range models {
		if model.ID == id {
			return true
		}
	}
	return false
}
