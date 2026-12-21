package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// responsesAnswer is a minimal successful reply from the Responses endpoint. Its
// only job is to be translatable, so an attempt can be driven all the way to the
// success path.
const responsesAnswer = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-5.6-sol","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":5,"output_tokens":2}}`

// unreachablePostgres does for credential state what unreachableRedis does for
// the limiter: the pool is real and every query fails to dial. The success path
// writes a row to credentials, and a test that has Redis but no database still
// needs to reach the code just past that write.
func unreachablePostgres(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), "postgres://rotakey:rotakey@127.0.0.1:1/rotakey")
	if err != nil {
		t.Fatalf("build an unreachable pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// upstreamAnswering answers every request with 200 and one body.
func upstreamAnswering(t *testing.T, body string) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)
	return upstream
}

// azureResponsesDemand is the rejection Azure Foundry sends when a request
// carries function tools that its Chat Completions route will not accept. It
// names the endpoint that would work, which is the whole signal.
const azureResponsesDemand = `{"error":{"message":"Function tools with reasoning_effort are not supported for gpt-5.6-sol in /v1/chat/completions. To use function tools, use /v1/responses or set reasoning_effort to 'none'.","type":"invalid_request_error","param":null,"code":null}}`

// upstreamRejecting answers every request with one status and body, standing in
// for a provider that refuses the request's shape.
func upstreamRejecting(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)
	return upstream
}

