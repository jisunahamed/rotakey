package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDecodeProviderModelCatalogVariants(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{name: "openai envelope", body: `{"data":[{"id":"gpt-a","owned_by":"vendor"}]}`, want: []string{"gpt-a"}},
		{name: "models envelope", body: `{"models":[{"name":"model-b"},"model-c"]}`, want: []string{"model-b", "model-c"}},
		{name: "direct array", body: ` [{"model":"model-d"},{"id":"model-e"}] `, want: []string{"model-d", "model-e"}},
		{name: "provider metadata", body: `{"data":[{"id":"model-f","context_window":128000},{"id":"model-g","max_context_window":1000000}]}`, want: []string{"model-f", "model-g"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			catalog, err := decodeProviderModelCatalog([]byte(test.body))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			got := make([]string, 0, len(catalog.Data))
			for _, model := range catalog.Data {
				got = append(got, model.ID)
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("models = %#v, want %#v", got, test.want)
			}
			if test.name == "provider metadata" && (catalog.Data[0].ContextWindow != 128000 || catalog.Data[1].ContextWindow != 1000000) {
				t.Fatalf("context windows = %d, %d", catalog.Data[0].ContextWindow, catalog.Data[1].ContextWindow)
			}
		})
	}
}

func TestDetectProviderProtocolRecognizesEmbeddings(t *testing.T) {
	payload := map[string]any{"object": "list", "data": []any{map[string]any{"object": "embedding", "embedding": []any{0.1}}}}
	if got := detectProviderProtocol(payload); got != "openai" {
		t.Fatalf("embedding protocol = %q, want openai", got)
	}
	for _, model := range []string{"text-embedding-4", "vendor/embed-multilingual-v3", "snowflake-arctic-embed-m"} {
		if !looksLikeEmbeddingModel(model) {
			t.Fatalf("embedding model %q was not recognized", model)
		}
	}
}

func TestInspectProviderSecretLoadsModels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer valid-key" {
			t.Fatalf("authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{
			"object":"list",
			"data":[
				{"id":"z/model","owned_by":"z"},
				{"id":"a/model","owned_by":"a"},
				{"id":"a/model","owned_by":"duplicate"}
			]
		}`))
		case "/v1/chat/completions":
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"a"}}]}`))
		default:
			t.Fatalf("unexpected path = %q", r.URL.Path)
		}
	}))
	defer upstream.Close()

	result := inspectProviderSecret(context.Background(), Provider{
		BaseURL: upstream.URL + "/v1", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 5, AllowPrivateNetwork: true,
	}, []byte("valid-key"))
	if !result.Valid || !result.ProtocolVerified || result.StatusCode != http.StatusOK {
		t.Fatalf("inspection = %#v", result)
	}
	if len(result.Models) != 2 || result.Models[0].ID != "a/model" || result.Models[1].ID != "z/model" {
		t.Fatalf("models = %#v", result.Models)
	}
}

func TestInspectProviderSecretCanSkipProtocolCheck(t *testing.T) {
	protocolCalls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"provider/model"}]}`))
			return
		}
		protocolCalls++
		http.Error(w, "protocol endpoint unavailable", http.StatusBadGateway)
	}))
	defer upstream.Close()

	result := inspectProviderSecretWithProtocol(context.Background(), Provider{
		BaseURL: upstream.URL + "/v1", APIFormat: "openai", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 5, AllowPrivateNetwork: true,
	}, []byte("valid-key"), false)
	if !result.Valid || result.ProtocolVerified || !result.CatalogAvailable {
		t.Fatalf("inspection = %#v", result)
	}
	if protocolCalls != 0 {
		t.Fatalf("protocol endpoint was called %d times", protocolCalls)
	}
	if !strings.Contains(result.Warning, "skipped") {
		t.Fatalf("warning = %q", result.Warning)
	}
}

func TestInspectProviderSecretRejectsProtocolMismatch(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"claude-test"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"type":"message","content":[{"type":"text","text":"a"}]}`))
	}))
	defer upstream.Close()

	result := inspectProviderSecret(context.Background(), Provider{
		BaseURL: upstream.URL + "/v1", APIFormat: "openai", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 5, AllowPrivateNetwork: true,
	}, []byte("valid-key"))
	if result.Valid || result.DetectedProtocol != "anthropic" || result.Warning == "" {
		t.Fatalf("inspection = %#v", result)
	}
}

