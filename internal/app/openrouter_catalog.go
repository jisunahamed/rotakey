package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Preserve typed provider metadata rather than flattening supported parameter
// schemas, modality limits, voices or pricing into string booleans.
type openRouterModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextLength int    `json:"context_length"`
	Architecture  struct {
		Input  []string `json:"input_modalities"`
		Output []string `json:"output_modalities"`
	} `json:"architecture"`
	Supported   json.RawMessage `json:"supported_parameters"`
	Pricing     json.RawMessage `json:"pricing"`
	Endpoints   json.RawMessage `json:"endpoints"`
	TopProvider struct {
		ContextLength       int `json:"context_length"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	} `json:"top_provider"`
}

func openRouterInferencePaths(raw json.RawMessage) []string {
	var declared []string
	if json.Unmarshal(raw, &declared) != nil || declared == nil {
		return nil
	}
	paths := []string{}
	for _, value := range declared {
		path := strings.TrimPrefix(value, "/api")
		if route, ok := findBusinessInferenceRoute(http.MethodPost, path); ok && route.Mode == "inference" {
			paths = appendUniqueStrings(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

func openRouterModelType(output []string) string {
	if !slices.Contains(output, "text") {
		for _, kind := range []string{"embeddings", "rerank", "decisions", "transcription", "speech", "image", "video"} {
			if slices.Contains(output, kind) {
				switch kind {
				case "transcription":
					return "audio_transcription"
				case "speech":
					return "audio_speech"
				default:
					return kind
				}
			}
		}
	}
	return "text"
}

func openRouterModelFacts(raw json.RawMessage) (map[string]string, error) {
	var m openRouterModel
	if err := json.Unmarshal(raw, &m); err != nil || m.ID == "" {
		return nil, fmt.Errorf("invalid OpenRouter catalog model")
	}
	p := map[string]string{"capability_source": "openrouter_catalog", "verification": "catalog", "upstream_protocol": "openrouter_native", "realtime": "unsupported", "availability": "catalog_visible"}
	p["context_window"] = strconv.Itoa(max(m.ContextLength, m.TopProvider.ContextLength))
	if m.TopProvider.MaxCompletionTokens > 0 {
		p["max_output_tokens"] = strconv.Itoa(m.TopProvider.MaxCompletionTokens)
	}
	p["input_modalities"] = strings.Join(m.Architecture.Input, ",")
	p["output_modalities"] = strings.Join(m.Architecture.Output, ",")
	supported := []string{}
	if json.Unmarshal(m.Supported, &supported) != nil {
		var dict map[string]json.RawMessage
		_ = json.Unmarshal(m.Supported, &dict)
		for key := range dict {
			supported = append(supported, key)
		}
	}
	for _, feature := range []string{"thinking", "tools", "parallel_tool_calls", "structured_outputs", "json_output", "images", "audio_input", "audio_output", "streaming"} {
		p[feature] = "unknown"
	}
	for param, feature := range map[string]string{"reasoning": "thinking", "reasoning_effort": "thinking", "tools": "tools", "parallel_tool_calls": "parallel_tool_calls", "structured_outputs": "structured_outputs", "response_format": "json_output"} {
		if slices.Contains(supported, param) {
			p[feature] = "catalog_supported"
		}
	}
	if slices.Contains(supported, "reasoning_effort") || slices.Contains(supported, "reasoning") {
		p["reasoning_levels"] = "none,minimal,low,medium,high,xhigh"
		p["reasoning_levels_source"] = "openrouter_parameter_enum; endpoint/model restrictions may apply"
		p["thinking_control"] = "openrouter_reasoning"
	}
	if slices.Contains(m.Architecture.Input, "image") {
		p["images"] = "catalog_supported"
	}
	if slices.Contains(m.Architecture.Input, "audio") {
		p["audio_input"] = "catalog_supported"
	}
	if slices.Contains(m.Architecture.Output, "audio") {
		p["audio_output"] = "catalog_supported"
	}
	p["model_type"] = openRouterModelType(m.Architecture.Output)
	switch p["model_type"] {
	case "audio_transcription":
		p["audio/transcriptions"] = "native"
	case "audio_speech":
		p["audio/speech"] = "native"
	case "image":
		p["image_generation"] = "native"
	case "video":
		p["videos"] = "native"
	case "rerank":
		p["rerank"] = "native"
	case "decisions":
		p["alpha/decisions"] = "native"
	case "embeddings":
		p["embeddings"] = "native"
	default:
		p["chat"], p["responses"], p["messages"] = "native", "native", "native"
		// Transport support is distinct from every output modality being streamable.
		p["streaming"] = "native"
	}
	if slices.Contains(m.Architecture.Output, "image") {
		p["image_generation"] = "native"
	}
	p["inference_endpoints"] = strings.Join(openRouterInferencePaths(m.Endpoints), ",")
	return p, nil
}

func openRouterCatalogDiscovery(raw json.RawMessage) (DiscoveredModel, error) {
	var m openRouterModel
	facts, err := openRouterModelFacts(raw)
	if err != nil {
		return DiscoveredModel{}, err
	}
	_ = json.Unmarshal(raw, &m)
	capabilities := []string{}
	for name, key := range map[string]string{"vision": "images", "reasoning": "thinking", "tools": "tools", "streaming": "streaming", "json_mode": "json_output"} {
		if capabilityState(facts[key]) == "supported" {
			capabilities = append(capabilities, name)
		}
	}
	return DiscoveredModel{ID: m.ID, OwnedBy: m.Name, ContextWindow: max(m.ContextLength, m.TopProvider.ContextLength), Capabilities: capabilities, ModelType: facts["model_type"], Metadata: raw}, nil
}

func (s *Server) saveOpenRouterCatalog(ctx context.Context, provider Provider, models []DiscoveredModel) error {
	if !isOpenRouterProvider(provider) {
		return nil
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, m := range models {
		if len(m.Metadata) == 0 {
			continue
		}
		facts, err := openRouterModelFacts(m.Metadata)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO openrouter_catalog(provider_id,model_id,metadata) VALUES($1,$2,$3) ON CONFLICT(provider_id,model_id) DO UPDATE SET metadata=EXCLUDED.metadata,refreshed_at=NOW()`, provider.ID, m.ID, m.Metadata); err != nil {
			return err
		}
		encoded, _ := json.Marshal(facts)
		if _, err = tx.Exec(ctx, `UPDATE model_routes SET capability_profile=capability_profile || $3::jsonb,capabilities_checked_at=NOW(),capability_status='catalog_verified',capability_error='' WHERE provider_id=$1 AND upstream_model=$2`, provider.ID, m.ID, encoded); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Server) openRouterLoop(ctx context.Context) {
	s.refreshOpenRouterCatalogs(ctx)
	timer := time.NewTicker(15 * time.Minute)
	defer timer.Stop()
	settlement := time.NewTicker(time.Minute)
	defer settlement.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.refreshOpenRouterCatalogs(ctx)
		case <-settlement.C:
			s.reconcileOpenRouterUsage(ctx)
			s.pollOpenRouterJobs(ctx)
		}
	}
}