// chatAttempt assembles the pieces runAttempt needs for a Chat Completions call
// against a test upstream. The route claims only Chat, which is the shape the
// provider is about to contradict.
func chatAttempt(t *testing.T, upstreamURL string) (*Server, routeCandidate, upstreamPlan) {
	t.Helper()
	server := &Server{
		cfg:     Config{MaxResponseBytes: 16 << 20},
		redis:   unreachableRedis(),
		limiter: newLimiter(unreachableRedis()),
		logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	t.Cleanup(func() {
		_ = server.redis.Close()
		_ = server.limiter.redis.Close()
	})
	candidate := routeCandidate{
		Route: routeRuntime{
			Provider: Provider{ID: "prv_1", Name: "Foundry", BaseURL: upstreamURL, APIFormat: "openai", TimeoutSeconds: 30},
			Model:    ModelRoute{ID: "mdl_1", PublicAlias: "azure/gpt-5.6-sol", UpstreamModel: "gpt-5.6-sol", SupportsChat: true},
		},
		Credential: credentialRuntime{
			CredentialView: CredentialView{ID: "cre_1", Label: "primary"},
			Secret:         []byte("sk-test"),
		},
	}
	plan := upstreamPlan{
		Payload: map[string]any{"model": "gpt-5.6-sol", "reasoning_effort": "medium"},
		Encoded: []byte(`{"model":"gpt-5.6-sol","reasoning_effort":"medium"}`),
		Path:    "/chat/completions",
		Format:  "openai",
	}
	return server, candidate, plan
}

// TestRunAttemptSwitchesToResponsesOnUpstreamDemand is the fix for the failure
// the operator hit: a Foundry model that only accepts function tools at
// /responses used to end the request with a verbatim 400. The attempt must now
// report the switch and write nothing, so the pool can retry the same candidate
// at the endpoint the provider named.
func TestRunAttemptSwitchesToResponsesOnUpstreamDemand(t *testing.T) {
	upstream := upstreamRejecting(t, http.StatusBadRequest, azureResponsesDemand)
	server, candidate, plan := chatAttempt(t, upstream.URL)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req := dispatchRequest{RequestID: "req_1", PublicMode: messageModeChat, Alias: "azure/gpt-5.6-sol", Endpoint: "/v1/chat/completions"}
	outcome := server.runAttempt(recorder, request, req, candidate, plan,
		upstream.Client(), context.Background(), reservation{}, true)

	if !outcome.NativeResponsesPreferred {
		t.Fatalf("the provider's instruction to use /responses was not learned: %#v", outcome.Record)
	}
	if outcome.Done {
		t.Fatal("the attempt finished the request instead of leaving it open for a retry")
	}
	if !outcome.Compatibility || !outcome.ResetSkips {
		t.Fatalf("the retry was not accounted for as a compatibility repair: %#v", outcome)
	}
	if outcome.Record.SwitchedEndpoint != "responses" || !outcome.Record.Retryable {
		t.Fatalf("attempt record = %#v", outcome.Record)
	}
	if outcome.Record.Error != "responses_endpoint_preferred" {
		t.Fatalf("attempt error = %q", outcome.Record.Error)
	}
	// Nothing may reach the client while a retry is still possible.
	if recorder.Body.Len() != 0 || recorder.Flushed {
		t.Fatalf("the rejection was written to the caller: %q", recorder.Body.String())
	}

	// A plan that already knows /responses is absent must not read the same
	// rejection as an invitation to go back there.
	plan.ResponsesUnavailable = true
	settled := server.runAttempt(httptest.NewRecorder(), request, req, candidate, plan,
		upstream.Client(), context.Background(), reservation{}, true)
	if settled.NativeResponsesPreferred {
		t.Fatal("a provider with no Responses endpoint was sent back to it")
	}
}

func TestRunAttemptPreservesProviderHTTP200ErrorEnvelope(t *testing.T) {
	body := `{"error":{"message":"messages[65].content did not match any supported type","type":"invalid_request_error"}}`
	upstream := upstreamAnswering(t, body)
	server, candidate, plan := chatAttempt(t, upstream.URL)
	server.db = unreachablePostgres(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("{}"))
	req := dispatchRequest{RequestID: "req_hidden_error", PublicMode: messageModeAnthropic, Alias: "claude-opus-5-5", Endpoint: "/v1/messages"}

	outcome := server.runAttempt(recorder, request, req, candidate, plan,
		upstream.Client(), context.Background(), reservation{}, true)

	if !outcome.Done || outcome.Record.Retryable || outcome.Compatibility || outcome.ResetSkips {
		t.Fatalf("provider HTTP 200 was retried or rejected: %#v", outcome)
	}
	if outcome.Status != http.StatusOK || outcome.Record.StatusCode != http.StatusOK {
		t.Fatalf("gateway/upstream statuses = %d/%d", outcome.Status, outcome.Record.StatusCode)
	}
	if recorder.Body.String() != body {
		t.Fatalf("provider body was changed: %q", recorder.Body.String())
	}
}

func TestRunAttemptForwardsRealOutputEvenWithZeroUsage(t *testing.T) {
	upstream := upstreamAnswering(t, `{"id":"chat_1","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"real answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":0,"completion_tokens":0}}`)
	server, candidate, plan := chatAttempt(t, upstream.URL)
	server.db = unreachablePostgres(t)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader("{}"))
	req := dispatchRequest{RequestID: "req_zero_usage", PublicMode: messageModeAnthropic, Alias: "claude-opus-5-5", Endpoint: "/v1/messages"}

	outcome := server.runAttempt(recorder, request, req, candidate, plan,
		upstream.Client(), context.Background(), reservation{}, true)

	if !outcome.Done || outcome.Status != http.StatusOK || outcome.OutputTokens != 0 {
		t.Fatalf("valid zero-usage reply was not delivered: %#v", outcome)
	}
	if !strings.Contains(recorder.Body.String(), "real answer") {
		t.Fatalf("provider output was not forwarded: %q", recorder.Body.String())
	}
}