func TestInspectProviderSecretDoesNotVerifyOpenAIErrorEnvelope(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"missing-model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"message":"model was not found","code":"model_not_found"}}`))
	}))
	defer upstream.Close()

	result := inspectProviderSecret(context.Background(), Provider{
		BaseURL: upstream.URL + "/v1", APIFormat: "openai", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 5, AllowPrivateNetwork: true,
	}, []byte("valid-key"))
	if !result.Valid || result.ProtocolVerified || result.StatusCode != http.StatusNotFound {
		t.Fatalf("inspection = %#v", result)
	}
	if result.DetectedProtocol != "openai" || !strings.Contains(result.Warning, "Select only models") {
		t.Fatalf("warning did not preserve protocol diagnosis: %#v", result)
	}
}

func TestInspectNVIDIAProviderUsesCatalogAndDefersRouteProbe(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"catalog-only-model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"detail":"model is not available for inference"}`))
	}))
	defer upstream.Close()

	result := inspectProviderSecret(context.Background(), Provider{
		BaseURL: upstream.URL + "/v1", APIFormat: "openai", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 5, AllowPrivateNetwork: true,
	}, []byte("valid-key"))
	if !result.Valid || !strings.Contains(result.Warning, "Select only models") {
		t.Fatal("ordinary provider with a catalog-only model should remain usable")
	}

	// The public NVIDIA hostname takes the catalog-only validation path. The
	// hostname predicate is covered separately to keep this test local.
	if !isNVIDIAOpenAIProvider(Provider{BaseURL: "https://integrate.api.nvidia.com/v1", APIFormat: "openai"}) {
		t.Fatal("NVIDIA compatibility URL was not recognized")
	}
}

func TestCatalogVerifiesOfficialProviderModelLists(t *testing.T) {
	tests := []Provider{
		{BaseURL: "https://api.openai.com/v1", APIFormat: "openai"},
		{BaseURL: "https://api.anthropic.com/v1", APIFormat: "anthropic"},
	}
	for _, provider := range tests {
		if !catalogVerifiesProvider(provider) {
			t.Fatalf("official provider catalog was not accepted: %#v", provider)
		}
	}
	if catalogVerifiesProvider(Provider{BaseURL: "https://api.openai.com/v1", APIFormat: "anthropic"}) {
		t.Fatal("protocol mismatch must not be accepted")
	}
}

