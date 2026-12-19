package app

import (
	"bytes"
	"encoding/json"
	"time"
)

// Preserve explicit effort and the caller's output cap. Only request usage
// internally when the caller did not already request a usage frame.
func applyGLMDefaults(payload map[string]any, plan *upstreamPlan) {
	if payload["reasoning_effort"] == nil || payload["reasoning_effort"] == "" {
		payload["reasoning_effort"] = "low"
	}
	if payload["stream"] != true {
		return
	}
	options, _ := payload["stream_options"].(map[string]any)
	if options["include_usage"] == true {
		return
	}
	options = cloneMap(options)
	options["include_usage"] = true
	payload["stream_options"] = options
	plan.PrivateUsage = true
}

// StreamTiming lives only in the operator attempt log. All times use the
// start of the same upstream call. Missing milestones differ from 0 ms.
type StreamTiming struct {
	started        time.Time
	phase          func(string)
	HeadersMS      int64  `json:"headers_ms"`
	ReasoningMS    *int64 `json:"reasoning_ms,omitempty"`
	TextMS         *int64 `json:"text_ms,omitempty"`
	ToolMS         *int64 `json:"tool_ms,omitempty"`
	Finish         string `json:"finish,omitempty"`
	OutputReported bool   `json:"output_reported"`
}

func (t *StreamTiming) observe(chunk map[string]any) {
	choices, _ := chunk["choices"].([]any)
	for _, v := range choices {
		c, _ := v.(map[string]any)
		delta, _ := c["delta"].(map[string]any)
		mark := func(p **int64, phase string) {
			if *p == nil {
				ms := time.Since(t.started).Milliseconds()
				*p = &ms
				if phase != "" && t.phase != nil {
					t.phase(phase)
				}
			}
		}
		for _, key := range []string{"reasoning_content", "reasoning", "content"} {
			if value, _ := delta[key].(string); value != "" {
				if key == "content" {
					mark(&t.TextMS, "Streaming text")
				} else {
					if t.TextMS == nil && t.ToolMS == nil {
						mark(&t.ReasoningMS, "Receiving reasoning")
					} else {
						mark(&t.ReasoningMS, "")
					}
				}
			}
		}
		if calls, _ := delta["tool_calls"].([]any); len(calls) > 0 || delta["function_call"] != nil {
			mark(&t.ToolMS, "Streaming tool calls")
		}
		if reason, _ := c["finish_reason"].(string); reason != "" && len(reason) <= 64 {
			t.Finish = reason
		}
	}
}

// A private usage-only event is consumed after accounting. Preserve the
// original bytes of content, tool calls, terminal markers and errors.
func privateUsageLine(line []byte) ([]byte, bool) {
	if !bytes.Contains(line, []byte(`"usage"`)) {
		return line, false
	}
	data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
	var event map[string]json.RawMessage
	if !ok || json.Unmarshal(data, &event) != nil || event["usage"] == nil || hasUpstreamError(event["error"]) {
		return line, false
	}
	var choices []json.RawMessage
	if json.Unmarshal(event["choices"], &choices) != nil {
		return line, false
	}
	if len(choices) == 0 {
		return nil, true
	}
	delete(event, "usage")
	body, _ := json.Marshal(event)
	return append(append([]byte("data: "), body...), line[len(bytes.TrimRight(line, "\r\n")):]...), false
}