// A spent compatibility budget still records the upstream rejection for the
// operator and returns the gateway's public error to the caller.
func TestRunAttemptDeliversARepairableRejectionOnceTheBudgetIsSpent(t *testing.T) {
	upstream := upstreamRejecting(t, http.StatusBadRequest, azureResponsesDemand)
	server, candidate, plan := chatAttempt(t, upstream.URL)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req := dispatchRequest{RequestID: "req_2", PublicMode: messageModeChat, Alias: "azure/gpt-5.6-sol", Endpoint: "/v1/chat/completions"}
	outcome := server.runAttempt(recorder, request, req, candidate, plan,
		upstream.Client(), context.Background(), reservation{}, false)

	if !outcome.Done || outcome.NativeResponsesPreferred {
		t.Fatalf("a spent budget still tried to repair the request: %#v", outcome)
	}
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "upstream_invalid_request") ||
		strings.Contains(recorder.Body.String(), "use /v1/responses") ||
		!strings.Contains(outcome.Record.ErrorMessage, "use /v1/responses") {
		t.Fatalf("public error and attempt details differ from the contract: %q, %#v", recorder.Body.String(), outcome.Record)
	}
	// The endpoint was not switched, so the record must not claim it was.
	if outcome.Record.SwitchedEndpoint != "" {
		t.Fatalf("attempt record claimed a switch that never happened: %#v", outcome.Record)
	}
}

// TestRunAttemptSparesACredentialFromARequestShapeRejection is the guard for the
// second half of the bug: a 400 the gateway can explain is the request's fault,
// so the key that carried it must not collect a failure strike. Without this a
// caller repeating one unsupported parameter could put every healthy key in the
// pool into cooldown.
func TestRunAttemptSparesACredentialFromARequestShapeRejection(t *testing.T) {
	client := integrationRedis(t)
	upstream := upstreamRejecting(t, http.StatusBadRequest, azureResponsesDemand)
	server, candidate, plan := chatAttempt(t, upstream.URL)
	server.redis = client
	candidate.Credential.CredentialView.ID = fmt.Sprintf("cre_shape_%d", time.Now().UnixNano())
	failures := "failures:" + candidate.Credential.ID
	t.Cleanup(func() { _ = client.Del(context.Background(), failures).Err() })

	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req := dispatchRequest{RequestID: "req_3", PublicMode: messageModeChat, Alias: "azure/gpt-5.6-sol", Endpoint: "/v1/chat/completions"}
	// The budget is spent, so this rejection is delivered rather than repaired —
	// and that is exactly the path that used to strike the credential.
	server.runAttempt(httptest.NewRecorder(), request, req, candidate, plan,
		upstream.Client(), context.Background(), reservation{}, false)
	if count, err := client.Exists(context.Background(), failures).Result(); err != nil || count != 0 {
		t.Fatalf("a recognised request-shape 400 struck the credential (exists=%d, err=%v)", count, err)
	}

	// A 400 the gateway cannot explain is still charged to the key, because it may
	// genuinely be the key that the provider is objecting to.
	opaque := upstreamRejecting(t, http.StatusBadRequest, `{"error":{"message":"something went wrong"}}`)
	candidate.Route.Provider.BaseURL = opaque.URL
	server.runAttempt(httptest.NewRecorder(), request, req, candidate, plan,
		opaque.Client(), context.Background(), reservation{}, false)
	if count, err := client.Exists(context.Background(), failures).Result(); err != nil || count != 1 {
		t.Fatalf("an unexplained 400 was not charged to the credential (exists=%d, err=%v)", count, err)
	}
}

// switchedPlan is the plan the gateway builds for the retry after a provider has
// named /responses: the same request, at the other endpoint, flagged so the rest
// of the attempt knows the gateway chose this endpoint rather than the operator.
func switchedPlan() upstreamPlan {
	return upstreamPlan{
		Payload:             map[string]any{"model": "gpt-5.6-sol", "input": "Hello"},
		Encoded:             []byte(`{"model":"gpt-5.6-sol","input":"Hello"}`),
		Path:                "/responses",
		Format:              "openai",
		Translated:          true,
		SwitchedToResponses: true,
	}
}

