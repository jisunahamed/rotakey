package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type openRouterResource struct{ ID, RequestID, Kind, UpstreamID, ProviderID, CredentialID, Alias string }

func (s *Server) saveOpenRouterResource(ctx context.Context, req dispatchRequest, candidate routeCandidate, o *openRouterObserver) {
	kind := ""
	switch req.Endpoint {
	case "videos":
		kind = "videos"
	case "responses":
		kind = "responses"
	case "batches":
		kind = "batches"
	case "files":
		kind = "files"
	case "containers":
		kind = "containers"
	}
	if kind == "" || o.responseID == "" || s.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	state, _ := json.Marshal(map[string]any{"id": o.responseID, "status": o.status})
	_, err := s.db.Exec(ctx, `INSERT INTO openrouter_resources(id,kind,upstream_id,provider_id,credential_id,model_alias,state,request_id) VALUES($1,$2,$1,$3,$4,$5,$6,$7) ON CONFLICT(id) DO UPDATE SET state=EXCLUDED.state,updated_at=NOW() WHERE openrouter_resources.provider_id=EXCLUDED.provider_id AND openrouter_resources.credential_id=EXCLUDED.credential_id`, o.responseID, kind, candidate.Route.Provider.ID, candidate.Credential.ID, req.Alias, state, req.RequestID)
	if err != nil {
		s.logger.Error("OpenRouter resource binding could not be saved; do not resubmit generation", "request_id", req.RequestID, "resource_id", o.responseID, "error", err)
	}
}

func (s *Server) loadOpenRouterResource(ctx context.Context, id string) (openRouterResource, error) {
	var value openRouterResource
	err := s.db.QueryRow(ctx, `SELECT id,request_id,kind,upstream_id,provider_id,credential_id,model_alias FROM openrouter_resources WHERE id=$1`, id).Scan(&value.ID, &value.RequestID, &value.Kind, &value.UpstreamID, &value.ProviderID, &value.CredentialID, &value.Alias)
	return value, err
}

// Resolve references before selecting a key. A file, response or container from
// one credential cannot silently be sent through a second paid account.
func (s *Server) openRouterAffinity(ctx context.Context, payload map[string]any, routes []routeRuntime) (string, []routeRuntime, error) {
	refs := []string{}
	for _, field := range []string{"file_id", "input_file_id", "previous_response_id", "container_id", "video_id"} {
		refs = append(refs, collectStringFields(payload, field)...)
	}
	forced, provider := "", ""
	for _, id := range refs {
		resource, err := s.loadOpenRouterResource(ctx, id)
		if err != nil {
			if isNotFound(err) {
				return "", nil, errors.New("resource is not registered with Rotakey; upload/create it through this gateway first")
			}
			return "", nil, err
		}
		if forced != "" && (forced != resource.CredentialID || provider != resource.ProviderID) {
			return "", nil, errors.New("resources belong to different upstream credentials")
		}
		forced, provider = resource.CredentialID, resource.ProviderID
	}
	if forced == "" {
		return "", routes, nil
	}
	selected := []routeRuntime{}
	for _, route := range routes {
		if route.Provider.ID == provider && isOpenRouterProvider(route.Provider) {
			selected = append(selected, route)
		}
	}
	if len(selected) == 0 {
		return "", nil, errors.New("resource belongs to a different provider from the selected model")
	}
	return forced, selected, nil
}

func (s *Server) openRouterResourceOrLegacy(legacy http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		native := false
		if id := r.PathValue("id"); id != "" {
			_, err := s.loadOpenRouterResource(r.Context(), id)
			native = err == nil
		}
		if alias := r.Header.Get("X-Rotakey-Model"); alias != "" {
			route, err := s.loadRoute(r.Context(), alias)
			native = native || (err == nil && isOpenRouterProvider(route.Provider))
		}
		if native {
			s.handleOpenRouterResource(w, r)
			return
		}
		legacy(w, r)
	}
}

