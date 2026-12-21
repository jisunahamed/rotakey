package app

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const upstreamUnavailableMessage = "The upstream service is temporarily unavailable."

func deploymentKey(route routeRuntime) string {
	return "deployment:unavailable:" + route.Provider.ID + ":" + route.Model.UpstreamModel
}

func deploymentFailureCode(code string) bool {
	return code == "upstream_deployment_degraded" || code == "upstream_deployment_retired"
}

func nvidiaDeploymentFailure(status int, diagnostic string) (string, time.Duration) {
	message := strings.ToLower(diagnostic)
	switch {
	case status == http.StatusBadRequest && strings.Contains(message, "function id ") && strings.Contains(message, "degraded function cannot be invoked"):
		return "upstream_deployment_degraded", time.Minute
	case status == http.StatusGone && strings.Contains(message, "has reached its end of life") && strings.Contains(message, "no longer available"):
		return "upstream_deployment_retired", time.Hour
	}
	return "", 0
}

func (s *Server) deploymentRejection(ctx context.Context, route routeRuntime, record AttemptRecord, requestID string) (attemptOutcome, bool) {
	if !isNVIDIAOpenAIProvider(route.Provider) {
		return attemptOutcome{}, false
	}
	code, hold := nvidiaDeploymentFailure(record.StatusCode, record.ErrorMessage)
	if hold == 0 {
		return attemptOutcome{}, false
	}
	if s.redis != nil {
		_ = s.redis.Set(ctx, deploymentKey(route), code, hold).Err()
	}
	record.Error, record.Retryable = code, false
	return attemptOutcome{Status: http.StatusServiceUnavailable, ErrorCode: "upstream_unavailable", ErrorMessage: upstreamUnavailableMessage, Record: record, UpstreamRequestID: requestID}, true
}

func (s *Server) excludeUnavailableDeployments(ctx context.Context, candidates []routeCandidate) []routeCandidate {
	if s.redis == nil {
		return candidates
	}
	positions := map[string]int{}
	keys := []string{}
	for _, candidate := range candidates {
		if !isNVIDIAOpenAIProvider(candidate.Route.Provider) {
			continue
		}
		key := deploymentKey(candidate.Route)
		if _, ok := positions[key]; !ok {
			positions[key] = len(keys)
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return candidates
	}
	values, err := s.redis.MGet(ctx, keys...).Result()
	if err != nil {
		return candidates
	}
	usable := make([]routeCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		pos, ok := positions[deploymentKey(candidate.Route)]
		if !ok || values[pos] == nil {
			usable = append(usable, candidate)
		}
	}
	return usable
}

func stripKnownUnsupportedGPTOSSFields(payload map[string]any, route routeRuntime, path string) []string {
	if path != "/chat/completions" || (route.Model.UpstreamModel != "gpt-oss-120b" && route.Model.UpstreamModel != "openai/gpt-oss-120b") {
		return nil
	}
	u, err := url.Parse(route.Provider.BaseURL)
	if err != nil || u.Scheme != "https" {
		return nil
	}
	switch strings.ToLower(u.Hostname()) {
	case "api.groq.com":
		return stripTopLevelParameters(payload, []string{"metadata"})
	case "api.cerebras.ai":
		return stripTopLevelParameters(payload, []string{"prompt_cache_key"})
	default:
		return nil
	}
}
