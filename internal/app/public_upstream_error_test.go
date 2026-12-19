package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestKimiStreamRetainsCallerCancellationWithoutExecutionDeadline(t *testing.T) {
	stream, cancel := inferenceAttemptContext(t.Context(), Provider{TimeoutSeconds: 1}, true, true)
	defer cancel()
	if _, ok := stream.Deadline(); ok {
		t.Fatal("Kimi stream should not have an execution deadline")
	}
	cancel()
	if stream.Err() == nil || upstreamQueueBudget != 30*time.Second {
		t.Fatal("Kimi stream must stay cancellable and have a separate 30-second upstream wait")
	}
}

func TestKimiRetriesOnlyBeforeStreaming(t *testing.T) {
	for _, status := range []int{401, 403, 429, 500, 503} {
		if !canRetryWithinQueueBudget(attemptOutcome{Status: status}) || canRetryWithinQueueBudget(attemptOutcome{Status: status, Done: true}) {
			t.Fatalf("unexpected retry behavior for %d", status)
		}
	}
	if canRetryWithinQueueBudget(attemptOutcome{Status: 400}) ||
		canRetryWithinQueueBudget(attemptOutcome{Status: 503, ErrorCode: "upstream_queue_timeout"}) {
		t.Fatal("request rejection and expired queue wait must not rotate keys")
	}
}

func TestUpstreamRejectionIsPublicSafeAndLogged(t *testing.T) {
	for _, mode := range []string{messageModeChat, messageModeResponses, messageModeAnthropic} {
		t.Run(mode, func(t *testing.T) {
			body := []byte(`{"error":{"message":"ExampleVendor rejected the payload","code":"example_vendor_error"}}`)
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			outcome := (&Server{}).writeAttemptFailure(w, r, dispatchRequest{PublicMode: mode},
				upstreamPlan{Path: "/chat/completions"}, &http.Response{StatusCode: http.StatusBadRequest},
				body, false, AttemptRecord{}, credentialRuntime{}, "upstream-request")
			if w.Code != http.StatusBadRequest || strings.Contains(strings.ToLower(w.Body.String()), "examplevendor") ||
				strings.Contains(w.Body.String(), "example_vendor_error") ||
				!strings.Contains(w.Body.String(), "The upstream service rejected the request.") {
				t.Fatalf("unexpected public error: %d %s", w.Code, w.Body)
			}
			if outcome.Record.Error != "example_vendor_error" || outcome.Record.ErrorMessage != "ExampleVendor rejected the payload" {
				t.Fatalf("missing upstream log detail: %+v", outcome.Record)
			}
		})
	}
}

func TestStreamingErrorsAreSanitizedWithoutDiscardingData(t *testing.T) {
	const normal = "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"
	for _, event := range []string{
		`{"error":{"code":"example_vendor_overload","message":"ExampleVendor is overloaded"}}`,
		`{"type":"error","message":"ExampleVendor is overloaded"}`,
		`{"type":"response.failed","response":{"id":"resp_1","error":{"message":"ExampleVendor is overloaded"}}}`,
	} {
		evidence := &streamEvidenceReader{source: strings.NewReader(normal + "data: " + event + "\n\ndata: [DONE]\n\n")}
		body, err := io.ReadAll(newPublicErrorStream(evidence))
		if err != nil || !strings.HasPrefix(string(body), normal) || !strings.Contains(string(body), publicStreamErrorMessage) ||
			strings.Contains(string(body), "ExampleVendor") || !strings.Contains(string(body), "[DONE]") ||
			evidence.errorMessage != "ExampleVendor is overloaded" {
			t.Fatalf("bad sanitized stream: %q, evidence=%q, error=%v", body, evidence.errorMessage, err)
		}
	}
}
