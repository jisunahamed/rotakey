package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Observes bounded metadata while forwarding bytes unchanged. SSE event data is
// joined across lines; a large content event is skipped, never truncated on wire.
type openRouterObserver struct {
	stream      bool
	body        limitedCapture
	line        []byte
	event       []byte
	skipLine    bool
	skipEvent   bool
	usage       map[string]any
	generation  string
	responseID  string
	status      string
	streamError bool
}

func newOpenRouterObserver(stream bool, limit int64) *openRouterObserver {
	return &openRouterObserver{stream: stream, body: limitedCapture{limit: max(limit, 1<<20)}, usage: map[string]any{}}
}
func (o *openRouterObserver) Write(p []byte) (int, error) {
	if !o.stream {
		return o.body.Write(p)
	}
	for _, b := range p {
		if b == '\n' {
			o.consumeLine()
			o.line = nil
			o.skipLine = false
			continue
		}
		if !o.skipLine {
			if len(o.line) < 1<<20 {
				o.line = append(o.line, b)
			} else {
				o.line = nil
				o.skipLine = true
				o.skipEvent = true
			}
		}
	}
	return len(p), nil
}
func (o *openRouterObserver) consumeLine() {
	if o.skipLine {
		return
	}
	line := bytes.TrimSuffix(o.line, []byte{'\r'})
	if len(line) == 0 {
		if !o.skipEvent {
			o.consumeJSON(o.event)
		}
		o.event = nil
		o.skipEvent = false
		return
	}
	if bytes.HasPrefix(line, []byte("data:")) && !o.skipEvent {
		data := bytes.TrimPrefix(line, []byte("data:"))
		data = bytes.TrimPrefix(data, []byte(" "))
		if len(o.event)+len(data) > 1<<20 {
			o.event = nil
			o.skipEvent = true
			return
		}
		if len(o.event) > 0 {
			o.event = append(o.event, '\n')
		}
		o.event = append(o.event, data...)
	}
}
func (o *openRouterObserver) finish() {
	if o.stream {
		if len(o.line) > 0 {
			o.consumeLine()
		}
		if !o.skipEvent {
			o.consumeJSON(o.event)
		}
	} else if !o.body.truncated {
		o.consumeJSON(o.body.Bytes())
	}
}
func (o *openRouterObserver) consumeJSON(raw []byte) {
	var v map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return
	}
	o.observe(v)
	if nested, ok := v["data"].(map[string]any); ok {
		o.observe(nested)
	}
	if nested, ok := v["response"].(map[string]any); ok {
		o.observe(nested)
	}
	if nested, ok := v["message"].(map[string]any); ok {
		o.observe(nested)
	}
	if v["type"] == "error" || (v["error"] != nil && v["error"] != false) {
		o.streamError = true
	}
}
func (o *openRouterObserver) observe(v map[string]any) {
	if id, ok := v["generation_id"].(string); ok && id != "" {
		o.generation = id
	}
	if id, ok := v["id"].(string); ok && id != "" {
		o.responseID = id
		if strings.HasPrefix(id, "gen-") {
			o.generation = id
		}
	}
	if status, ok := v["status"].(string); ok {
		o.status = status
	}
	if usage, ok := v["usage"].(map[string]any); ok {
		for k, value := range usage {
			o.usage[k] = value
		}
	}
}

func reportedUsageTokens(usage map[string]any) (int64, int64) {
	input := numberAsInt64(usage["input_tokens"])
	if _, ok := usage["prompt_tokens"]; ok {
		input = numberAsInt64(usage["prompt_tokens"])
	} else if _, ok := usage["input_tokens"]; ok {
		input += numberAsInt64(usage["cache_read_input_tokens"]) + numberAsInt64(usage["cache_creation_input_tokens"])
	}
	return input, max(numberAsInt64(usage["output_tokens"]), numberAsInt64(usage["completion_tokens"]))
}

func decimalCost(value any) *string {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	text := strings.Trim(string(raw), "\"")
	if len(text) > 100 {
		return nil
	}
	number, ok := new(big.Rat).SetString(text)
	if !ok || number.Sign() < 0 {
		return nil
	}
	return &text
}

