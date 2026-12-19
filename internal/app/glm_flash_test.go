package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGLMPrivateUsageAndTimings(t *testing.T) {
	const visible = "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\n"
	const usage = "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":13,\"completion_tokens\":8}}\n\n"
	const end = "data: [DONE]\n\n"
	for _, requested := range []bool{true, false} {
		s, c, p := chatAttempt(t, "https://integrate.api.nvidia.com/v1")
		s.db = unreachablePostgres(t)
		c.Route.Model.UpstreamModel = "z-ai/glm-5.3-flash"
		options := map[string]any{"include_usage": requested}
		p.Payload = map[string]any{"stream": true, "stream_options": options}
		applyGLMDefaults(p.Payload, &p)
		if options["include_usage"] != requested || p.Payload["reasoning_effort"] != "low" || p.Payload["stream_options"].(map[string]any)["include_usage"] != true {
			t.Fatal(p.Payload)
		}
		client := &http.Client{Transport: businessTestTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(visible + usage + end))}, nil
		})}
		w := httptest.NewRecorder()
		out := s.runAttempt(w, httptest.NewRequest("POST", "/v1/chat/completions", nil), dispatchRequest{Stream: true, PublicMode: messageModeChat}, c, p, client, context.Background(), reservation{}, true)
		want := visible + end
		if requested {
			want = visible + usage + end
		}
		m := out.Record.StreamTiming
		if w.Body.String() != want || out.OutputTokens != 8 || out.InputTokens != 13 || m == nil || !m.OutputReported || m.TextMS == nil || m.ReasoningMS == nil || *m.TextMS < *m.ReasoningMS || m.Finish != "stop" || m.ToolMS != nil {
			t.Fatalf("out=%+v timing=%+v public=%q", out, m, w.Body.String())
		}
	}
}

func TestGLMRetryWindowDoesNotCutOffPendingCall(t *testing.T) {
	s, c, p := chatAttempt(t, "https://integrate.api.nvidia.com/v1")
	s.db = unreachablePostgres(t)
	c.Route.Model.UpstreamModel = "z-ai/glm-5.3-flash"
	calls := 0
	client := &http.Client{Transport: businessTestTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		select {
		case <-time.After(80 * time.Millisecond):
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n"))}, nil
	})}
	ctx := context.WithValue(t.Context(), queueDeadlineKey{}, time.Now().Add(40*time.Millisecond))
	run := func() attemptOutcome {
		return s.runAttempt(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/chat/completions", nil), dispatchRequest{Stream: true, PublicMode: messageModeChat}, c, p, client, ctx, reservation{}, true)
	}
	if out := run(); !out.Done || out.Status != 200 {
		t.Fatal(out)
	}
	if out := run(); out.ErrorCode != "upstream_queue_timeout" || calls != 1 {
		t.Fatal(out, calls)
	}
}

func TestGLMExplicitEffortAndReasoningLimit(t *testing.T) {
	p := upstreamPlan{}
	body := map[string]any{"reasoning_effort": "high", "max_tokens": 32000}
	applyGLMDefaults(body, &p)
	if body["reasoning_effort"] != "high" || body["max_tokens"] != 32000 || body["stream_options"] != nil {
		t.Fatal(body)
	}
	m := &StreamTiming{started: time.Now()}
	reader := streamEvidenceReader{timing: m}
	reader.observe([]byte(`data: {"choices":[{"delta":{"reasoning_content":"x"},"finish_reason":"length"}]}`))
	if m.Finish != "length" || m.ReasoningMS == nil || m.TextMS != nil || m.ToolMS != nil || m.OutputReported {
		t.Fatal(m)
	}
	reader.observe([]byte(`data: {"choices":[{"delta":{"tool_calls":[{"index":0}]},"finish_reason":"tool_calls"}]}`))
	if m.ToolMS == nil || m.TextMS != nil || m.Finish != "tool_calls" {
		t.Fatal(m)
	}
}