// TestResponsesPreferenceIsRememberedOnlyOnceItWorks is the durability half of
// the 3.0.1 fix. The preference used to be written to Redis the moment a
// provider's error text named /responses — before anything had been sent there.
// When the request the gateway then built was itself invalid, every request for
// the next 24 hours started at /responses, failed on its first attempt, and left
// no switch in the log to explain why the endpoint had changed.
//
// A provider naming /responses proves only that Chat was refused. What has to be
// proved before it is written down is that the gateway can build a request for
// /responses that this provider accepts — which is what a 2xx there says and
// nothing earlier does.
func TestResponsesPreferenceIsRememberedOnlyOnceItWorks(t *testing.T) {
	client := integrationRedis(t)
	ctx := context.Background()
	modelID := fmt.Sprintf("mdl_switch_%d", time.Now().UnixNano())
	t.Cleanup(func() { _ = client.Del(ctx, responsesPreferredKey(modelID)).Err() })

	remembered := func(t *testing.T) bool {
		t.Helper()
		count, err := client.Exists(ctx, responsesPreferredKey(modelID)).Result()
		if err != nil {
			t.Fatalf("read the preference: %v", err)
		}
		return count == 1
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req := dispatchRequest{RequestID: "req_switch", PublicMode: messageModeChat, Alias: "azure/gpt-5.6-sol", Endpoint: "/v1/chat/completions"}

	// The rejection that names the endpoint. Believed for this request, and only
	// for this request.
	demand := upstreamRejecting(t, http.StatusBadRequest, azureResponsesDemand)
	server, candidate, plan := chatAttempt(t, demand.URL)
	server.redis, server.db = client, unreachablePostgres(t)
	candidate.Route.Model.ID = modelID
	outcome := server.runAttempt(httptest.NewRecorder(), request, req, candidate, plan,
		demand.Client(), ctx, reservation{}, true)
	if !outcome.NativeResponsesPreferred {
		t.Fatal("the provider's instruction to use /responses was not reported to the pool")
	}
	if remembered(t) {
		t.Fatal("the preference was written before a single request had reached /responses")
	}

	// The retry goes to /responses and is rejected there too — which is exactly
	// what happened in production, and exactly the case that must teach nothing.
	rejected := upstreamRejecting(t, http.StatusBadRequest,
		`{"error":{"message":"Unknown parameter: 'max_tokens'.","type":"invalid_request_error","param":"max_tokens","code":"unknown_parameter"}}`)
	candidate.Route.Provider.BaseURL = rejected.URL
	server.runAttempt(httptest.NewRecorder(), request, req, candidate, switchedPlan(),
		rejected.Client(), ctx, reservation{}, false)
	if remembered(t) {
		t.Fatal("a switch that failed at /responses was still remembered for the next 24 hours")
	}

	// The switch works. Now it is worth keeping, and the next request may start
	// at /responses instead of paying the rejection again.
	answering := upstreamAnswering(t, responsesAnswer)
	candidate.Route.Provider.BaseURL = answering.URL
	success := server.runAttempt(httptest.NewRecorder(), request, req, candidate, switchedPlan(),
		answering.Client(), ctx, reservation{}, false)
	if !success.Done || success.Status != http.StatusOK {
		t.Fatalf("the switched attempt did not succeed: %#v", success.Record)
	}
	if !remembered(t) {
		t.Fatal("a switch that worked was not remembered, so every later request pays the rejection again")
	}
}

// TestSwitchedEndpointRejectionSparesTheCredential covers the other cost of the
// same bug. A 400 at an endpoint the gateway picked for itself says nothing about
// the key that carried it — every key in the pool would have been rejected
// identically — but each one used to count as a strike, and three in five minutes
// put a healthy key into cooldown over the gateway's own request body.
func TestSwitchedEndpointRejectionSparesTheCredential(t *testing.T) {
	client := integrationRedis(t)
	ctx := context.Background()
	rejected := upstreamRejecting(t, http.StatusBadRequest,
		`{"error":{"message":"Unknown parameter: 'max_tokens'.","type":"invalid_request_error","param":"max_tokens","code":"unknown_parameter"}}`)
	server, candidate, _ := chatAttempt(t, rejected.URL)
	server.redis, server.db = client, unreachablePostgres(t)
	candidate.Credential.CredentialView.ID = fmt.Sprintf("cre_switch_%d", time.Now().UnixNano())
	failures := "failures:" + candidate.Credential.ID
	t.Cleanup(func() { _ = client.Del(ctx, failures).Err() })

	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("{}"))
	req := dispatchRequest{RequestID: "req_switch_strike", PublicMode: messageModeChat, Alias: "azure/gpt-5.6-sol", Endpoint: "/v1/chat/completions"}
	// The budget is spent, so the rejection is delivered rather than repaired.
	// There is no repair for this one in any case: the gateway cannot strip an
	// output cap, so this is the path the request actually took.
	server.runAttempt(httptest.NewRecorder(), request, req, candidate, switchedPlan(),
		rejected.Client(), ctx, reservation{}, false)
	if count, err := client.Exists(ctx, failures).Result(); err != nil || count != 0 {
		t.Fatalf("a key was struck for an endpoint the gateway chose (exists=%d, err=%v)", count, err)
	}

	// The same rejection on a plan the operator configured is real evidence: the
	// route claims /responses itself, so nothing but the key or the model is left
	// to blame, and the strike must still land.
	configured := switchedPlan()
	configured.SwitchedToResponses = false
	server.runAttempt(httptest.NewRecorder(), request, req, candidate, configured,
		rejected.Client(), ctx, reservation{}, false)
	if count, err := client.Exists(ctx, failures).Result(); err != nil || count != 1 {
		t.Fatalf("a 400 on the route's own endpoint was not charged to the key (exists=%d, err=%v)", count, err)
	}
}

