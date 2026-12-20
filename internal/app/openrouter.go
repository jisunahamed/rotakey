package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const messageModeOpenRouter = "openrouter_native"

func isInferencePath(path string) bool {
	switch path {
	case "/v1/images/generations", "/v1/messages", "/v1/chat/completions", "/v1/responses", "/v1/responses/compact", "/v1/embeddings", "/v1/images", "/v1/videos", "/v1/rerank", "/v1/batches", "/alpha/decisions", "/alpha/extractions", "/api/admin/playground/run":
		return true
	}
	return isAudioPath(path)
}

func isOpenRouterProvider(p Provider) bool {
	u, err := url.Parse(p.BaseURL)
	return err == nil && strings.EqualFold(u.Hostname(), "openrouter.ai")
}

func openRouterPath(req dispatchRequest) string {
	switch req.PublicMode {
	case messageModeChat:
		return "/chat/completions"
	case messageModeResponses:
		return "/responses"
	case messageModeAnthropic:
		return "/messages"
	case messageModeEmbeddings:
		return "/embeddings"
	}
	return "/" + strings.TrimPrefix(req.Endpoint, "/")
}

// Native routing is independent of APIFormat and learned generic repairs. The
// upstream accepts all three conversation wire protocols for its text models.
func openRouterSupports(route routeRuntime, req dispatchRequest) bool {
	if paths := route.Model.CapabilityProfile["inference_endpoints"]; paths != "" {
		path := openRouterPath(req)
		if !strings.HasPrefix(path, "/alpha/") {
			path = "/v1" + path
		}
		return slices.Contains(strings.Split(paths, ","), path)
	}
	kind := route.Model.CapabilityProfile["model_type"]
	switch req.PublicMode {
	case messageModeAudio:
		if req.Endpoint == "audio/translations" {
			return false
		}
		if req.Endpoint == "audio/speech" {
			return kind == "audio_speech" || route.Model.CapabilityProfile[req.Endpoint] == "native"
		}
		return kind == "audio_transcription" || route.Model.CapabilityProfile[req.Endpoint] == "native"
	case messageModeEmbeddings:
		return route.Model.SupportsEmbeddings || kind == "embeddings"
	case messageModeOpenRouter:
		if req.Endpoint == "batches" {
			return true
		}
		if req.Endpoint == "images" {
			return route.Model.CapabilityProfile["image_generation"] == "native"
		}
		return route.Model.CapabilityProfile[req.Endpoint] == "native"
	default:
		return kind == "" || kind == "text" || kind == "chat" || kind == "audio" || kind == "multimodal"
	}
}

func (s *Server) openRouterPlan(ctx context.Context, req dispatchRequest, route routeRuntime) (upstreamPlan, error) {
	if !openRouterSupports(route, req) {
		return upstreamPlan{}, fmt.Errorf("model does not support %s", req.Endpoint)
	}
	payload := cloneRequest(req.Public)
	payload["model"] = route.Model.UpstreamModel
	path := openRouterPath(req)
	if req.PublicMode == messageModeAudio && strings.HasPrefix(req.ContentType, "multipart/") {
		var err error
		payload, err = openRouterAudioMultipart(req)
		if err != nil {
			return upstreamPlan{}, err
		}
		payload["model"] = route.Model.UpstreamModel
	}
	if req.PublicMode == messageModeChat || req.PublicMode == messageModeResponses || req.PublicMode == messageModeAnthropic {
		s.openRouterSession(payload, req.Headers, route.Model.UpstreamModel)
	}
	s.optimizeOpenRouterPromptCache(ctx, req, route, payload)
	if req.Endpoint == "batches" {
		if err := prepareOpenRouterBatch(payload, req.Alias, route.Model.UpstreamModel); err != nil {
			return upstreamPlan{}, err
		}
	}
	normalizeToolSchemas(payload)
	encoded, err := json.Marshal(payload)
	if err != nil {
		return upstreamPlan{}, err
	}
	// Reserve text quotas without modifying output caps or inventing media tokens.
	var input, tokens int64
	if req.PublicMode != messageModeAudio && req.PublicMode != messageModeOpenRouter {
		input = estimateInputTokens(req.Raw, route.Model.Tokenizer)
		tokens = input + currentOutputCap(payload, "openai", req.Endpoint)
	}
	format := "openai"
	if path == "/messages" {
		format = "anthropic"
	}
	return upstreamPlan{NativeOpenRouter: true, ContentType: "application/json", Path: path, Format: format, Payload: payload, Encoded: encoded, InputEstimate: input, TokenCost: tokens}, nil
}

// An identifier is an affinity hint, never authentication. Native body/header
// precedence belongs to OpenRouter; synthesize only when the client sent none.
func (s *Server) openRouterSession(payload map[string]any, headers http.Header, model string) {
	if payload["session_id"] != nil || headers.Get("X-Session-Id") != "" || payload["prompt_cache_key"] != nil {
		return
	}
	session := headers.Get("X-Rotakey-Session-Id")
	user := headers.Get("X-Rotakey-User-Id")
	if session == "" {
		return
	} // Never infer distinct users from an IP/shared key.
	mac := hmac.New(sha256.New, s.cfg.MasterKey)
	for _, item := range []string{"rotakey-session-v1", user, session, model} {
		_, _ = mac.Write([]byte(fmt.Sprintf("%d:%s", len(item), item)))
	}
	payload["session_id"] = "rk_" + hex.EncodeToString(mac.Sum(nil))
}

