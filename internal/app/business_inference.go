package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type businessInferenceRoute struct{ Method, Path, Mode string }

var businessInferenceRoutes = loadBusinessInferenceRoutes()

func loadBusinessInferenceRoutes() []businessInferenceRoute {
	var doc struct {
		Inference []struct{ Method, Path string }
		Resources struct{ Paths []string }
	}
	if json.Unmarshal(openRouterManifest, &doc) != nil {
		panic("invalid OpenRouter route manifest")
	}
	routes := []businessInferenceRoute{
		{"GET", "/v1/models", "catalog"},
		{"GET", "/v1/models/user", "catalog"},
		{"POST", "/v1/messages/count_tokens", "metadata"},
	}
	for _, v := range doc.Inference {
		routes = append(routes, businessInferenceRoute{v.Method, v.Path, "inference"})
	}
	for _, v := range doc.Resources.Paths {
		method, path, _ := strings.Cut(v, " ")
		routes = append(routes, businessInferenceRoute{method, path, "resource"})
	}
	return routes
}

func findBusinessInferenceRoute(method, path string) (businessInferenceRoute, bool) {
	for _, r := range businessInferenceRoutes {
		if r.Method == method && matchBusinessPattern(r.Path, path) {
			return r, true
		}
	}
	if method == "GET" && strings.HasPrefix(path, "/v1/models/") {
		parts := strings.Split(strings.TrimPrefix(path, "/v1/models/"), "/")
		if len(parts) >= 2 && len(parts) <= 3 && parts[len(parts)-1] == "capabilities" {
			return businessInferenceRoute{method, path, "capabilities"}, true
		}
		if len(parts) <= 2 {
			return businessInferenceRoute{method, path, "capabilities"}, true
		}
	}
	return businessInferenceRoute{}, false
}

func (s *Server) handleBusinessInference(w http.ResponseWriter, r *http.Request, b businessProfile, path string) {
	path = "/" + path
	route, ok := findBusinessInferenceRoute(r.Method, path)
	if !ok {
		businessNotFound(w)
		return
	}
	source := r.Header.Get(businessSourceHeader)
	if source != "" && source != "openrouter" && source != "byok" {
		businessError(w, r, 400, "invalid_model_source", "Use openrouter or byok as the model source.")
		return
	}
	if route.Mode != "inference" && route.Mode != "metadata" {
		if source == "byok" {
			s.dispatchBusinessBYOK(w, r, b, route, path, nil)
			return
		}
		s.dispatchBusinessInference(w, r, b, route, path, nil)
		return
	}
	// The authenticated Business API exposes management secrets on separate
	// routes. Only wrap model requests in the shared body-capture pipeline.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := requestIDFromContext(r.Context())
		protocol := "openai"
		if strings.HasPrefix(path, "/v1/messages") {
			protocol = "anthropic"
		}
		log := logInput{
			RequestID: id, Started: time.Now(), Endpoint: strings.TrimPrefix(path, "/v1/"),
			PublicProtocol: protocol, UpstreamProtocol: protocol,
			Route: routeRuntime{Provider: Provider{Name: "Business · " + b.Name, BaseURL: "https://openrouter.ai/api/v1"}},
		}
		if source == "byok" {
			log.Route.Provider.Name += " · BYOK"
			log.Route.Provider.BaseURL = ""
		}
		state := &responseStateWriter{ResponseWriter: w}
		s.beginActiveRequest(id, log.Endpoint, log.Started)
		s.updateActiveRequest(id, func(active *RequestLog) {
			active.ProviderName, active.PublicProtocol, active.UpstreamProtocol = log.Route.Provider.Name, protocol, protocol
		})
		defer s.activeRequests.Delete(id)
		if source == "byok" {
			s.dispatchBusinessBYOK(state, r, b, route, path, &log)
		} else {
			s.dispatchBusinessInference(state, r, b, route, path, &log)
		}
		log.StatusCode = state.status
		if r.Context().Err() != nil && !state.wroteHeader {
			log.StatusCode, log.ErrorCode = 499, "cancelled"
		}
		s.storeRequestLog(r.Context(), log)
	})
	s.captureRequest(handler).ServeHTTP(w, r)
}