func (s *Server) handleOpenRouterResource(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/v1")
	for _, key := range []string{"id", "file_id"} {
		value := r.PathValue(key)
		if value == "." || value == ".." || strings.ContainsAny(value, "/\\") {
			writeError(w, 400, "invalid_resource_id", "The resource ID is invalid.")
			return
		}
	}
	var provider Provider
	var secret []byte
	var credentialID, alias string
	id := r.PathValue("id")
	if id != "" {
		resource, err := s.loadOpenRouterResource(r.Context(), id)
		if err != nil {
			writeError(w, 404, "resource_not_found", "This resource is not registered with Rotakey.")
			return
		}
		if !strings.HasPrefix(path, "/"+resource.Kind+"/") {
			writeError(w, 400, "resource_type_mismatch", "Resource type does not match endpoint.")
			return
		}
		provider, err = scanProvider(s.db.QueryRow(r.Context(), `SELECT `+providerColumns+` FROM providers WHERE id=$1 AND enabled=TRUE`, resource.ProviderID))
		if err != nil {
			writeError(w, 503, "provider_unavailable", "Resource provider is unavailable.")
			return
		}
		var cipher []byte
		if err = s.db.QueryRow(r.Context(), `SELECT secret_cipher FROM credentials WHERE id=$1 AND provider_id=$2 AND enabled=TRUE`, resource.CredentialID, provider.ID).Scan(&cipher); err != nil {
			writeError(w, 503, "credential_unavailable", "The resource's original credential is unavailable.")
			return
		}
		secret, err = s.vault.Decrypt(cipher)
		if err != nil {
			writeError(w, 503, "credential_unavailable", "The resource credential could not be read.")
			return
		}
		credentialID, alias = resource.CredentialID, resource.Alias
		parts := strings.Split(path, "/")
		if len(parts) < 3 {
			writeError(w, 400, "invalid_resource_id", "The resource path is invalid.")
			return
		}
		parts[2] = url.PathEscape(resource.UpstreamID)
		path = strings.Join(parts, "/")
	} else {
		alias = r.Header.Get("X-Rotakey-Model")
		route, err := s.loadRoute(r.Context(), alias)
		if err != nil || !isOpenRouterProvider(route.Provider) {
			writeError(w, 400, "model_required", "Set X-Rotakey-Model to an enabled OpenRouter alias to select the resource account.")
			return
		}
		provider = route.Provider
		credentials, err := s.loadCredentials(r.Context(), provider.ID, route.Model.ID)
		if err != nil {
			writeError(w, 503, "credential_unavailable", "Resource credentials unavailable.")
			return
		}
		for _, c := range credentials {
			if c.Enabled && c.Status == "healthy" && !c.BalanceExhausted() && (c.CooldownUntil == nil || !c.CooldownUntil.After(time.Now())) {
				secret = c.Secret
				credentialID = c.ID
				break
			}
		}
		if credentialID == "" {
			writeError(w, 503, "credential_unavailable", "No healthy resource credential available.")
			return
		}
	}
	if !isOpenRouterProvider(provider) {
		writeError(w, 400, "unsupported_provider", "This endpoint requires OpenRouter.")
		return
	}
	limit := s.cfg.MaxFileBytes
	if limit <= 0 {
		limit = 100 << 20
	}
	var source io.Reader
	if r.Body != nil {
		source = http.MaxBytesReader(w, r.Body, limit)
	}
	target := strings.TrimRight(provider.BaseURL, "/") + path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	request, err := http.NewRequestWithContext(r.Context(), r.Method, target, source)
	if err != nil {
		writeError(w, 400, "invalid_request", "Resource request could not be prepared.")
		return
	}
	applyProviderHeaders(request, provider, secret)
	forwardOpenRouterHeaders(request.Header, r.Header)
	if content := r.Header.Get("Content-Type"); content != "" {
		request.Header.Set("Content-Type", content)
	}
	for _, header := range []string{"Range", "If-None-Match", "If-Modified-Since"} {
		if value := r.Header.Get(header); value != "" {
			request.Header.Set(header, value)
		}
	}
	response, err := doProviderRequest(provider, request)
	if err != nil {
		writeError(w, 502, "submission_unknown", "Resource request interrupted; no automatic replay was made.")
		return
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		body, _, _ := boundedBody(response.Body, 1<<20)
		s.writeResourceUpstreamError(w, r, messageModeOpenRouter, response.StatusCode, body, secret)
		return
	}
	copyUpstreamHeaders(w.Header(), response.Header)
	// Store binding before exposing a newly created resource ID to the caller.
	if r.Method == http.MethodPost && id == "" && strings.Contains(response.Header.Get("Content-Type"), "json") && response.StatusCode/100 == 2 {
		limit := max(s.cfg.MaxResponseBytes, 1<<20)
		body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
		if err != nil || int64(len(body)) > limit {
			w.WriteHeader(response.StatusCode)
			_, _ = w.Write(body)
			if err == nil {
				_ = relaySuccessfulStream(w, response.Body, nil)
			}
			s.logger.Warn("resource response forwarded without metadata binding", "endpoint", path)
			return
		}
		observer := newOpenRouterObserver(false, int64(len(body))+1)
		_, _ = observer.Write(body)
		observer.finish()
		s.saveOpenRouterResource(r.Context(), dispatchRequest{Endpoint: strings.TrimPrefix(path, "/"), Alias: alias}, routeCandidate{Route: routeRuntime{Provider: provider}, Credential: credentialRuntime{CredentialView: CredentialView{ID: credentialID}}}, observer)
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(body)
		return
	}
	w.WriteHeader(response.StatusCode)
	_ = relaySuccessfulStream(w, response.Body, nil)
}