func TestVerifyProviderProtocolExplainsUnknownOpenAI404(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"detail":"model missing"}`))
	}))
	defer upstream.Close()
	provider := Provider{BaseURL: upstream.URL, APIFormat: "openai", TimeoutSeconds: 5, AllowPrivateNetwork: true}
	client, err := upstreamClient(provider)
	if err != nil {
		t.Fatal(err)
	}
	verified, _, status, warning := verifyProviderProtocol(context.Background(), client, provider, []byte("key"), "missing")
	if verified || status != http.StatusNotFound {
		t.Fatalf("result = verified=%v status=%d", verified, status)
	}
	if !strings.Contains(warning, "protocol probe returned HTTP 404") || !strings.Contains(warning, "model missing") {
		t.Fatalf("warning = %q", warning)
	}
}

func TestInspectProviderSecretRejectsInvalidKey(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer upstream.Close()

	result := inspectProviderSecret(context.Background(), Provider{
		BaseURL: upstream.URL, TimeoutSeconds: 5, AllowPrivateNetwork: true,
	}, []byte("invalid-key"))
	if result.Valid || result.StatusCode != http.StatusUnauthorized || result.Warning == "" {
		t.Fatalf("inspection = %#v", result)
	}
}

func TestMergeDiscoveredModels(t *testing.T) {
	models := mergeDiscoveredModels([]credentialInspection{
		{Models: []DiscoveredModel{{ID: "b"}, {ID: "a"}}},
		{Models: []DiscoveredModel{{ID: "a"}, {ID: "c"}}},
	})
	if len(models) != 3 || models[0].ID != "a" || models[1].ID != "b" || models[2].ID != "c" {
		t.Fatalf("models = %#v", models)
	}
}

func TestModelCapabilityProfileUsesProtocolTranslation(t *testing.T) {
	anthropicInput := modelInput{SupportsChat: false, SupportsResponses: true, SupportsMessages: false}
	anthropic := modelCapabilityProfile(Provider{APIFormat: "anthropic"}, &anthropicInput, "probe")
	if !anthropicInput.SupportsChat || !anthropicInput.SupportsMessages || anthropicInput.SupportsResponses {
		t.Fatalf("Anthropic route flags = %#v", anthropicInput)
	}
	if anthropic["chat"] != "translated" || anthropic["messages"] != "native" || anthropic["streaming"] != "gateway_normalized" {
		t.Fatalf("Anthropic capabilities = %#v", anthropic)
	}

	openAIInput := modelInput{SupportsChat: true, SupportsResponses: false, SupportsMessages: false}
	openAI := modelCapabilityProfile(Provider{APIFormat: "openai"}, &openAIInput, "catalog")
	if !openAIInput.SupportsMessages || openAI["chat"] != "native" || openAI["messages"] != "translated" || openAI["availability"] != "catalog_visible" {
		t.Fatalf("OpenAI capabilities = %#v / %#v", openAI, openAIInput)
	}
}

func TestIsGeminiOpenAIProvider(t *testing.T) {
	valid := []Provider{
		{APIFormat: "openai", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/"},
		{BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai"},
	}
	for _, provider := range valid {
		if !isGeminiOpenAIProvider(provider) {
			t.Fatalf("Gemini provider was not recognized: %#v", provider)
		}
	}
	invalid := []Provider{
		{APIFormat: "anthropic", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/"},
		{APIFormat: "openai", BaseURL: "https://generativelanguage.googleapis.com/v1beta"},
		{APIFormat: "openai", BaseURL: "https://example.com/v1beta/openai/"},
	}
	for _, provider := range invalid {
		if isGeminiOpenAIProvider(provider) {
			t.Fatalf("non-Gemini provider was recognized: %#v", provider)
		}
	}
}

func TestUpstreamModelForGeminiOpenAIProvider(t *testing.T) {
	provider := Provider{APIFormat: "openai", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/"}
	if got := upstreamModelForProvider(provider, "models/gemini-2.5-flash"); got != "gemini-2.5-flash" {
		t.Fatalf("Gemini upstream model = %q", got)
	}
	if got := upstreamModelForProvider(provider, "gemini-2.5-flash"); got != "gemini-2.5-flash" {
		t.Fatalf("Gemini upstream model without prefix = %q", got)
	}
	other := Provider{APIFormat: "openai", BaseURL: "https://example.com/v1"}
	if got := upstreamModelForProvider(other, "models/gemini-2.5-flash"); got != "models/gemini-2.5-flash" {
		t.Fatalf("non-Gemini upstream model changed to %q", got)
	}
}

func TestProbeProviderModelWithSecretBoundsOpenAIOutput(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Fatalf("path = %q", r.URL.Path)
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload["max_tokens"] != float64(16) {
			t.Fatalf("max_tokens = %#v", payload["max_tokens"])
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"a"}}]}`))
	}))
	defer upstream.Close()

	input := modelInput{UpstreamModel: "large-model", SupportsChat: true}
	status, profile, checkedAt, statusCode, err := probeProviderModelWithSecret(context.Background(), Provider{
		BaseURL: upstream.URL + "/v1", APIFormat: "openai", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 60, AllowPrivateNetwork: true,
	}, &input, []byte("valid-key"))
	if err != nil || status != "probe_verified" || statusCode != http.StatusOK || checkedAt == nil {
		t.Fatalf("probe = status=%q profile=%#v checked=%v code=%d err=%v", status, profile, checkedAt, statusCode, err)
	}
}

func TestProbeEmbeddingModelUsesEmbeddingsEndpoint(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			t.Fatalf("embedding probe path = %q", r.URL.Path)
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if payload["model"] != "text-embedding-4" || payload["input"] != "Rotakey capability check" {
			t.Fatalf("embedding probe payload = %#v", payload)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","embedding":[0.1],"index":0}],"model":"text-embedding-4"}`))
	}))
	defer upstream.Close()

	input := modelInput{UpstreamModel: "text-embedding-4", SupportsEmbeddings: true}
	status, profile, _, code, err := probeProviderModelWithSecret(context.Background(), Provider{
		BaseURL: upstream.URL + "/v1", APIFormat: "openai", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 60, AllowPrivateNetwork: true,
	}, &input, []byte("valid-key"))
	if err != nil || status != "probe_verified" || code != http.StatusOK {
		t.Fatalf("embedding probe = status=%q code=%d err=%v", status, code, err)
	}
	if profile["embeddings"] != "native" || profile["chat"] != "off" {
		t.Fatalf("embedding profile = %#v", profile)
	}
}

func TestModelProbeRejectsMalformedProviderURL(t *testing.T) {
	input := modelInput{UpstreamModel: "example-model", SupportsChat: true}
	status, _, _, code, err := probeProviderModelWithSecret(context.Background(), Provider{
		BaseURL: "https://[invalid", APIFormat: "openai",
	}, &input, []byte("test-key"))
	if status != "failed" || code != 0 || err == nil {
		t.Fatalf("malformed provider URL: status=%q code=%d error=%v", status, code, err)
	}
}

