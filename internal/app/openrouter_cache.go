package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"strings"
	"time"
)

// Redis holds opaque affinity hashes and reuse counters, never cached answers.
func (s *Server) openRouterAffinityKey(req dispatchRequest, route routeRuntime) string {
	var identity any
	if req.Public["session_id"] != nil {
		identity = req.Public["session_id"]
	} else if req.Headers.Get("X-Session-Id") != "" {
		identity = req.Headers.Get("X-Session-Id")
	} else if req.Public["prompt_cache_key"] != nil {
		identity = req.Public["prompt_cache_key"]
	} else if req.Headers.Get("X-Rotakey-Session-Id") != "" {
		identity = []string{req.Headers.Get("X-Rotakey-User-Id"), req.Headers.Get("X-Rotakey-Session-Id")}
	} else {
		// A conversation fingerprint is not a user identity. It only improves
		// best-effort affinity when no client identifier exists.
		prefix := map[string]any{"system": req.Public["system"], "instructions": req.Public["instructions"], "tools": req.Public["tools"]}
		for _, field := range []string{"messages", "input"} {
			if items, ok := req.Public[field].([]any); ok && len(items) > 0 {
				prefix[field] = items[0]
				if len(items) > 1 {
					prefix[field+"_next"] = items[1]
				}
			}
		}
		identity = prefix
	}
	encoded, _ := json.Marshal([]any{route.Provider.ID, route.Model.UpstreamModel, identity})
	mac := hmac.New(sha256.New, s.cfg.MasterKey)
	_, _ = mac.Write(encoded)
	return "openrouter:affinity:" + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) openRouterPreferredCredential(ctx context.Context, req dispatchRequest, route routeRuntime) string {
	if s.redis == nil {
		return ""
	}
	value, _ := s.redis.Get(ctx, s.openRouterAffinityKey(req, route)).Result()
	return value
}
func (s *Server) rememberOpenRouterCredential(ctx context.Context, req dispatchRequest, candidate routeCandidate) {
	if s.redis == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = s.redis.Set(ctx, s.openRouterAffinityKey(req, candidate.Route), candidate.Credential.ID, time.Hour).Err()
}

func containsCacheControl(v any) bool {
	switch node := v.(type) {
	case map[string]any:
		for k, item := range node {
			if k == "cache_control" || k == "prompt_cache_options" || k == "prompt_cache_breakpoint" {
				return true
			}
			if containsCacheControl(item) {
				return true
			}
		}
	case []any:
		for _, item := range node {
			if containsCacheControl(item) {
				return true
			}
		}
	}
	return false
}

// Explicit cache writes can cost more than ordinary input. Enable Anthropic's
// documented short-TTL automatic boundary only after observed prefix reuse and
// published rates demonstrate break-even within two reads. Unknown rates keep
// native caching untouched. User-provided controls always win.
func (s *Server) optimizeOpenRouterPromptCache(ctx context.Context, req dispatchRequest, route routeRuntime, payload map[string]any) {
	if s.redis == nil || s.db == nil || !strings.HasPrefix(route.Model.UpstreamModel, "anthropic/") || containsCacheControl(payload) || strings.EqualFold(req.Headers.Get("X-Rotakey-Prompt-Cache"), "off") {
		return
	}
	if req.PublicMode != messageModeChat && req.PublicMode != messageModeResponses && req.PublicMode != messageModeAnthropic {
		return
	}
	var raw []byte
	if s.db.QueryRow(ctx, `SELECT metadata->'pricing' FROM openrouter_catalog WHERE provider_id=$1 AND model_id=$2`, route.Provider.ID, route.Model.UpstreamModel).Scan(&raw) != nil {
		return
	}
	if !cacheWriteBreaksEven(raw) {
		return
	}
	prefix := map[string]any{"system": payload["system"], "instructions": payload["instructions"], "tools": payload["tools"]}
	if messages, ok := payload["messages"].([]any); ok && len(messages) > 0 {
		prefix["first_message"] = messages[0]
	}
	if input, ok := payload["input"].([]any); ok && len(input) > 0 {
		prefix["first_input"] = input[0]
	}
	encoded, _ := json.Marshal(prefix)
	// Small/empty prefixes are unlikely to meet provider minimums. The provider
	// remains authoritative about tokenization and actual cacheability.
	if len(encoded) < 4096 {
		return
	}
	mac := hmac.New(sha256.New, s.cfg.MasterKey)
	_, _ = mac.Write(encoded)
	key := "openrouter:prefix:" + route.Provider.ID + ":" + route.Model.UpstreamModel + ":" + hex.EncodeToString(mac.Sum(nil))
	pipe := s.redis.TxPipeline()
	count := pipe.Incr(ctx, key)
	pipe.Expire(ctx, key, 10*time.Minute)
	if _, err := pipe.Exec(ctx); err != nil || count.Val() < 2 {
		return
	}
	payload["cache_control"] = map[string]any{"type": "ephemeral", "ttl": "5m"}
}

func cacheWriteBreaksEven(raw []byte) bool {
	var rates map[string]string
	if json.Unmarshal(raw, &rates) != nil {
		return false
	}
	base, bok := new(big.Rat).SetString(rates["prompt"])
	read, rok := new(big.Rat).SetString(rates["input_cache_read"])
	write, wok := new(big.Rat).SetString(rates["input_cache_write"])
	if !bok || !rok || !wok || base.Sign() <= 0 || read.Sign() < 0 || write.Sign() < 0 || read.Cmp(base) >= 0 {
		return false
	}
	// write + two reads <= three uncached calls.
	cached := new(big.Rat).Add(write, new(big.Rat).Mul(big.NewRat(2, 1), read))
	return cached.Cmp(new(big.Rat).Mul(big.NewRat(3, 1), base)) <= 0
}