func (s *Server) finishOpenRouterAttempt(w http.ResponseWriter, r *http.Request, req dispatchRequest, candidate routeCandidate, plan upstreamPlan, response *http.Response, requestErr error, reserved reservation, record AttemptRecord, started time.Time) attemptOutcome {
	record.DurationMS = time.Since(started).Milliseconds()
	if requestErr != nil {
		// A transport failure may occur after a paid request was accepted. Do not
		// automatically duplicate it against another key/provider.
		_ = s.limiter.AdjustTokens(context.WithoutCancel(r.Context()), reserved, 0)
		record.Error = "submission_unknown"
		record.ErrorMessage = "Connection ended before response headers; upstream acceptance is unknown. No automatic replay was made."
		status := 502
		if errors.Is(requestErr, context.DeadlineExceeded) {
			status = 504
		}
		if r.Context().Err() != nil {
			status = 499
		}
		if status != 499 {
			s.writePoolError(w, r, req.PublicMode, status, record.Error, record.ErrorMessage)
		}
		return attemptOutcome{Done: true, Status: status, Record: record, ErrorCode: record.Error, ErrorMessage: record.ErrorMessage}
	}
	defer response.Body.Close()
	record.StatusCode = response.StatusCode
	generation := response.Header.Get("X-Generation-Id")
	if response.StatusCode == 429 {
		body, truncated, _ := boundedBody(response.Body, 1<<20)
		delay := parseRetryAfter(response.Header.Get("Retry-After"))
		if delay <= 0 {
			delay = time.Second
		}
		s.markCredentialFailure(r.Context(), candidate.Credential.ID, 429, delay)
		_ = s.limiter.AdjustTokens(r.Context(), reserved, 0)
		record.Error, record.Retryable = "rate_limit_exceeded", true
		record.ErrorMessage = upstreamErrorMessage(body, candidate.Credential.Secret)
		return attemptOutcome{Status: 429, Record: record, ErrorCode: record.Error, ErrorMessage: record.ErrorMessage, ResponseBody: body, Truncated: truncated}
	}
	if response.StatusCode >= 400 {
		body, truncated, _ := boundedBody(response.Body, 1<<20)
		if response.StatusCode >= 500 && req.PublicMode != messageModeOpenRouter {
			_ = s.limiter.AdjustTokens(r.Context(), reserved, 0)
			record.Error, record.Retryable = "upstream_error", true
			record.ErrorMessage = upstreamErrorMessage(body, candidate.Credential.Secret)
			return attemptOutcome{Status: response.StatusCode, Record: record, ErrorCode: record.Error, ErrorMessage: record.ErrorMessage, ResponseBody: body, Truncated: truncated}
		}
		_ = s.limiter.AdjustTokens(r.Context(), reserved, 0)
		return s.writeAttemptFailure(w, r, req, plan, response, body, truncated, record, candidate.Credential, generation)
	}
	observer := newOpenRouterObserver(strings.Contains(response.Header.Get("Content-Type"), "text/event-stream"), s.cfg.MaxResponseBytes)
	observer.generation = generation
	var source io.Reader = response.Body
	if response.StatusCode/100 == 2 && !observer.stream && (req.Endpoint == "videos" || req.Endpoint == "batches") {
		prefix, readErr := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
		source = io.MultiReader(bytes.NewReader(prefix), response.Body)
		if readErr == nil && len(prefix) <= 1<<20 {
			observer.consumeJSON(prefix)
			s.saveOpenRouterResource(r.Context(), req, candidate, observer)
		}
		if readErr != nil {
			source = io.MultiReader(bytes.NewReader(prefix), &streamReadError{err: readErr})
		}
	}
	// Persist the generation before delivery, so restart/disconnect doesn't lose
	// a known paid generation. No response content is retained in this ledger.
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		s.saveOpenRouterUsage(r.Context(), req, candidate, observer, response.Header, false)
	}
	copyResponseHeaders(w, req.PublicMode, response.Header)
	copyOpenRouterHeaders(w.Header(), response.Header)
	delivery := &responseByteWriter{ResponseWriter: w}
	w.WriteHeader(response.StatusCode)
	capture := &limitedCapture{limit: s.cfg.CaptureBytes}
	source = io.TeeReader(source, observer)
	var evidence *streamEvidenceReader
	if observer.stream {
		evidence = &streamEvidenceReader{source: source, secret: candidate.Credential.Secret}
		source = newPublicErrorStream(evidence)
	}
	err := relaySuccessfulStream(delivery, source, capture)
	observer.finish()
	record.ResponseBytes = delivery.bytesWritten
	input, output := reportedUsageTokens(observer.usage)
	_ = s.limiter.AdjustTokens(context.WithoutCancel(r.Context()), reserved, input+output)
	outcome := attemptOutcome{Done: true, ResponseComplete: err == nil, Status: response.StatusCode, Record: record, ResponseBody: append([]byte(nil), capture.Bytes()...), Truncated: capture.truncated, InputTokens: input, OutputTokens: output, UpstreamRequestID: observer.generation}
	if evidence != nil && evidence.errorCode != "" {
		outcome.Record.Error, outcome.Record.ErrorMessage = evidence.errorCode, evidence.errorMessage
		outcome.ErrorCode, outcome.ErrorMessage = "upstream_stream_error", publicStreamErrorMessage
	}
	if err != nil {
		outcome.ErrorCode = "response_interrupted"
		outcome.ErrorMessage = "Response delivery was interrupted; no replay was made."
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		s.saveOpenRouterUsage(r.Context(), req, candidate, observer, response.Header, err == nil)
		if err == nil && !observer.streamError {
			s.saveOpenRouterResource(r.Context(), req, candidate, observer)
			s.rememberOpenRouterCredential(r.Context(), req, candidate)
			s.markCredentialSuccess(r.Context(), candidate.Credential.ID)
		}
	}
	return outcome
}