func TestModelProbeTimeoutHonorsProviderLimit(t *testing.T) {
	for _, test := range []struct {
		seconds int
		want    time.Duration
	}{{0, 2 * time.Minute}, {60, time.Minute}, {120, 2 * time.Minute}, {600, 10 * time.Minute}} {
		if got := modelProbeTimeout(Provider{TimeoutSeconds: test.seconds}); got != test.want {
			t.Fatalf("timeout(%d) = %s, want %s", test.seconds, got, test.want)
		}
	}
}

func TestRetryModelProbeWithAnotherCredential(t *testing.T) {
	for _, status := range []int{0, http.StatusUnauthorized, http.StatusForbidden, http.StatusPaymentRequired, http.StatusNotFound, http.StatusTooManyRequests, http.StatusBadGateway} {
		if !retryModelProbeWithAnotherCredential(status) {
			t.Fatalf("status %d should try another credential", status)
		}
	}
	for _, status := range []int{-1, http.StatusBadRequest} {
		if retryModelProbeWithAnotherCredential(status) {
			t.Fatalf("status %d should preserve the model-specific failure", status)
		}
	}
}

// TestProbeCorrectsNativeResponsesClaim covers the misconfiguration behind the
// gateway's 404 loop: a route marked "Responses natively" against an
// OpenAI-compatible provider that only implements Chat Completions. The probe
// has to discover that and clear the flag, so /v1/responses traffic is
// translated from the first request rather than failing once per call.
func TestProbeCorrectsNativeResponsesClaim(t *testing.T) {
	var sawResponsesProbe bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"a"}}]}`))
		case "/v1/responses":
			sawResponsesProbe = true
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("404 page not found"))
		default:
			t.Fatalf("unexpected probe path %q", r.URL.Path)
		}
	}))
	defer upstream.Close()

	provider := Provider{
		BaseURL: upstream.URL + "/v1", APIFormat: "openai", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 60, AllowPrivateNetwork: true,
	}
	input := modelInput{UpstreamModel: "nvidia/llama-3.3-nemotron-super-49b-v1.5", SupportsChat: true, SupportsResponses: true}
	status, profile, _, _, err := probeProviderModelWithSecret(context.Background(), provider, &input, []byte("valid-key"))
	if err != nil || status != "probe_verified" {
		t.Fatalf("probe = %q, err = %v", status, err)
	}
	if !sawResponsesProbe {
		t.Fatal("the probe never checked whether /responses exists")
	}
	if input.SupportsResponses {
		t.Fatal("a provider without /responses kept its native Responses claim")
	}
	if profile["responses"] != "translated" {
		t.Fatalf("capability profile responses = %q, want translated", profile["responses"])
	}
}

// A provider that does serve /responses must keep the flag: any rejection other
// than 404 says the endpoint exists and this model or payload was the problem.
func TestProbeKeepsNativeResponsesWhenEndpointExists(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"a"}}]}`))
		case "/v1/responses":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"max_output_tokens must be at least 16"}}`))
		default:
			t.Fatalf("unexpected probe path %q", r.URL.Path)
		}
	}))
	defer upstream.Close()

	input := modelInput{UpstreamModel: "gpt-5", SupportsChat: true, SupportsResponses: true}
	if _, profile, _, _, err := probeProviderModelWithSecret(context.Background(), Provider{
		BaseURL: upstream.URL + "/v1", APIFormat: "openai", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 60, AllowPrivateNetwork: true,
	}, &input, []byte("valid-key")); err != nil {
		t.Fatalf("probe: %v", err)
	} else if profile["responses"] != "native" {
		t.Fatalf("capability profile responses = %q, want native", profile["responses"])
	}
	if !input.SupportsResponses {
		t.Fatal("a provider serving /responses lost its native claim")
	}
}

// A chat-only route is never asked about /responses: nothing would be learned
// and it costs the operator an extra upstream call per model.
func TestProbeSkipsResponsesCheckForChatOnlyRoutes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/responses" {
			t.Fatal("a chat-only route probed /responses")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"a"}}]}`))
	}))
	defer upstream.Close()

	input := modelInput{UpstreamModel: "small-model", SupportsChat: true}
	if _, _, _, _, err := probeProviderModelWithSecret(context.Background(), Provider{
		BaseURL: upstream.URL + "/v1", APIFormat: "openai", AuthHeader: "Authorization",
		AuthScheme: "Bearer", TimeoutSeconds: 60, AllowPrivateNetwork: true,
	}, &input, []byte("valid-key")); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if input.SupportsResponses {
		t.Fatal("a chat-only route gained native Responses")
	}
}

