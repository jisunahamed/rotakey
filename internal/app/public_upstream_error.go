package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
)

func (s *Server) writeResourceUpstreamError(w http.ResponseWriter, r *http.Request, mode string, status int, body, secret []byte) {
	s.logger.Warn("upstream resource request rejected", "request_id", requestIDFromContext(r.Context()),
		"status", status, "code", upstreamErrorCode(body), "message", upstreamErrorMessage(body, secret))
	code, message := publicUpstreamError(status, "")
	s.writePoolError(w, r, mode, status, code, message)
}

// Public errors use gateway-owned text. Provider replies are diagnostic
// evidence and must never be used as public error codes or messages.
func publicUpstreamError(status int, reason string) (code, message string) {
	switch {
	case status == 503 && reason == "upstream_queue_timeout":
		return "upstream_queue_timeout", errUpstreamQueueBudget.Error()
	case status == 503 && reason == "upstream_queue_saturated":
		return "upstream_queue_saturated", "The upstream service is busy. Try again shortly."
	case status == 429:
		return "upstream_rate_limited", "The upstream service is rate limiting requests. Try again shortly."
	case status == 408 || status == 504:
		return "upstream_timeout", "The upstream service timed out."
	case status == 400 || status == 413 || status == 422:
		return "upstream_invalid_request", "The upstream service rejected the request."
	case status >= 500:
		return "upstream_unavailable", "The upstream service is temporarily unavailable."
	default:
		return "upstream_error", "The upstream service could not complete the request."
	}
}

const publicStreamErrorMessage = "The upstream service returned an error after the response started."

// Inspect original SSE before passing it here. This reader changes only error
// events, preserves arbitrary JSON numbers, and doesn't buffer the whole stream.
type publicErrorStream struct {
	hideUsage, skipSeparator bool
	reader                   *bufio.Reader
	pending                  []byte
	err                      error
}

func newPublicErrorStream(source io.Reader) *publicErrorStream {
	return &publicErrorStream{reader: bufio.NewReader(source)}
}

func (s *publicErrorStream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(s.pending) == 0 && s.err == nil {
		line, err := s.reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			line = append([]byte(nil), line...)
			for errors.Is(err, bufio.ErrBufferFull) {
				var part []byte
				part, err = s.reader.ReadSlice('\n')
				if len(line)+len(part) > 4<<20 {
					s.err = errors.New("upstream event exceeds the stream limit")
					return 0, s.err
				}
				line = append(line, part...)
			}
		}
		s.pending, s.err = sanitizeUpstreamEvent(line), err
		if s.hideUsage {
			if s.skipSeparator && len(bytes.TrimSpace(s.pending)) == 0 {
				s.pending = nil
				s.skipSeparator = false
				continue
			}
			s.pending, s.skipSeparator = privateUsageLine(s.pending)
		}
	}
	if len(s.pending) == 0 {
		return 0, s.err
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func sanitizeUpstreamEvent(line []byte) []byte {
	data, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:"))
	if !ok {
		return line
	}
	var event, response map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(data), &event) != nil {
		return line
	}
	innerErr := json.Unmarshal(event["response"], &response)
	kind := string(event["type"])
	if kind != `"error"` && kind != `"response.failed"` &&
		!hasUpstreamError(event["error"]) && (innerErr != nil || !hasUpstreamError(response["error"])) {
		return line
	}
	safe, _ := json.Marshal(map[string]string{"code": "upstream_stream_error", "type": "api_error", "message": publicStreamErrorMessage})
	if kind == `"error"` || hasUpstreamError(event["error"]) {
		clean := map[string]json.RawMessage{"error": safe}
		if kind == `"error"` {
			clean["type"] = event["type"]
			clean["code"] = json.RawMessage(`"upstream_stream_error"`)
			clean["message"] = json.RawMessage(strconv.Quote(publicStreamErrorMessage))
		}
		event = clean
	} else {
		clean := map[string]json.RawMessage{"error": safe, "status": json.RawMessage(`"failed"`)}
		for _, key := range []string{"id", "object", "created_at"} {
			if response[key] != nil {
				clean[key] = response[key]
			}
		}
		body, _ := json.Marshal(clean)
		event = map[string]json.RawMessage{"type": json.RawMessage(`"response.failed"`), "response": body}
	}
	body, _ := json.Marshal(event)
	ending := line[len(bytes.TrimRight(line, "\r\n")):]
	return append(append([]byte("data: "), body...), ending...)
}

func hasUpstreamError(raw json.RawMessage) bool {
	return len(raw) != 0 && !bytes.Equal(raw, []byte("null"))
}
