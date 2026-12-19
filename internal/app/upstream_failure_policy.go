package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const upstreamQueueBudget = 30 * time.Second

type queueDeadlineKey struct{}

var errUpstreamQueueBudget = errors.New("The upstream service did not start a response within " + upstreamQueueBudget.String() + ".")

func isNVIDIAKimiChat(route routeRuntime, path string) bool {
	return path == "/chat/completions" && isNVIDIAOpenAIProvider(route.Provider) &&
		strings.EqualFold(route.Model.UpstreamModel, "moonshotai/kimi-k3.1-pro")
}

func isNVIDIAGLMFlash(route routeRuntime, path string) bool {
	return path == "/chat/completions" && isNVIDIAOpenAIProvider(route.Provider) &&
		strings.EqualFold(route.Model.UpstreamModel, "z-ai/glm-5.3-flash")
}

func inferenceAttemptContext(ctx context.Context, provider Provider, stream, boundedQueue bool) (context.Context, context.CancelFunc) {
	if stream && boundedQueue {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, providerRetryTimeout(provider, stream))
}

func canRetryWithinQueueBudget(outcome attemptOutcome) bool {
	if outcome.Done || outcome.Compatibility || outcome.ErrorCode == "upstream_queue_timeout" ||
		credentialIndependentFailure(outcome.Status, outcome.ErrorMessage) {
		return false
	}
	switch outcome.Status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
		return true
	}
	return outcome.Status >= 500 || outcome.Record.Error == "connection_error"
}

// Stop the timer at the response headers. The parent context and body retain
// the ordinary inference timeout, including for a long-running stream.
func doBeforeUpstreamDeadline(client *http.Client, req *http.Request, deadline time.Time) (*http.Response, func(), error) {
	if deadline.IsZero() {
		response, err := client.Do(req)
		return response, func() {}, err
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return nil, func() {}, errUpstreamQueueBudget
	}
	ctx, cancel := context.WithCancel(req.Context())
	timer := time.AfterFunc(remaining, cancel)
	response, err := client.Do(req.WithContext(ctx))
	if !timer.Stop() {
		cancel()
		if response != nil {
			_ = response.Body.Close()
		}
		return nil, func() {}, errUpstreamQueueBudget
	}
	return response, cancel, err
}

// Stop key rotation after two identical 5xx replies to the same payload.
// A changed repair payload or another route
// gets its own budget; capacity waits and credential rejections are excluded.
func repeatedFailureKey(candidate routeCandidate, plan upstreamPlan, outcome attemptOutcome) string {
	if outcome.Done || outcome.Compatibility || outcome.Status < 500 || outcome.Record.ErrorMessage == "" {
		return ""
	}
	return fmt.Sprintf("%s:%s:%x:%d:%s", candidate.Route.Model.ID, plan.Path, sha256.Sum256(plan.Encoded), outcome.Status, outcome.Record.ErrorMessage)
}

// These errors describe the model/request contract, not the credential.
func credentialIndependentFailure(status int, message string) bool {
	if status < 400 {
		return false
	}
	message = strings.ToLower(message)
	for _, signal := range []string{"failed to apply prompt template", "requires --tool-call-parser", "requires --enable-auto-tool-choice"} {
		if strings.Contains(message, signal) {
			return true
		}
	}
	return false
}

func providerBackoffKey(providerID string) string {
	return "provider:admission:" + providerID + ":backoff"
}

func boundedCallerRequestID(value string) string {
	if len(value) > 128 {
		return ""
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':') {
			return ""
		}
	}
	return value
}

// A provider worker cap cannot be bypassed by rotating keys. Pause the provider
// and re-admit through its FIFO without treating busy capacity as an outage.
func providerConcurrencyHold(status int, headers http.Header, body []byte) (time.Duration, bool) {
	if status != http.StatusServiceUnavailable && status != http.StatusTooManyRequests {
		return 0, false
	}
	message := strings.ToLower(upstreamErrorMessage(body, nil))
	if !providerConcurrencyMessage(message) {
		return 0, false
	}
	hold := parseRetryAfter(headers.Get("Retry-After"))
	if hold <= 0 {
		hold = 2 * time.Second
	}
	return min(hold, 24*time.Hour), true
}

func providerConcurrencyMessage(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, "worker local total request limit reached") ||
		strings.Contains(message, "concurrency limit exceeded for user")
}

// The upstream router has already rejected admission. Trying more keys at
// that provider immediately just sends the same request to the same queue.
func providerQueueSaturated(status int, message string) bool {
	if status != http.StatusServiceUnavailable && status != http.StatusTooManyRequests {
		return false
	}
	message = strings.ToLower(message)
	return strings.Contains(message, "router policy class ") &&
		(strings.Contains(message, " queue max_wait_ms limit reached") ||
			strings.Contains(message, " queue requests limit reached"))
}