func (s *Server) refreshOpenRouterCatalogs(ctx context.Context) {
	rows, err := s.db.Query(ctx, `SELECT `+providerColumns+` FROM providers WHERE enabled=TRUE`)
	if err != nil {
		return
	}
	providers := []Provider{}
	for rows.Next() {
		p, e := scanProvider(rows)
		if e == nil && isOpenRouterProvider(p) {
			providers = append(providers, p)
		}
	}
	rows.Close()
	for _, p := range providers {
		jobCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		credentials, err := s.loadCredentials(jobCtx, p.ID, "")
		if err == nil && len(credentials) > 0 {
			result := inspectProviderSecretWithProtocol(jobCtx, p, credentials[0].Secret, false)
			if result.CatalogAvailable {
				err = s.saveOpenRouterCatalog(jobCtx, p, result.Models)
			} else {
				err = fmt.Errorf("catalog unavailable: %s", result.Warning)
			}
		}
		if err != nil {
			s.logger.Warn("OpenRouter catalog refresh failed; retaining last successful catalog", "provider_id", p.ID, "error", err)
		}
		cancel()
	}
}

func (s *Server) openRouterCapabilityMetadata(ctx context.Context, route routeRuntime) map[string]any {
	var metadata, endpoints []byte
	var refreshed time.Time
	var endpointTime *time.Time
	err := s.db.QueryRow(ctx, `SELECT metadata,endpoints,refreshed_at,endpoints_refreshed_at FROM openrouter_catalog WHERE provider_id=$1 AND model_id=$2`, route.Provider.ID, route.Model.UpstreamModel).Scan(&metadata, &endpoints, &refreshed, &endpointTime)
	if err != nil {
		return map[string]any{"source": "openrouter_catalog", "status": "unknown", "realtime": map[string]any{"supported": false, "reason": "No verified OpenRouter realtime transport"}}
	}
	result := map[string]any{"source": "openrouter_catalog", "refreshed_at": refreshed, "stale": time.Since(refreshed) > 30*time.Minute, "realtime": map[string]any{"supported": false, "reason": "No verified OpenRouter realtime transport"}}
	var model any
	_ = json.Unmarshal(metadata, &model)
	result["model"] = model
	if len(endpoints) > 0 {
		var value any
		_ = json.Unmarshal(endpoints, &value)
		result["provider_endpoints"] = value
		result["endpoints_refreshed_at"] = endpointTime
	}
	return result
}