// TestResponsesEndpointPreferredSurvivesARestart pins the learned preference to
// Redis: the point of remembering it is that the next request, in another
// process, starts at the right endpoint instead of paying the same 400 again.
func TestResponsesEndpointPreferredSurvivesARestart(t *testing.T) {
	client := integrationRedis(t)
	server := &Server{redis: client, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	modelID := fmt.Sprintf("mdl_prefer_%d", time.Now().UnixNano())
	ctx := context.Background()
	t.Cleanup(func() { _ = client.Del(ctx, responsesPreferredKey(modelID)).Err() })

	if server.responsesEndpointPreferred(ctx, []string{modelID})[modelID] {
		t.Fatal("an unseen route already preferred the Responses endpoint")
	}
	server.rememberResponsesEndpointPreferred(ctx, modelID)
	if !server.responsesEndpointPreferred(ctx, []string{modelID})[modelID] {
		t.Fatal("the learned preference was not reported back")
	}
	ttl, err := client.TTL(ctx, responsesPreferredKey(modelID)).Result()
	if err != nil || ttl <= 0 || ttl > adaptiveCompatibilityTTL {
		t.Fatalf("preference TTL = %v, %v", ttl, err)
	}
	// Editing or re-probing the route must clear it, so a corrected configuration
	// is not overruled by yesterday's error message.
	server.forgetResponsesEndpointPreferred(ctx, modelID)
	if server.responsesEndpointPreferred(ctx, []string{modelID})[modelID] {
		t.Fatal("the preference outlived the route edit that should have cleared it")
	}
}

func TestNVIDIADeploymentFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		status  int
		message string
		want    string
	}{
		{400, "Function id 'test': DEGRADED function cannot be invoked", "upstream_deployment_degraded"},
		{410, "The model 'test' has reached its end of life on 2026-12-15 and is no longer available.", "upstream_deployment_retired"},
		{400, "Invalid user message", ""},
		{410, "The resource is no longer available", ""},
	} {
		got, hold := nvidiaDeploymentFailure(tc.status, tc.message)
		if got != tc.want || (hold > 0) != (tc.want != "") {
			t.Fatalf("%s: got %q hold %v", tc.message, got, hold)
		}
	}
}
