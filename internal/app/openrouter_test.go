package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestOpenRouterManifestRoutesRegistered(t *testing.T) {
	var manifest struct {
		Inference []struct{ Method, Path string }
		Resources struct{ Paths []string }
	}
	if err := json.Unmarshal(openRouterManifest, &manifest); err != nil {
		t.Fatal(err)
	}
	mux := (&Server{}).routes()
	for _, item := range manifest.Inference {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(item.Method, item.Path, nil))
		if response.Code != http.StatusUnauthorized {
			t.Errorf("%s %s returned %d without credentials", item.Method, item.Path, response.Code)
		}
	}
	for _, pattern := range manifest.Resources.Paths {
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", "test-id", "{file_id}", "test-file").Replace(path)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		if response.Code != http.StatusUnauthorized {
			t.Errorf("%s returned %d without credentials", pattern, response.Code)
		}
	}
}

func openRouterTestRoute() routeRuntime {
	return routeRuntime{Provider: Provider{ID: "or", BaseURL: "https://openrouter.ai/api/v1", APIFormat: "openai"}, Model: ModelRoute{ID: "m", UpstreamModel: "vendor/model", PublicAlias: "alias", SupportsChat: true, CapabilityProfile: map[string]string{"model_type": "text"}}}
}

func TestOpenRouterNativeProtocolsPreserveControls(t *testing.T) {
	for _, tc := range []struct{ mode, path string }{{messageModeChat, "/chat/completions"}, {messageModeResponses, "/responses"}, {messageModeAnthropic, "/messages"}} {
		t.Run(tc.mode, func(t *testing.T) {
			route := openRouterTestRoute()
			route.Provider.InferenceEndpoint = "responses"
			route.Provider.APIFormat = "anthropic"
			route.Model.StripParameters = []string{"reasoning", "cache_control"}
			payload := map[string]any{"model": "alias", "messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image", "source": map[string]any{"type": "base64", "data": "data"}, "cache_control": map[string]any{"type": "ephemeral"}}}}}, "reasoning": map[string]any{"effort": "high"}, "thinking": map[string]any{"type": "adaptive"}, "tools": []any{map[string]any{"name": "f", "input_schema": map[string]any{"type": "object"}}}, "future_extension": map[string]any{"keep": true}}
			original := mustJSON(payload)
			plan, err := (&Server{}).buildPlan(context.Background(), dispatchRequest{PublicMode: tc.mode, Public: payload, Raw: original}, route, dispatchState{Removed: []string{"future_extension"}})
			if err != nil {
				t.Fatal(err)
			}
			if !plan.NativeOpenRouter || plan.Translated || plan.Path != tc.path {
				t.Fatalf("wrong native plan: %+v", plan)
			}
			for key, value := range payload {
				if key != "model" && !reflect.DeepEqual(value, plan.Payload[key]) {
					t.Fatalf("field %s changed", key)
				}
			}
			if plan.Payload["model"] != "vendor/model" || !bytes.Equal(original, mustJSON(payload)) {
				t.Fatal("alias mapping mutated caller")
			}
			if _, ok := plan.Payload["max_tokens"]; ok {
				t.Fatal("invented output cap")
			}
		})
	}
}

func TestOpenRouterSessionPrecedenceAndIsolation(t *testing.T) {
	s := &Server{cfg: Config{MasterKey: bytes.Repeat([]byte{1}, 32)}}
	headers := http.Header{"X-Rotakey-User-Id": []string{"alice"}, "X-Rotakey-Session-Id": []string{"conversation"}}
	first := map[string]any{}
	s.openRouterSession(first, headers, "model")
	same := map[string]any{}
	s.openRouterSession(same, headers, "model")
	if first["session_id"] != same["session_id"] || first["session_id"] == nil {
		t.Fatal("unstable session")
	}
	headers.Set("X-Rotakey-User-Id", "bob")
	other := map[string]any{}
	s.openRouterSession(other, headers, "model")
	if first["session_id"] == other["session_id"] {
		t.Fatal("user namespace collision")
	}
	body := map[string]any{"session_id": "native"}
	s.openRouterSession(body, headers, "model")
	if body["session_id"] != "native" {
		t.Fatal("native session overwritten")
	}
	body = map[string]any{"prompt_cache_key": "client"}
	s.openRouterSession(body, headers, "model")
	if body["session_id"] != nil {
		t.Fatal("prompt_cache_key precedence lost")
	}
	body = map[string]any{}
	s.openRouterSession(body, http.Header{}, "model")
	if len(body) != 0 {
		t.Fatal("invented user identity")
	}
}