func (s *Server) refreshOpenRouterEndpoints(ctx context.Context, route routeRuntime) {
	var fresh bool
	_ = s.db.QueryRow(ctx, `SELECT endpoints_refreshed_at>NOW()-INTERVAL '1 hour' FROM openrouter_catalog WHERE provider_id=$1 AND model_id=$2`, route.Provider.ID, route.Model.UpstreamModel).Scan(&fresh)
	if fresh {
		return
	}
	credentials, err := s.loadCredentials(ctx, route.Provider.ID, route.Model.ID)
	if err != nil || len(credentials) == 0 {
		return
	}
	path := "/models/" + escapeOpenRouterModel(route.Model.UpstreamModel) + "/endpoints"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(route.Provider.BaseURL, "/")+path, nil)
	if err != nil {
		return
	}
	applyProviderHeaders(req, route.Provider, credentials[0].Secret)
	client, err := upstreamClient(route.Provider)
	if err != nil {
		return
	}
	response, err := client.Do(req)
	if err != nil {
		return
	}
	defer response.Body.Close()
	body, truncated, err := boundedBody(response.Body, 4<<20)
	if err != nil || truncated || response.StatusCode != 200 || !json.Valid(body) {
		return
	}
	_, err = s.db.Exec(ctx, `UPDATE openrouter_catalog SET endpoints=$3,endpoints_refreshed_at=NOW() WHERE provider_id=$1 AND model_id=$2`, route.Provider.ID, route.Model.UpstreamModel, body)
	if err != nil {
		s.logger.Warn("OpenRouter endpoint metadata write failed", "error", err)
	}
}

func escapeOpenRouterModel(id string) string {
	parts := strings.Split(id, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func enrichOpenRouterCatalog(ctx context.Context, client *http.Client, p Provider, secret []byte, models []DiscoveredModel) []DiscoveredModel {
	index := map[string]int{}
	for i, m := range models {
		index[m.ID] = i
	}
	for _, source := range []struct{ path, field, modality string }{{"/audio/speech/models", "speech_catalog", "speech"}, {"/images/models", "image_catalog", "image"}} {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(p.BaseURL, "/")+source.path, nil)
		if err != nil {
			continue
		}
		applyProviderHeaders(request, p, secret)
		response, err := client.Do(request)
		if err != nil {
			continue
		}
		body, truncated, err := boundedBody(response.Body, 8<<20)
		_ = response.Body.Close()
		if err != nil || truncated || response.StatusCode != 200 {
			continue
		}
		var envelope struct {
			Data []json.RawMessage `json:"data"`
		}
		if json.Unmarshal(body, &envelope) != nil {
			continue
		}
		for _, raw := range envelope.Data {
			var specialized map[string]any
			if json.Unmarshal(raw, &specialized) != nil {
				continue
			}
			id, _ := specialized["id"].(string)
			if id == "" {
				continue
			}
			metadata := map[string]any{}
			if i, ok := index[id]; ok {
				_ = json.Unmarshal(models[i].Metadata, &metadata)
			} else {
				metadata["id"] = id
				metadata["architecture"] = map[string]any{"input_modalities": []string{"text"}, "output_modalities": []string{source.modality}}
			}
			metadata[source.field] = specialized
			encoded, _ := json.Marshal(metadata)
			model, err := openRouterCatalogDiscovery(encoded)
			if err != nil {
				continue
			}
			if i, ok := index[id]; ok {
				models[i] = model
			} else {
				index[id] = len(models)
				models = append(models, model)
			}
		}
	}
	slices.SortFunc(models, func(a, b DiscoveredModel) int { return strings.Compare(a.ID, b.ID) })
	return models
}