func (s *Server) dispatchBusinessInference(w http.ResponseWriter, r *http.Request, b businessProfile, route businessInferenceRoute, path string, log *logInput) {
	external := r.Header.Get("X-Rotakey-User-Id")
	if !validBusinessExternalID(external) {
		businessError(w, r, 400, "user_id_required", "Send a valid X-Rotakey-User-Id.")
		return
	}
	key, e := s.findBusinessKey(r.Context(), b.ID, external, "")
	if e != nil || key.Status != "active" || (key.Expires != nil && !key.Expires.After(time.Now())) {
		businessError(w, r, 403, "user_key_unavailable", "The user does not have an active inference key.")
		return
	}
	if log != nil {
		log.Credential.Label = key.ExternalID
	}
	query := url.Values{}
	for _, field := range []string{"output_modalities", "input_modalities", "supported_parameters", "endpoints", "limit", "offset", "cursor", "after", "before", "purpose", "index"} {
		if value := r.URL.Query().Get(field); value != "" {
			query.Set(field, value)
		}
	}
	if route.Mode == "catalog" || route.Mode == "capabilities" {
		if query.Get("output_modalities") == "" {
			query.Set("output_modalities", "all")
		}
		s.businessCatalog(w, r, key, query, route.Mode == "capabilities", strings.TrimSuffix(strings.TrimPrefix(path, "/v1/models/"), "/capabilities"))
		return
	}
	if r.Method == "GET" && (path == "/v1/files" || path == "/v1/containers" || path == "/v1/batches") {
		s.listBusinessResources(w, r, b, key, strings.TrimPrefix(path, "/v1/"))
		return
	}
	if strings.Contains(route.Path, "/{id}") {
		parts := strings.Split(path, "/")
		if !s.businessResourceOwned(r.Context(), b.ID, key, parts[3], parts[2]) {
			businessNotFound(w)
			return
		}
	}
	if path == "/v1/files" {
		query.Set("workspace_id", b.Workspace)
	}
	var body io.Reader
	model := ""
	if r.Method == "POST" {
		media := r.Header.Get("Content-Type")
		if strings.HasPrefix(media, "multipart/form-data") && (path == "/v1/files" || strings.HasSuffix(path, "/files")) {
			limit := businessLimit(s.cfg.MaxFileBytes, 100<<20)
			if r.ContentLength > limit {
				businessError(w, r, 413, "request_too_large", "File exceeds the configured upload limit.")
				return
			}
			body = http.MaxBytesReader(w, r.Body, limit)
		} else {
			limit := businessLimit(s.cfg.MaxMessageBytes, 32<<20)
			if path == "/v1/batches" {
				limit = businessLimit(s.cfg.MaxBatchBytes, 256<<20)
			}
			if strings.HasPrefix(path, "/v1/audio/") {
				limit = businessLimit(s.cfg.MaxAudioBytes, 26<<20)
			}
			raw, e := readRequestBody(w, r, limit)
			if e != nil {
				businessError(w, r, 413, "request_too_large", "Request exceeds the configured limit.")
				return
			}
			body = bytes.NewReader(raw)
			if strings.HasPrefix(media, "multipart/form-data") && path == "/v1/audio/transcriptions" {
				if data, err := audioPayload(raw, media); err == nil {
					model, _ = data["model"].(string)
					aliases, err := s.resolveBusinessCatalogIDs(r.Context(), []string{model})
					if err != nil {
						businessDBError(w)
						return
					}
					if upstream := aliases[model]; upstream != "" {
						raw, media, err = encodeAudioRequest(dispatchRequest{Raw: raw, ContentType: media}, upstream)
						if err != nil {
							businessError(w, r, 400, "invalid_request", "Invalid multipart audio upload.")
							return
						}
						r.Header.Set("Content-Type", media)
						body = bytes.NewReader(raw)
					}
					if log != nil {
						log.Route.Model.PublicAlias = model
					}
				}
			}
			if len(raw) > 0 && !strings.HasPrefix(media, "multipart/form-data") {
				data, e := decodeJSONMap(raw)
				if e != nil || data == nil || !validBusinessWorkspaceInput(data, b.Workspace) {
					businessError(w, r, 400, "invalid_request", "Invalid JSON or workspace selector.")
					return
				}
				model, _ = data["model"].(string)
				if log != nil {
					log.Route.Model.PublicAlias = model
				}
				if !s.businessReferencesOwned(r.Context(), b.ID, key, data) {
					businessError(w, r, 404, "resource_not_found", "A referenced resource is unavailable for this user and key.")
					return
				}
				rewritten, err := s.rewriteBusinessRequestModels(r.Context(), data, path == "/v1/batches")
				if err != nil {
					businessDBError(w)
					return
				}
				if rewritten {
					body = bytes.NewReader(encodeBusinessJSON(data))
				}
			}
		}
	}
	secret, e := s.vault.Decrypt(key.Cipher)
	if e != nil {
		businessDBError(w)
		return
	}
	ctx := r.Context()
	id := requestIDFromContext(r.Context())
	if route.Mode == "metadata" {
		s.updateActiveRequest(id, func(active *RequestLog) {
			active.ModelAlias, active.CredentialLabel = model, key.ExternalID
			active.State, active.Running = "running", true
		})
	}
	if route.Mode == "inference" {
		_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
		queuedAt := time.Now()
		s.updateActiveRequest(id, func(active *RequestLog) {
			active.ModelAlias, active.CredentialLabel = model, key.ExternalID
			active.QueuedAt, active.WaitReason = &queuedAt, "business_admission"
		})
		admission, release, e := s.enterBusinessAdmission(ctx, b, key, false)
		if e != nil {
			if ctx.Err() == nil {
				businessError(w, r, 503, "admission_unavailable", "Business inference admission is unavailable.")
			}
			return
		}
		defer release()
		ctx = admission
		s.updateActiveRequest(id, func(active *RequestLog) {
			active.QueueWaitMS = time.Since(queuedAt).Milliseconds()
			active.QueuedAt, active.WaitReason = nil, ""
			active.State, active.Running = "running", true
		})
	}
	timeout := 2 * time.Minute
	if route.Mode == "inference" {
		timeout = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	upstream, e := businessUpstream(ctx, r.Method, path, query, secret, body)
	if e != nil {
		businessError(w, r, 400, "invalid_request", "Request could not be prepared.")
		return
	}
	forwardBusinessInferenceHeaders(upstream.Header, r.Header)
	if route.Mode == "inference" && !s.startBusinessUsage(ctx, id, b, key, path, model) {
		businessError(w, r, 503, "usage_unavailable", "Request accounting is unavailable.")
		return
	}
	response, e := s.businessHTTPClient().Do(upstream)
	if e != nil {
		if r.Context().Err() != nil {
			if route.Mode == "inference" {
				s.finishBusinessUsage(r.Context(), id, 499, nil, false)
			}
			return
		}
		if log != nil {
			log.ErrorCode, log.ErrorMessage = "submission_unknown", "Upstream interrupted the request before headers."
		}
		if route.Mode == "inference" {
			s.finishBusinessUsage(r.Context(), id, 502, nil, false)
		}
		businessError(w, r, 502, "submission_unknown", "Upstream interrupted the request before headers. Check usage before sending another request.")
		return
	}
	defer response.Body.Close()
	s.relayBusinessResponse(w, r, b, key, route, path, id, response, secret, log)
}

func businessLimit(value, fallback int64) int64 {
	if value > 0 {
		return value
	}
	return fallback
}

func recordBusinessResponse(log *logInput, r *http.Request, response *http.Response, observer *openRouterObserver, err error) {
	if log == nil {
		return
	}
	log.InputTokens, log.OutputTokens = reportedUsageTokens(observer.usage)
	log.UpstreamRequestID = observer.generation
	switch {
	case err != nil && r.Context().Err() != nil:
		log.ErrorCode = "cancelled"
	case err != nil:
		log.ErrorCode = "response_interrupted"
	case response.StatusCode >= 400 || observer.streamError:
		log.ErrorCode = "upstream_error"
	}
}

func forwardBusinessInferenceHeaders(dst, src http.Header) {
	forwardOpenRouterHeaders(dst, src)
	for _, h := range []string{"Content-Type", "Accept", "Range", "If-None-Match", "If-Modified-Since", "X-OpenRouter-Title"} {
		if v := src.Get(h); v != "" {
			dst.Set(h, v)
		}
	}
}

func (s *Server) enterBusinessAdmission(ctx context.Context, b businessProfile, key businessUserKey, byok bool) (context.Context, func(), error) {
	token, e := newID("bizq")
	if e != nil {
		return ctx, nil, e
	}
	provider := Provider{ID: b.ID, MaxConcurrentRequests: b.MaxRunning}
	defer func() {
		if token != "" {
			s.removeAdmission(provider.ID, token)
		}
	}()
	for {
		if ctx.Err() != nil {
			return ctx, nil, ctx.Err()
		}
		var active bool
		if byok {
			e = s.db.QueryRow(ctx, `SELECT b.max_running,b.token_hash=$3
 FROM businesses b JOIN business_byok k ON k.business_id=b.id WHERE b.id=$1 AND k.revision=$2 AND k.external_id=$4`,
				b.ID, key.Hash, b.TokenHash, key.ExternalID).Scan(&provider.MaxConcurrentRequests, &active)
		} else {
			e = s.db.QueryRow(ctx, `SELECT b.max_running,b.token_hash=$3 AND k.status='active' AND (k.expires_at IS NULL OR k.expires_at>NOW())
 FROM businesses b JOIN business_keys k ON k.business_id=b.id WHERE b.id=$1 AND k.hash=$2`, b.ID, key.Hash, b.TokenHash).
				Scan(&provider.MaxConcurrentRequests, &active)
		}
		if e != nil || !active {
			return ctx, nil, errors.New("business or key no longer active")
		}
		reservation, _, _, wait, e := s.tryProviderAdmission(ctx, provider, token, nil, 0)
		if e != nil {
			return ctx, nil, e
		}
		if reservation.lease != nil {
			token = ""
			return guardProviderLease(ctx, reservation.lease)
		}
		timer := time.NewTimer(max(wait, admissionPoll))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx, nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *Server) businessResourceOwned(ctx context.Context, business string, k businessUserKey, id, kind string) bool {
	var found bool
	e := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM business_resources WHERE business_id=$1 AND user_id=$2 AND key_hash=$3 AND resource_id=$4 AND ($5='' OR kind=$5))`, business, k.UserID, k.Hash, id, kind).Scan(&found)
	return e == nil && found
}

func (s *Server) businessReferencesOwned(ctx context.Context, business string, k businessUserKey, data map[string]any) bool {
	for field, kind := range map[string]string{"file_id": "files", "input_file_id": "files", "container_id": "containers", "previous_response_id": "responses", "video_id": "videos"} {
		for _, id := range collectStringFields(data, field) {
			if !s.businessResourceOwned(ctx, business, k, id, kind) {
				return false
			}
		}
	}
	for _, id := range businessArrayReferences(data, "file_ids") {
		if !s.businessResourceOwned(ctx, business, k, id, "files") {
			return false
		}
	}
	return true
}

func businessArrayReferences(value any, name string) []string {
	var result []string
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			if key == name {
				if items, ok := child.([]any); ok {
					for _, item := range items {
						if id, ok := item.(string); ok {
							result = append(result, id)
						}
					}
				}
			} else {
				result = append(result, businessArrayReferences(child, name)...)
			}
		}
	case []any:
		for _, child := range node {
			result = append(result, businessArrayReferences(child, name)...)
		}
	}
	return result
}

func (s *Server) businessCatalog(w http.ResponseWriter, r *http.Request, key businessUserKey, query url.Values, single bool, model string) {
	secret, e := s.vault.Decrypt(key.Cipher)
	if e != nil {
		businessDBError(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	req, e := businessUpstream(ctx, "GET", "/v1/models/user", query, secret, nil)
	if e != nil {
		businessDBError(w)
		return
	}
	response, e := s.businessHTTPClient().Do(req)
	if e != nil {
		businessError(w, r, 502, "catalog_unavailable", "The upstream catalog is unavailable.")
		return
	}
	defer response.Body.Close()
	copyOpenRouterHeaders(w.Header(), response.Header)
	if response.StatusCode != 200 {
		body, _, _ := boundedBody(response.Body, 1<<20)
		s.writeResourceUpstreamError(w, r, messageModeOpenRouter, response.StatusCode, body, secret)
		return
	}
	identities, e := s.effectiveBusinessCatalogIdentities(ctx)
	if e != nil {
		businessDBError(w)
		return
	}
	if !single && len(identities) == 0 {
		w.WriteHeader(response.StatusCode)
		_ = relaySuccessfulStream(w, response.Body, nil)
		return
	}
	w.Header().Del("ETag")
	w.Header().Del("Last-Modified")
	raw, truncated, e := boundedBody(response.Body, 16<<20)
	if e != nil || truncated {
		businessError(w, r, 502, "catalog_unavailable", "The upstream catalog could not be read.")
		return
	}
	var envelope map[string]json.RawMessage
	var list []json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil || json.Unmarshal(envelope["data"], &list) != nil {
		businessError(w, r, 502, "catalog_unavailable", "The upstream catalog could not be decoded.")
		return
	}
	for i, item := range list {
		publicID, published := businessPublicCatalogItem(item, identities)
		list[i] = published
		if !single || publicID != model {
			continue
		}
		if strings.HasSuffix(r.PathValue("path"), "/capabilities") {
			facts, _ := openRouterModelFacts(item)
			writeJSON(w, 200, map[string]any{"model": model, "data": published, "capability_profile": facts, "source": "openrouter_user_catalog"})
			return
		}
		writeBusinessRaw(w, 200, published)
		return
	}
	if !single {
		envelope["data"] = encodeBusinessJSON(list)
		writeJSON(w, 200, envelope)
		return
	}
	businessNotFound(w)
}

func (s *Server) relayBusinessResponse(w http.ResponseWriter, r *http.Request, b businessProfile, k businessUserKey, route businessInferenceRoute, path, id string, response *http.Response, secret []byte, log *logInput) {
	usage := route.Mode == "inference"
	streaming := strings.Contains(response.Header.Get("Content-Type"), "text/event-stream")
	observer := newOpenRouterObserver(streaming, 2<<20)
	observer.generation = response.Header.Get("X-Generation-Id")
	if usage && observer.generation != "" {
		s.noteBusinessGeneration(r.Context(), id, observer.generation, response.StatusCode)
	}
	if response.StatusCode >= 400 {
		body, _, _ := boundedBody(response.Body, 1<<20)
		code, message := publicUpstreamError(response.StatusCode, "")
		if log != nil {
			log.ErrorCode, log.ErrorMessage = code, message
			log.UpstreamRequestID = observer.generation
			log.Attempts = append(log.Attempts, AttemptRecord{
				StatusCode: response.StatusCode, Error: upstreamErrorCode(body),
				ErrorMessage: upstreamErrorMessage(body, secret), FailurePhase: "upstream_rejection",
			})
		}
		if usage {
			s.finishBusinessUsage(r.Context(), id, response.StatusCode, observer, true)
		}
		businessError(w, r, response.StatusCode, code, message)
		return
	}
	kind := businessCreatedResource(r.Method, path)
	var source io.Reader = response.Body
	if kind != "" && !streaming && response.StatusCode/100 == 2 {
		body, e := io.ReadAll(io.LimitReader(source, (2<<20)+1))
		source = io.MultiReader(bytes.NewReader(body), response.Body)
		if e != nil {
			source = io.MultiReader(bytes.NewReader(body), &streamReadError{err: e})
		}
		if e == nil && len(body) <= 2<<20 {
			observer.consumeJSON(body)
			s.saveBusinessResource(r.Context(), b.ID, k, kind, id, observer)
		}
	}
	copyOpenRouterHeaders(w.Header(), response.Header)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(response.StatusCode)
	var evidence *streamEvidenceReader
	if streaming || strings.Contains(response.Header.Get("Content-Type"), "json") {
		source = io.TeeReader(source, observer)
	}
	if streaming {
		evidence = &streamEvidenceReader{source: source, secret: secret}
		source = newPublicErrorStream(evidence)
	}
	e := relaySuccessfulStream(w, source, nil)
	observer.finish()
	recordBusinessResponse(log, r, response, observer, e)
	if log != nil && evidence != nil && evidence.errorCode != "" {
		log.Attempts = append(log.Attempts, AttemptRecord{StatusCode: response.StatusCode, Stream: true,
			Error: evidence.errorCode, ErrorMessage: evidence.errorMessage, FailurePhase: "stream"})
		if e == nil {
			log.ErrorCode, log.ErrorMessage = "upstream_stream_error", publicStreamErrorMessage
		}
	}
	if kind != "" && response.StatusCode/100 == 2 {
		s.saveBusinessResource(r.Context(), b.ID, k, kind, id, observer)
	}
	if usage {
		s.finishBusinessUsage(r.Context(), id, response.StatusCode, observer, e == nil)
	}
}

func businessCreatedResource(method, path string) string {
	if method != "POST" {
		return ""
	}
	switch path {
	case "/v1/responses", "/v1/videos", "/v1/batches", "/v1/files", "/v1/containers":
		return strings.TrimPrefix(path, "/v1/")
	}
	if strings.HasPrefix(path, "/v1/containers/") && strings.HasSuffix(path, "/files") {
		return "container_files"
	}
	return ""
}

func (s *Server) saveBusinessResource(ctx context.Context, business string, k businessUserKey, kind, id string, o *openRouterObserver) {
	if o.responseID == "" || o.streamError {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, e := s.db.Exec(ctx, `INSERT INTO business_resources(business_id,resource_id,user_id,key_hash,kind,request_id,state) VALUES($1,$2,$3,$4,$5,$6,$7)
 ON CONFLICT(business_id,resource_id) DO UPDATE SET state=EXCLUDED.state
 WHERE business_resources.user_id=EXCLUDED.user_id AND business_resources.key_hash=EXCLUDED.key_hash`, business, o.responseID, k.UserID, k.Hash, kind, id, o.status)
	if e != nil {
		s.logger.Warn("business resource write failed", "request_id", id)
	}
}

func (s *Server) listBusinessResources(w http.ResponseWriter, r *http.Request, b businessProfile, k businessUserKey, kind string) {
	limit, offset := businessPage(r)
	rows, e := s.db.Query(r.Context(), `SELECT resource_id,state FROM business_resources WHERE business_id=$1 AND user_id=$2 AND key_hash=$3 AND kind=$4 ORDER BY resource_id LIMIT $5 OFFSET $6`, b.ID, k.UserID, k.Hash, kind, limit, offset)
	if e != nil {
		businessDBError(w)
		return
	}
	defer rows.Close()
	data := []map[string]string{}
	for rows.Next() {
		var id, state string
		if rows.Scan(&id, &state) != nil {
			businessDBError(w)
			return
		}
		data = append(data, map[string]string{"id": id, "status": state, "object": strings.TrimSuffix(kind, "s")})
	}
	if rows.Err() != nil {
		businessDBError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data, "offset": offset})
}