func TestOpenRouterCatalogAllModalitiesAndTypedMetadata(t *testing.T) {
	for _, tc := range []struct{ modality, kind, endpoint string }{{"text", "text", ""}, {"speech", "audio_speech", "audio/speech"}, {"transcription", "audio_transcription", "audio/transcriptions"}, {"image", "image", "images"}, {"video", "video", "videos"}, {"embeddings", "embeddings", "embeddings"}, {"rerank", "rerank", "rerank"}, {"decisions", "decisions", "alpha/decisions"}} {
		raw := mustJSON(map[string]any{"id": "vendor/" + tc.modality, "context_length": 1000000, "architecture": map[string]any{"input_modalities": []string{"text", "image"}, "output_modalities": []string{tc.modality}}, "supported_parameters": []string{"reasoning", "tools"}, "pricing": map[string]any{"prompt": "0.0000001", "image": map[string]any{"unit": "image"}}})
		m, err := openRouterCatalogDiscovery(raw)
		if err != nil {
			t.Fatal(err)
		}
		if m.ModelType != tc.kind || !bytes.Equal(raw, m.Metadata) {
			t.Fatalf("lost catalog %s: %+v", tc.modality, m)
		}
		p, err := openRouterModelFacts(raw)
		if err != nil {
			t.Fatal(err)
		}
		if p["context_window"] != "1000000" || p["realtime"] != "unsupported" {
			t.Fatal(p)
		}
		if tc.endpoint != "" && p[tc.endpoint] != "native" && !(tc.endpoint == "images" && p["image_generation"] == "native") {
			t.Fatalf("missing endpoint %s", tc.endpoint)
		}
	}
}

func TestOpenRouterDeclaredEndpointsDriveNativeRoutingAndPlayground(t *testing.T) {
	for _, tc := range []struct {
		path string
		req  dispatchRequest
	}{
		{"/alpha/decisions", dispatchRequest{PublicMode: messageModeOpenRouter, Endpoint: "alpha/decisions"}},
		{"/alpha/extractions", dispatchRequest{PublicMode: messageModeOpenRouter, Endpoint: "alpha/extractions"}},
		{"/v1/embeddings", dispatchRequest{PublicMode: messageModeEmbeddings}},
		{"/v1/rerank", dispatchRequest{PublicMode: messageModeOpenRouter, Endpoint: "rerank"}},
		{"/v1/images", dispatchRequest{PublicMode: messageModeOpenRouter, Endpoint: "images"}},
		{"/v1/videos", dispatchRequest{PublicMode: messageModeOpenRouter, Endpoint: "videos"}},
		{"/v1/audio/speech", dispatchRequest{PublicMode: messageModeAudio, Endpoint: "audio/speech"}},
		{"/v1/audio/transcriptions", dispatchRequest{PublicMode: messageModeAudio, Endpoint: "audio/transcriptions"}},
		{"/v1/batches", dispatchRequest{PublicMode: messageModeOpenRouter, Endpoint: "batches"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			raw := mustJSON(map[string]any{"id": "vendor/example", "endpoints": []string{"/api" + tc.path, "/api/v1/models/vendor/example/endpoints"}})
			profile, err := openRouterModelFacts(raw)
			if err != nil || profile["inference_endpoints"] != tc.path {
				t.Fatalf("incorrect public endpoints: %v %v", profile, err)
			}
			route := routeRuntime{Provider: Provider{BaseURL: "https://openrouter.ai/api/v1"}, Model: ModelRoute{CapabilityProfile: profile, SupportsChat: true}}
			if !openRouterSupports(route, tc.req) || openRouterSupports(route, dispatchRequest{PublicMode: messageModeChat}) {
				t.Fatal("routing ignored declared upstream endpoints")
			}
			for _, mode := range []string{playgroundProtocolAuto, playgroundProtocolChat} {
				if _, err := choosePlaygroundProtocol([]routeRuntime{route}, mode); err == nil {
					t.Fatal("chat Playground accepted a dedicated-only route")
				}
			}
		})
	}
}
func TestOpenRouterObserverFragmentedMultilineAndLateUsage(t *testing.T) {
	o := newOpenRouterObserver(true, 10)
	wire := ": OPENROUTER PROCESSING\r\n\r\ndata: {\"id\":\"gen-x\",\n" + "data: \"usage\":{\"prompt_tokens\":100,\"completion_tokens\":3,\"prompt_tokens_details\":{\"cached_tokens\":80},\"cost\":0.00001}}\n\n" + "data: [DONE]\n\n"
	for i := 0; i < len(wire); i += 3 {
		_, _ = o.Write([]byte(wire[i:min(i+3, len(wire))]))
	}
	o.finish()
	input, output := reportedUsageTokens(o.usage)
	if input != 100 || output != 3 || o.generation != "gen-x" {
		t.Fatalf("lost usage: %+v", o)
	}
	if decimalCost(o.usage["cost"]) == nil {
		t.Fatal("lost cost")
	}
	large := newOpenRouterObserver(true, 10)
	_, _ = large.Write([]byte("data: " + strings.Repeat("x", (1<<20)+10) + "\n\ndata: {\"usage\":{\"input_tokens\":0,\"output_tokens\":0}}\n\n"))
	large.finish()
	if _, ok := large.usage["input_tokens"]; !ok {
		t.Fatal("large content event hid later usage")
	}
}

