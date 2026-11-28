package app

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Restart recovery only polls accepted jobs. It never replays a submission.
func (s *Server) pollOpenRouterJobs(ctx context.Context) {
	rows, err := s.db.Query(ctx, `SELECT id FROM openrouter_resources WHERE kind IN ('videos','batches') AND COALESCE(state->>'status','') NOT IN ('completed','failed','cancelled','canceled','expired','deleted') AND updated_at<NOW()-INTERVAL '30 seconds' AND created_at>NOW()-INTERVAL '7 days' ORDER BY updated_at LIMIT 10`)
	if err != nil {
		return
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		jobCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		resource, err := s.loadOpenRouterResource(jobCtx, id)
		if err != nil {
			cancel()
			continue
		}
		provider, err := scanProvider(s.db.QueryRow(jobCtx, `SELECT `+providerColumns+` FROM providers WHERE id=$1 AND enabled=TRUE`, resource.ProviderID))
		if err != nil || !isOpenRouterProvider(provider) {
			cancel()
			continue
		}
		var cipher []byte
		if s.db.QueryRow(jobCtx, `SELECT secret_cipher FROM credentials WHERE id=$1 AND provider_id=$2 AND enabled=TRUE`, resource.CredentialID, provider.ID).Scan(&cipher) != nil {
			cancel()
			continue
		}
		secret, err := s.vault.Decrypt(cipher)
		if err != nil {
			cancel()
			continue
		}
		request, _ := http.NewRequestWithContext(jobCtx, http.MethodGet, strings.TrimRight(provider.BaseURL, "/")+"/"+resource.Kind+"/"+url.PathEscape(resource.UpstreamID), nil)
		applyProviderHeaders(request, provider, secret)
		response, err := doProviderRequest(provider, request)
		if err != nil {
			cancel()
			continue
		}
		body, truncated, err := boundedBody(response.Body, 1<<20)
		_ = response.Body.Close()
		if response.StatusCode == 200 && err == nil && !truncated {
			observer := newOpenRouterObserver(false, 1<<20)
			_, _ = observer.Write(body)
			observer.finish()
			candidate := routeCandidate{Route: routeRuntime{Provider: provider}, Credential: credentialRuntime{CredentialView: CredentialView{ID: resource.CredentialID}}}
			req := dispatchRequest{RequestID: resource.RequestID, Endpoint: resource.Kind, Alias: resource.Alias}
			s.saveOpenRouterResource(jobCtx, req, candidate, observer)
			if resource.RequestID != "" && len(observer.usage) > 0 {
				s.saveOpenRouterUsage(jobCtx, req, candidate, observer, response.Header, false)
			}
		}
		cancel()
	}
}