func forwardOpenRouterHeaders(dst, src http.Header) {
	for _, name := range []string{"X-Session-Id", "X-OpenRouter-Cache", "X-OpenRouter-Cache-TTL", "X-OpenRouter-Cache-Clear", "X-OpenRouter-Metadata", "HTTP-Referer", "X-Title", "Anthropic-Version", "Anthropic-Beta"} {
		if value := src.Get(name); value != "" {
			dst.Set(name, value)
		}
	}
}

func copyOpenRouterHeaders(dst, src http.Header) {
	for _, name := range []string{"Content-Type", "Content-Disposition", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified", "Location", "Retry-After", "X-Generation-Id", "X-OpenRouter-Cache-Status", "X-OpenRouter-Cache-Age", "X-OpenRouter-Cache-TTL", "X-OpenRouter-Cache-Source-Id"} {
		if value := src.Get(name); value != "" {
			dst.Set(name, value)
		}
	}
}

func openRouterAudioMultipart(req dispatchRequest) (map[string]any, error) {
	_, params, err := mime.ParseMediaType(req.ContentType)
	if err != nil || params["boundary"] == "" {
		return nil, fmt.Errorf("invalid multipart boundary")
	}
	reader := multipart.NewReader(bytes.NewReader(req.Raw), params["boundary"])
	payload := map[string]any{}
	found := false
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		value, err := io.ReadAll(part)
		if err != nil {
			return nil, err
		}
		if part.FormName() == "file" {
			if found {
				return nil, fmt.Errorf("send exactly one audio file")
			}
			found = true
			format := strings.TrimPrefix(strings.ToLower(part.FileName()[strings.LastIndex(part.FileName(), ".")+1:]), ".")
			if format == "" {
				return nil, fmt.Errorf("audio file requires a format extension")
			}
			payload["input_audio"] = map[string]any{"data": base64.StdEncoding.EncodeToString(value), "format": format}
		} else if part.FormName() != "" {
			payload[part.FormName()] = string(value)
		}
		_ = part.Close()
	}
	if !found {
		return nil, fmt.Errorf("an audio file is required")
	}
	return payload, nil
}

func (s *Server) handleOpenRouterInference(w http.ResponseWriter, r *http.Request) {
	endpoint := strings.TrimPrefix(r.URL.Path, "/v1/")
	if strings.HasPrefix(r.URL.Path, "/alpha/") {
		endpoint = strings.TrimPrefix(r.URL.Path, "/")
	}
	s.handleNativeOpenRouter(w, r, endpoint)
}

// Only registered inference paths reach this handler; this is not an arbitrary
// URL proxy and cannot expose OpenRouter management APIs.
func (s *Server) handleNativeOpenRouter(w http.ResponseWriter, r *http.Request, endpoint string) {
	raw, err := readRequestBody(w, r, max(s.cfg.MaxRequestBytes, s.cfg.MaxMessageBytes))
	if err != nil {
		writeError(w, 413, "request_too_large", "Request exceeds the configured limit.")
		return
	}
	payload, err := decodeJSONMap(raw)
	if err != nil || payload == nil {
		writeError(w, 400, "invalid_request", "A JSON object is required.")
		return
	}
	alias, _ := payload["model"].(string)
	if alias == "" {
		alias = r.Header.Get("X-Rotakey-Model")
	}
	settings, _, err := s.settings(r.Context())
	if err != nil {
		writeError(w, 503, "settings_unavailable", "Gateway settings unavailable.")
		return
	}
	routes, err := s.resolveRoutes(r.Context(), alias, settings.RoutingMode)
	if err != nil {
		writeError(w, 404, "model_not_found", "An enabled model alias is required.")
		return
	}
	req := dispatchRequest{RequestID: requestIDFromContext(r.Context()), Started: time.Now(), Endpoint: endpoint, Alias: alias, Raw: raw, Public: payload, PublicMode: messageModeOpenRouter}
	req.Stream, _ = payload["stream"].(bool)
	usable := []routeRuntime{}
	for _, route := range routes {
		if (isOpenRouterProvider(route.Provider) && openRouterSupports(route, req)) || (s.owner != nil && isDealQubaxImage(route, req)) {
			usable = append(usable, route)
		}
	}
	if len(usable) == 0 {
		writeError(w, 400, "unsupported_endpoint", "No configured route supports this model and endpoint.")
		return
	}
	s.beginActiveRequest(req.RequestID, endpoint, req.Started)
	defer s.activeRequests.Delete(req.RequestID)
	s.servePooled(w, r, req, usable, "")
}

func openRouterURL(provider Provider, path string) string {
	base := strings.TrimRight(provider.BaseURL, "/")
	if strings.HasPrefix(path, "/alpha/") {
		base = strings.TrimSuffix(base, "/v1")
	}
	return base + path
}
