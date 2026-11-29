package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (s *Server) startBusinessUsage(ctx context.Context, id string, b businessProfile, k businessUserKey, path, model string) bool {
	_, e := s.db.Exec(ctx, `INSERT INTO business_usage(request_id,business_id,user_id,key_hash,endpoint,model) VALUES($1,$2,$3,$4,$5,$6)`, id, b.ID, k.UserID, k.Hash, path, model)
	return e == nil
}

func (s *Server) noteBusinessGeneration(ctx context.Context, id, generation string, status int) {
	if !businessKeyHash.MatchString(generation) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_, _ = s.db.Exec(ctx, `UPDATE business_usage SET generation_id=$2,status_code=$3,checked_at=NOW() WHERE request_id=$1`, id, generation, status)
}

func (s *Server) finishBusinessUsage(ctx context.Context, id string, code int, o *openRouterObserver, delivered bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var reported []byte
	var cost *string
	settlement := "pending"
	generation := ""
	if o != nil {
		if len(o.usage) > 0 {
			reported = encodeBusinessJSON(o.usage)
		}
		cost = decimalCost(o.usage["cost"])
		if businessKeyHash.MatchString(o.generation) {
			generation = o.generation
		}
	}
	if cost != nil {
		settlement = "reported"
	}
	if cost == nil && code >= 400 && generation == "" {
		settlement = "unavailable"
	}
	if _, e := s.db.Exec(ctx, `UPDATE business_usage SET status_code=$2, generation_id=COALESCE(NULLIF($3,''),generation_id),
 usage=COALESCE($4,usage), cost_usd=COALESCE($5::numeric,cost_usd),
 settlement=CASE WHEN settlement='settled' THEN settlement ELSE $6 END, delivered=$7, checked_at=NOW()
 WHERE request_id=$1`, id, code, generation, reported, cost, settlement, delivered); e != nil {
		s.logger.Warn("business usage write failed", "request_id", id)
	}
}

type businessPendingUsage struct {
	ID, Generation, Endpoint string
	Cipher                   []byte
}

func (s *Server) reconcileBusinessUsage(ctx context.Context) {
	rows, e := s.db.Query(ctx, `SELECT u.request_id,u.generation_id,u.endpoint,k.secret_cipher FROM business_usage u
 JOIN business_keys k ON k.business_id=u.business_id AND k.hash=u.key_hash
 WHERE u.settlement='pending' AND u.generation_id<>'' AND u.checked_at<NOW()-INTERVAL '30 seconds'
 AND u.created_at>NOW()-INTERVAL '24 hours' ORDER BY u.checked_at LIMIT 20`)
	if e != nil {
		return
	}
	var pending []businessPendingUsage
	for rows.Next() {
		var item businessPendingUsage
		if rows.Scan(&item.ID, &item.Generation, &item.Endpoint, &item.Cipher) == nil {
			pending = append(pending, item)
		}
	}
	rows.Close()
	for _, item := range pending {
		s.settleBusinessGeneration(ctx, item)
	}
	s.pollBusinessJobs(ctx)
	_, _ = s.db.Exec(ctx, `UPDATE business_usage SET settlement='unavailable' WHERE settlement='pending' AND created_at<NOW()-INTERVAL '24 hours' AND endpoint NOT IN ('/v1/videos','/v1/batches')`)
	_, _ = s.db.Exec(ctx, `UPDATE business_usage SET settlement='unavailable' WHERE settlement='pending' AND created_at<NOW()-INTERVAL '7 days'`)
}

func (s *Server) settleBusinessGeneration(ctx context.Context, item businessPendingUsage) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	raw, status, e := s.businessMetadata(ctx, item.Cipher, "/v1/generation", url.Values{"id": {item.Generation}})
	if status == 200 && e == nil {
		var result struct{ Data map[string]any }
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if decoder.Decode(&result) == nil {
			cost := decimalCost(result.Data["total_cost"])
			if cost != nil {
				usage := map[string]any{"prompt_tokens": result.Data["tokens_prompt"], "completion_tokens": result.Data["tokens_completion"], "prompt_tokens_details": map[string]any{"cached_tokens": result.Data["native_tokens_cached"]}, "completion_tokens_details": map[string]any{"reasoning_tokens": result.Data["native_tokens_reasoning"]}}
				_, _ = s.db.Exec(ctx, `UPDATE business_usage SET settlement='settled',cost_usd=$2::numeric,usage=COALESCE(usage,$3),checked_at=NOW() WHERE request_id=$1 AND settlement='pending'`, item.ID, *cost, encodeBusinessJSON(usage))
				return
			}
		}
	}
	_, _ = s.db.Exec(ctx, `UPDATE business_usage SET checked_at=NOW() WHERE request_id=$1 AND settlement='pending'`, item.ID)
}

func (s *Server) businessMetadata(ctx context.Context, cipher []byte, path string, query url.Values) ([]byte, int, error) {
	secret, e := s.vault.Decrypt(cipher)
	if e != nil {
		return nil, 0, e
	}
	req, e := businessUpstream(ctx, "GET", path, query, secret, nil)
	if e != nil {
		return nil, 0, e
	}
	response, e := s.businessHTTPClient().Do(req)
	if e != nil {
		return nil, 0, e
	}
	defer response.Body.Close()
	raw, truncated, e := boundedBody(response.Body, 2<<20)
	if truncated {
		return nil, 413, e
	}
	return raw, response.StatusCode, e
}