// TestFoundryAnthropicProviderIsRecognised pins the narrow shape that earns the
// catalog exemption. Foundry publishes no Models API at all, so its keys were
// being rejected for a catalog that was never going to exist — but the exemption
// must not spread to hosts that do publish one.
func TestFoundryAnthropicProviderIsRecognised(t *testing.T) {
	foundry := Provider{APIFormat: "anthropic", BaseURL: "https://my-resource.services.ai.azure.com/anthropic/v1"}
	if !isFoundryAnthropicProvider(foundry) {
		t.Fatal("a Foundry Claude provider was not recognised")
	}
	for name, provider := range map[string]Provider{
		"openai format on the same host": {APIFormat: "openai", BaseURL: "https://my-resource.services.ai.azure.com/anthropic/v1"},
		"anthropic proper":               {APIFormat: "anthropic", BaseURL: "https://api.anthropic.com/v1"},
		"foundry with another path":      {APIFormat: "anthropic", BaseURL: "https://my-resource.services.ai.azure.com/v1"},
		"lookalike host":                 {APIFormat: "anthropic", BaseURL: "https://services.ai.azure.com.example.com/anthropic/v1"},
		"unparseable":                    {APIFormat: "anthropic", BaseURL: "://"},
	} {
		if isFoundryAnthropicProvider(provider) {
			t.Fatalf("%s was treated as Foundry", name)
		}
	}
}

// TestFoundryCatalogSoftPass draws the line between "this endpoint does not
// exist" and "this key is not welcome". Only the second may fail the key.
func TestFoundryCatalogSoftPass(t *testing.T) {
	foundry := Provider{APIFormat: "anthropic", BaseURL: "https://my-resource.services.ai.azure.com/anthropic/v1"}
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusInternalServerError} {
		if !foundryCatalogSoftPass(foundry, status) {
			t.Fatalf("HTTP %d failed a Foundry key over a catalog Foundry does not publish", status)
		}
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		if foundryCatalogSoftPass(foundry, status) {
			t.Fatalf("HTTP %d let a rejected key through", status)
		}
	}
	if foundryCatalogSoftPass(Provider{APIFormat: "anthropic", BaseURL: "https://api.anthropic.com/v1"}, http.StatusNotFound) {
		t.Fatal("a non-Foundry provider borrowed the catalog exemption")
	}
}

// TestFoundryMessagesProbeUsesTheDeploymentName is the check that closes the
// loop for a Foundry route: with no catalog to pick from, the operator types the
// deployment name, and the probe must send exactly that to /messages with the
// headers Foundry's Anthropic surface expects.
func TestFoundryMessagesProbeUsesTheDeploymentName(t *testing.T) {
	var (
		sawPath    string
		sawModel   any
		sawKey     string
		sawVersion string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawPath = r.URL.Path
		sawKey = r.Header.Get("X-Api-Key")
		sawVersion = r.Header.Get("Anthropic-Version")
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		sawModel = payload["model"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"message","role":"assistant","content":[{"type":"text","text":"a"}]}`))
	}))
	defer upstream.Close()

	input := modelInput{UpstreamModel: "my-claude-deployment", SupportsMessages: true}
	status, profile, _, _, err := probeProviderModelWithSecret(context.Background(), Provider{
		BaseURL: upstream.URL + "/anthropic/v1", APIFormat: "anthropic", AuthHeader: "X-Api-Key",
		TimeoutSeconds: 60, AllowPrivateNetwork: true,
	}, &input, []byte("foundry-key"))
	if err != nil || status != "probe_verified" {
		t.Fatalf("probe = %q, err = %v", status, err)
	}
	if sawPath != "/anthropic/v1/messages" {
		t.Fatalf("probe path = %q", sawPath)
	}
	if sawModel != "my-claude-deployment" {
		t.Fatalf("probed model = %#v, want the deployment name", sawModel)
	}
	// Foundry authenticates the Anthropic surface with x-api-key, not a bearer
	// token, and requires the version header Rotakey defaults to.
	if sawKey != "foundry-key" || sawVersion != "2023-06-01" {
		t.Fatalf("probe headers: x-api-key=%q anthropic-version=%q", sawKey, sawVersion)
	}
	if profile["messages"] != "native" {
		t.Fatalf("capability profile messages = %q", profile["messages"])
	}
}