func TestOpenRouterAudioMultipartConvertsOnlyTransport(t *testing.T) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	_ = writer.WriteField("model", "alias")
	_ = writer.WriteField("language", "bn")
	file, _ := writer.CreateFormFile("file", "voice.wav")
	_, _ = file.Write([]byte{0, 1, 2, 3})
	_ = writer.Close()
	payload, err := openRouterAudioMultipart(dispatchRequest{ContentType: writer.FormDataContentType(), Raw: buf.Bytes()})
	if err != nil {
		t.Fatal(err)
	}
	input := payload["input_audio"].(map[string]any)
	if input["data"] != "AAECAw==" || input["format"] != "wav" || payload["language"] != "bn" {
		t.Fatal(payload)
	}
}

func TestOpenRouterCacheWriteEconomicsAndExplicitControls(t *testing.T) {
	if !cacheWriteBreaksEven([]byte(`{"prompt":"1","input_cache_read":"0.1","input_cache_write":"1.25"}`)) {
		t.Fatal("profitable reuse rejected")
	}
	for _, raw := range []string{`{}`, `{"prompt":"1","input_cache_read":"1","input_cache_write":"1.25"}`, `{"prompt":"1","input_cache_read":"0.1","input_cache_write":"5"}`} {
		if cacheWriteBreaksEven([]byte(raw)) {
			t.Fatalf("unsafe cache economics %s", raw)
		}
	}
	if !containsCacheControl(map[string]any{"messages": []any{map[string]any{"cache_control": map[string]any{"type": "ephemeral"}}}}) {
		t.Fatal("nested client cache control lost")
	}
}

func TestOpenRouterSuccessfulWireIsUnchangedWithZeroUsage(t *testing.T) {
	for _, tc := range []struct{ kind, body string }{{"application/json", `{"id":"gen-free","choices":[{"message":{"content":"answer","reasoning":"reason"}}],"usage":{"prompt_tokens":0,"completion_tokens":0,"cost":0}}`}, {"text/event-stream", ": keepalive\n\ndata: {\"choices\":[{\"delta\":{\"reasoning\":\"think\",\"tool_calls\":[]}}]}\n\ndata: [DONE]\n\n"}, {"audio/pcm", string([]byte{0, 255, 1, 0})}} {
		t.Run(tc.kind, func(t *testing.T) {
			s, candidate, plan := chatAttempt(t, "https://openrouter.ai/api/v1")
			s.db = unreachablePostgres(t)
			s.cfg.CaptureBytes = 1 << 20
			response := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{tc.kind}, "X-Openrouter-Cache-Status": []string{"HIT"}}, Body: io.NopCloser(strings.NewReader(tc.body))}
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			outcome := s.finishOpenRouterAttempt(recorder, request, dispatchRequest{PublicMode: messageModeChat}, candidate, plan, response, nil, reservation{}, AttemptRecord{}, time.Now())
			if !outcome.Done || !outcome.ResponseComplete || outcome.ErrorCode != "" || recorder.Body.String() != tc.body {
				t.Fatalf("response changed %+v", outcome)
			}
			if recorder.Header().Get("X-OpenRouter-Cache-Status") != "HIT" {
				t.Fatal("cache header lost")
			}
		})
	}
}

