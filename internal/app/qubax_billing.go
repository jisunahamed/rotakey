package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var qubaxRequestIDPattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,199}$")

type qubaxRequestBilling struct {
	Final bool         `json:"final"`
	Cost  *json.Number `json:"cost_usd"`
	Usage struct {
		Input   *int64 `json:"input_tokens"`
		Output  *int64 `json:"output_tokens"`
		Cached  *int64 `json:"cached_tokens"`
		Written *int64 `json:"cache_write_tokens"`
	} `json:"usage"`
}

func isQubaxDealBase(base string) bool { return strings.TrimRight(base, "/") == qubaxBase }

func (s *Server) lookupDealBilling(ctx context.Context, id string) (*qubaxRequestBilling, bool) {
	var upstreamID, base string
	var cipher []byte
	err := s.db.QueryRow(ctx, `SELECT l.upstream_request_id,p.base_url,c.secret_cipher
 FROM request_logs l JOIN providers p ON p.id=l.provider_id
 JOIN credentials c ON c.id=l.credential_id AND c.provider_id=p.id
 WHERE l.request_id=$1`, id).Scan(&upstreamID, &base, &cipher)
	if err != nil || !isQubaxDealBase(base) || !qubaxRequestIDPattern.MatchString(upstreamID) {
		return nil, false
	}
	cacheKey := "deal:qubax:billing:" + id
	if s.redis != nil {
		if raw, e := s.redis.Get(ctx, cacheKey).Bytes(); e == nil {
			var cached *qubaxRequestBilling
			if json.Unmarshal(raw, &cached) == nil {
				return cached, true
			}
		}
	}
	bill := s.readQubaxBilling(ctx, upstreamID, cipher)
	if s.redis != nil {
		ttl := 10 * time.Second
		if bill != nil && bill.Final {
			ttl = 7 * 24 * time.Hour
		}
		_ = s.redis.Set(ctx, cacheKey, encodeBusinessJSON(bill), ttl).Err()
	}
	return bill, true
}

func (s *Server) readQubaxBilling(ctx context.Context, upstreamID string, cipher []byte) *qubaxRequestBilling {
	key, err := s.vault.Decrypt(cipher)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qubaxBase+"/billing/activity/"+url.PathEscape(upstreamID), nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+string(key))
	resp, err := s.businessHTTPClient().Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, truncated, err := boundedBody(resp.Body, 64<<10)
	if err != nil || truncated {
		return nil
	}
	var bill qubaxRequestBilling
	if json.Unmarshal(raw, &bill) != nil {
		return nil
	}
	return &bill
}

func (s *Server) addDealBilling(w http.ResponseWriter, r *http.Request, id string, created time.Time, usage map[string]any) int {
	bill, mayHaveBilling := s.lookupDealBilling(r.Context(), id)
	if !mayHaveBilling {
		return http.StatusOK
	}
	cache := map[string]any{"source": "qubax_billing", "status": "pending", "cached_input_tokens": nil, "cache_write_tokens": nil, "hit": nil}
	usage["prompt_cache"] = cache
	if bill != nil {
		cache["cached_input_tokens"] = bill.Usage.Cached
		cache["cache_write_tokens"] = bill.Usage.Written
		cache["input_tokens"] = bill.Usage.Input
		cache["output_tokens"] = bill.Usage.Output
		if bill.Usage.Cached != nil {
			cache["hit"] = *bill.Usage.Cached > 0
		}
		if adminIDFromContext(r.Context()) != "" {
			cache["provider_cost_usd"] = bill.Cost
		}
		if bill.Final {
			cache["status"] = "settled"
			return http.StatusOK
		}
	}
	if time.Since(created) > 24*time.Hour {
		cache["status"] = "unavailable"
		return http.StatusOK
	}
	w.Header().Set("Retry-After", "10")
	return http.StatusAccepted
}