// Resource operations are explicit, never a wildcard proxy into account APIs.
func (s *Server) registerOpenRouterResources(mux *http.ServeMux) {
	mux.Handle("GET /v1/openrouter/manifest", s.requireGatewayKey(http.HandlerFunc(s.handleOpenRouterManifest)))
	mux.Handle("GET /api/admin/requests/{id}/usage", s.requireAdmin(http.HandlerFunc(s.handleRequestUsage)))
	mux.Handle("GET /api/admin/models/{id}/openrouter", s.requireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route, err := scanRoute(s.db.QueryRow(r.Context(), `SELECT `+routeColumns+` FROM model_routes m JOIN providers p ON p.id=m.provider_id WHERE m.id=$1`, r.PathValue("id")))
		if err != nil || !isOpenRouterProvider(route.Provider) {
			writeError(w, 404, "model_not_found", "OpenRouter model was not found.")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		s.refreshOpenRouterEndpoints(ctx, route)
		writeJSON(w, 200, s.openRouterCapabilityMetadata(ctx, route))
	})))
	for _, pattern := range []string{
		"GET /v1/videos/{id}", "GET /v1/videos/{id}/content", "DELETE /v1/videos/{id}",
		"GET /v1/responses/{id}", "DELETE /v1/responses/{id}", "POST /v1/responses/{id}/cancel",
		"GET /v1/batches", "GET /v1/batches/{id}", "DELETE /v1/batches/{id}",
		"POST /v1/containers", "GET /v1/containers", "GET /v1/containers/{id}", "DELETE /v1/containers/{id}",
		"GET /v1/containers/{id}/files", "POST /v1/containers/{id}/files", "GET /v1/containers/{id}/files/{file_id}", "GET /v1/containers/{id}/files/{file_id}/content", "DELETE /v1/containers/{id}/files/{file_id}",
		"GET /v1/images/models", "GET /v1/audio/speech/models",
	} {
		mux.Handle(pattern, s.requireGatewayKey(http.HandlerFunc(s.handleOpenRouterResource)))
	}
	mux.Handle("POST /v1/batches", s.requireGatewayKey(http.HandlerFunc(s.handleOpenRouterInference)))
}

// Replace only model fields inside batch request bodies; every item must resolve
// to the selected provider. This never rewrites arbitrary prompt text.
func prepareOpenRouterBatch(payload map[string]any, alias, upstream string) error {
	requests, _ := payload["requests"].([]any)
	for _, item := range requests {
		request, _ := item.(map[string]any)
		body, _ := request["body"].(map[string]any)
		if model, ok := body["model"].(string); ok {
			if model != alias && model != upstream {
				return errors.New("every batch item must use the batch model")
			}
			body["model"] = upstream
		}
	}
	return nil
}