func (s *Server) saveOpenRouterUsage(ctx context.Context, req dispatchRequest, candidate routeCandidate, o *openRouterObserver, headers http.Header, delivered bool) {
	if s.db == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var usage []byte
	if len(o.usage) > 0 {
		usage, _ = json.Marshal(o.usage)
	}
	cost := decimalCost(o.usage["cost"])
	details, _ := json.Marshal(map[string]any{"source": "openrouter_reported", "cache_status": headers.Get("X-OpenRouter-Cache-Status"), "cache_source_id": headers.Get("X-OpenRouter-Cache-Source-Id"), "cache_age": headers.Get("X-OpenRouter-Cache-Age"), "cache_ttl": headers.Get("X-OpenRouter-Cache-TTL")})
	settlement := "pending"
	if cost != nil {
		settlement = "reported"
	}
	_, err := s.db.Exec(ctx, `INSERT INTO openrouter_usage(request_id,provider_id,credential_id,model_alias,endpoint,generation_id,usage,details,cost_usd,settlement,delivered) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9::numeric,$10,$11) ON CONFLICT(request_id) DO UPDATE SET generation_id=CASE WHEN EXCLUDED.generation_id<>'' THEN EXCLUDED.generation_id ELSE openrouter_usage.generation_id END,usage=COALESCE(EXCLUDED.usage,openrouter_usage.usage),details=EXCLUDED.details,cost_usd=COALESCE(EXCLUDED.cost_usd,openrouter_usage.cost_usd),settlement=CASE WHEN EXCLUDED.cost_usd IS NOT NULL THEN EXCLUDED.settlement ELSE openrouter_usage.settlement END,delivered=openrouter_usage.delivered OR EXCLUDED.delivered,updated_at=NOW()`, req.RequestID, candidate.Route.Provider.ID, candidate.Credential.ID, req.Alias, req.Endpoint, o.generation, usage, details, cost, settlement, delivered)
	if err != nil {
		s.logger.Warn("OpenRouter usage persistence failed", "request_id", req.RequestID, "error", err)
		return
	}
	if cost != nil {
		s.settleOpenRouterBalance(ctx, req.RequestID)
	}
}

// Row locking and the charged watermark make accounting idempotent across
// concurrent workers and repeated generation reconciliation.
func (s *Server) settleOpenRouterBalance(ctx context.Context, id string) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	var credential, cost, charged string
	if err = tx.QueryRow(ctx, `SELECT credential_id,cost_usd::text,charged_usd::text FROM openrouter_usage WHERE request_id=$1 AND cost_usd IS NOT NULL FOR UPDATE`, id).Scan(&credential, &cost, &charged); err != nil {
		return
	}
	if _, err = tx.Exec(ctx, `UPDATE credentials SET balance_spent_usd=GREATEST(0,balance_spent_usd+($2::numeric-$3::numeric)),updated_at=NOW() WHERE id=$1 AND balance_usd IS NOT NULL`, credential, cost, charged); err != nil {
		return
	}
	if _, err = tx.Exec(ctx, `UPDATE openrouter_usage SET charged_usd=cost_usd WHERE request_id=$1`, id); err != nil {
		return
	}
	_ = tx.Commit(ctx)
}