func (s *Server) pollBusinessJobs(ctx context.Context) {
	rows, e := s.db.Query(ctx, `SELECT b.business_id,b.user_id,b.key_hash,b.resource_id,b.kind,b.request_id,k.secret_cipher FROM business_resources b
 JOIN business_keys k ON k.business_id=b.business_id AND k.hash=b.key_hash
 JOIN business_usage u ON u.request_id=b.request_id
 WHERE b.kind IN ('videos','batches') AND u.settlement='pending'
 AND b.checked_at<NOW()-INTERVAL '30 seconds' ORDER BY b.checked_at LIMIT 10`)
	if e != nil {
		return
	}
	type job struct {
		business, user, key, id, kind, request string
		cipher                                 []byte
	}
	var jobs []job
	for rows.Next() {
		var j job
		if rows.Scan(&j.business, &j.user, &j.key, &j.id, &j.kind, &j.request, &j.cipher) == nil {
			jobs = append(jobs, j)
		}
	}
	rows.Close()
	for _, j := range jobs {
		if !businessKeyHash.MatchString(j.id) {
			continue
		}
		work, cancel := context.WithTimeout(ctx, 12*time.Second)
		raw, status, e := s.businessMetadata(work, j.cipher, "/v1/"+j.kind+"/"+j.id, nil)
		if status == 200 && e == nil {
			o := newOpenRouterObserver(false, 2<<20)
			o.consumeJSON(raw)
			s.saveBusinessResource(work, j.business, businessUserKey{UserID: j.user, Hash: j.key}, j.kind, j.request, o)
			if businessKeyHash.MatchString(o.generation) {
				_, _ = s.db.Exec(work, `UPDATE business_usage SET generation_id=$2 WHERE request_id=$1 AND generation_id=''`, j.request, o.generation)
			}
			cost := decimalCost(o.usage["cost"])
			if cost != nil {
				_, _ = s.db.Exec(work, `UPDATE business_usage SET settlement='settled',cost_usd=$2::numeric,usage=$3,checked_at=NOW() WHERE request_id=$1 AND settlement='pending'`, j.request, *cost, encodeBusinessJSON(o.usage))
			}
		}
		_, _ = s.db.Exec(work, `UPDATE business_resources SET checked_at=NOW() WHERE business_id=$1 AND resource_id=$2`, j.business, j.id)
		cancel()
	}
}

func (s *Server) getBusinessUsage(w http.ResponseWriter, r *http.Request, business, id string) {
	var external, user, endpoint, model, generation, settlement string
	var code *int
	var delivered *bool
	var cost *string
	var usage []byte
	var started time.Time
	e := s.db.QueryRow(r.Context(), `SELECT u.external_id,b.user_id,b.endpoint,b.model,b.generation_id,b.settlement,b.status_code,b.delivered,b.cost_usd::text,b.usage,b.created_at
 FROM business_usage b JOIN business_users u ON u.business_id=b.business_id AND u.id=b.user_id WHERE b.business_id=$1 AND b.request_id=$2`, business, id).Scan(&external, &user, &endpoint, &model, &generation, &settlement, &code, &delivered, &cost, &usage, &started)
	if e != nil {
		businessNotFound(w)
		return
	}
	if requested := r.Header.Get("X-Rotakey-User-Id"); requested != "" && requested != external {
		businessNotFound(w)
		return
	}
	var native any
	_ = json.Unmarshal(usage, &native)
	state := 200
	if settlement == "pending" {
		w.Header().Set("Retry-After", "10")
		state = 202
	}
	writeJSON(w, state, map[string]any{"request_id": id, "user_id": user, "external_user_id": external, "endpoint": endpoint, "model": model, "generation_id": generation,
		"status_code": code, "settlement": settlement, "usage": native, "normalized_usage": normalizeOpenRouterUsage(native), "cost_usd": cost, "currency": "USD", "delivered": delivered, "created_at": started})
}

func (s *Server) businessUsageList(w http.ResponseWriter, r *http.Request, business string) {
	params := r.URL.Query()
	from, to := time.Now().UTC().AddDate(0, 0, -30), time.Now().UTC()
	for _, field := range []struct {
		name string
		dest *time.Time
	}{{"from", &from}, {"to", &to}} {
		if v := params.Get(field.name); v != "" {
			parsed, e := time.Parse(time.RFC3339, v)
			if e != nil {
				writeError(w, 400, "invalid_time_range", "Use RFC3339 timestamps.")
				return
			}
			*field.dest = parsed
		}
	}
	if !to.After(from) || to.Sub(from) > 366*24*time.Hour {
		writeError(w, 400, "invalid_time_range", "Use a positive range of at most 366 days.")
		return
	}
	var count, pending int
	var cost, prompt, completion *string
	e := s.db.QueryRow(r.Context(), `SELECT count(*),count(*) FILTER (WHERE b.settlement='pending'),sum(b.cost_usd)::text,
 sum(CASE WHEN jsonb_typeof(COALESCE(b.usage->'input_tokens',b.usage->'prompt_tokens'))='number' THEN COALESCE(b.usage->>'input_tokens',b.usage->>'prompt_tokens')::numeric END)::text,
 sum(CASE WHEN jsonb_typeof(COALESCE(b.usage->'output_tokens',b.usage->'completion_tokens'))='number' THEN COALESCE(b.usage->>'output_tokens',b.usage->>'completion_tokens')::numeric END)::text
 FROM business_usage b JOIN business_users u ON u.business_id=b.business_id AND u.id=b.user_id
 WHERE b.business_id=$1 AND b.created_at >= $2 AND b.created_at < $3 AND ($4='' OR u.external_id=$4) AND ($5='' OR b.model=$5)`,
		business, from, to, strings.TrimSpace(params.Get("external_user_id")), params.Get("model")).Scan(&count, &pending, &cost, &prompt, &completion)
	if e != nil {
		businessDBError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"source": "rotakey_observed", "request_count": count, "pending_count": pending, "cost_usd": cost, "input_tokens": prompt, "output_tokens": completion, "currency": "USD", "from": from, "to": to})
}