func TestOpenRouterBatchAliasesAndEndpointPaths(t *testing.T) {
	p := map[string]any{"model": "alias", "requests": []any{map[string]any{"body": map[string]any{"model": "alias", "messages": []any{map[string]any{"role": "user", "content": "alias"}}}}}}
	if err := prepareOpenRouterBatch(p, "alias", "vendor/m"); err != nil {
		t.Fatal(err)
	}
	body := p["requests"].([]any)[0].(map[string]any)["body"].(map[string]any)
	if body["model"] != "vendor/m" || body["messages"].([]any)[0].(map[string]any)["content"] != "alias" {
		t.Fatal("bad batch rewrite")
	}
	if actual := openRouterURL(Provider{BaseURL: "https://openrouter.ai/api/v1"}, "/alpha/decisions"); actual != "https://openrouter.ai/api/alpha/decisions" {
		t.Fatal(actual)
	}
	_ = json.Valid(mustJSON(p))
}

func TestIntegrationOpenRouterLedgerSurvivesCleanupAndSettlesOnce(t *testing.T) {
	s, providerID, credentialID, _ := queueFixture(t, 2, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{}`) })
	ctx := context.Background()
	_, err := s.db.Exec(ctx, `UPDATE providers SET base_url='https://openrouter.ai/api/v1' WHERE id=$1`, providerID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec(ctx, `UPDATE credentials SET balance_usd=10 WHERE id=$1`, credentialID)
	if err != nil {
		t.Fatal(err)
	}
	route, err := s.loadRoute(ctx, providerID+"m")
	if err != nil {
		t.Fatal(err)
	}
	candidate := routeCandidate{Route: route, Credential: credentialRuntime{CredentialView: CredentialView{ID: credentialID}}}
	o := newOpenRouterObserver(false, 1024)
	_, _ = o.Write([]byte(`{"id":"gen-ledger","usage":{"prompt_tokens":100,"completion_tokens":0,"cost":0.125,"prompt_tokens_details":{"cached_tokens":80}}}`))
	o.finish()
	req := dispatchRequest{RequestID: "req-ledger", Alias: route.Model.PublicAlias, Endpoint: "chat", Started: time.Now()}
	s.saveOpenRouterUsage(ctx, req, candidate, o, http.Header{}, true)
	s.saveOpenRouterUsage(ctx, req, candidate, o, http.Header{}, true)
	_, _ = s.db.Exec(ctx, `DELETE FROM request_logs`)
	usage, ok := s.openRouterPublicUsage(ctx, req.RequestID)
	if !ok || usage["cost_usd"] == nil {
		t.Fatal("ledger lost after cleanup")
	}
	var spend float64
	if err = s.db.QueryRow(ctx, `SELECT balance_spent_usd FROM credentials WHERE id=$1`, credentialID).Scan(&spend); err != nil || spend != 0.125 {
		t.Fatalf("double charged: %v %v", spend, err)
	}
	s.saveOpenRouterResource(ctx, dispatchRequest{Endpoint: "responses", Alias: req.Alias}, candidate, o)
	forced, routes, err := s.openRouterAffinity(ctx, map[string]any{"previous_response_id": "gen-ledger"}, []routeRuntime{route})
	if err != nil || forced != credentialID || len(routes) != 1 {
		t.Fatalf("affinity failed %s %v", forced, err)
	}
}