func (s *Server) reconcileOpenRouterUsage(ctx context.Context) {
	rows, err := s.db.Query(ctx, `SELECT request_id,provider_id,credential_id,generation_id FROM openrouter_usage WHERE settlement='pending' AND generation_id<>'' AND updated_at<NOW()-INTERVAL '30 seconds' AND created_at>NOW()-INTERVAL '24 hours' ORDER BY updated_at LIMIT 20`)
	if err != nil {
		return
	}
	type pending struct{ id, provider, credential, generation string }
	items := []pending{}
	for rows.Next() {
		var p pending
		if rows.Scan(&p.id, &p.provider, &p.credential, &p.generation) == nil {
			items = append(items, p)
		}
	}
	rows.Close()
	for _, p := range items {
		callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		provider, err := scanProvider(s.db.QueryRow(callCtx, `SELECT `+providerColumns+` FROM providers WHERE id=$1 AND enabled=TRUE`, p.provider))
		if err == nil && isOpenRouterProvider(provider) {
			var cipher []byte
			if s.db.QueryRow(callCtx, `SELECT secret_cipher FROM credentials WHERE id=$1 AND provider_id=$2 AND enabled=TRUE`, p.credential, p.provider).Scan(&cipher) == nil {
				secret, e := s.vault.Decrypt(cipher)
				if e == nil {
					request, _ := http.NewRequestWithContext(callCtx, http.MethodGet, strings.TrimRight(provider.BaseURL, "/")+"/generation?id="+url.QueryEscape(p.generation), nil)
					applyProviderHeaders(request, provider, secret)
					client, e := upstreamClient(provider)
					if e == nil {
						response, e := client.Do(request)
						if e == nil {
							body, truncated, e := boundedBody(response.Body, 1<<20)
							_ = response.Body.Close()
							if e == nil && !truncated && response.StatusCode == 200 {
								var envelope struct {
									Data map[string]any `json:"data"`
								}
								decoder := json.NewDecoder(bytes.NewReader(body))
								decoder.UseNumber()
								if decoder.Decode(&envelope) == nil {
									if cost := decimalCost(envelope.Data["total_cost"]); cost != nil {
										// Keep generation metadata, never the prompt or answer, in the ledger.
										_, e = s.db.Exec(callCtx, `UPDATE openrouter_usage SET cost_usd=$2::numeric,settlement='settled',updated_at=NOW() WHERE request_id=$1`, p.id, *cost)
										if e == nil {
											s.settleOpenRouterBalance(callCtx, p.id)
										}
									}
								}
							}
						}
					}
				}
			}
		}
		_, _ = s.db.Exec(callCtx, `UPDATE openrouter_usage SET updated_at=NOW() WHERE request_id=$1 AND settlement='pending'`, p.id)
		cancel()
	}
	_, _ = s.db.Exec(ctx, `UPDATE openrouter_usage SET settlement='unavailable',updated_at=NOW() WHERE settlement='pending' AND created_at<NOW()-INTERVAL '24 hours'`)
}

func (s *Server) openRouterPublicUsage(ctx context.Context, id string) (map[string]any, bool) {
	var native, details []byte
	var cost *string
	var generation, settlement, model, endpoint string
	var delivered bool
	err := s.db.QueryRow(ctx, `SELECT usage,details,cost_usd::text,generation_id,settlement,delivered,model_alias,endpoint FROM openrouter_usage WHERE request_id=$1`, id).Scan(&native, &details, &cost, &generation, &settlement, &delivered, &model, &endpoint)
	if err != nil {
		return nil, false
	}
	var usage any
	var metadata any
	_ = json.Unmarshal(native, &usage)
	_ = json.Unmarshal(details, &metadata)
	return map[string]any{"object": "request.usage", "request_id": id, "model": model, "endpoint": endpoint, "generation_id": generation, "usage": usage, "normalized_usage": normalizeOpenRouterUsage(usage), "usage_source": "openrouter_reported", "cost_usd": cost, "currency": "USD", "settlement": settlement, "delivered": delivered, "cache": metadata}, true
}

func normalizeOpenRouterUsage(value any) map[string]any {
	usage, ok := value.(map[string]any)
	if !ok {
		return map[string]any{"source": "unavailable", "input_tokens": nil, "output_tokens": nil}
	}
	first := func(m map[string]any, keys ...string) any {
		for _, key := range keys {
			if v, ok := m[key]; ok {
				return v
			}
		}
		return nil
	}
	promptDetails, _ := usage["prompt_tokens_details"].(map[string]any)
	if promptDetails == nil {
		promptDetails, _ = usage["input_tokens_details"].(map[string]any)
	}
	outputDetails, _ := usage["completion_tokens_details"].(map[string]any)
	if outputDetails == nil {
		outputDetails, _ = usage["output_tokens_details"].(map[string]any)
	}
	cached := first(usage, "cache_read_input_tokens")
	if cached == nil {
		cached = first(promptDetails, "cached_tokens")
	}
	cacheWrite := first(usage, "cache_creation_input_tokens", "cache_write_tokens")
	if cacheWrite == nil {
		cacheWrite = first(promptDetails, "cache_write_tokens")
	}
	return map[string]any{"source": "reported", "input_tokens": first(usage, "input_tokens", "prompt_tokens"), "output_tokens": first(usage, "output_tokens", "completion_tokens"), "total_tokens": first(usage, "total_tokens"), "cached_input_tokens": cached, "cache_write_tokens": cacheWrite, "cache_write_details": first(usage, "cache_creation"), "reasoning_tokens": first(outputDetails, "reasoning_tokens"), "audio_input_tokens": first(promptDetails, "audio_tokens"), "audio_output_tokens": first(outputDetails, "audio_tokens"), "audio_seconds": first(usage, "audio_seconds", "duration_seconds", "seconds"), "image_count": first(usage, "images", "image_count"), "video_seconds": first(usage, "video_seconds"), "search_units": first(usage, "search_units")}
}
