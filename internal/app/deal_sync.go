package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const dealSyncInterval = time.Hour
const qubaxBase = "https://api.qubax.ai/v1"
const torveCatalogReceiver = "https://api.torveai.com/webhooks/rotakey/catalog"

var qubaxModelID = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._:-]{0,121}$")

type qubaxItem struct {
	ID           string                     `json:"id"`
	Name         string                     `json:"name"`
	Currency     string                     `json:"currency"`
	Modality     string                     `json:"modality"`
	Unit         string                     `json:"media_unit"`
	Ready        *bool                      `json:"is_ready"`
	Context      int64                      `json:"context_length"`
	Output       int64                      `json:"max_output_length"`
	Inputs       []string                   `json:"input_modalities"`
	Outputs      []string                   `json:"output_modalities"`
	Capabilities map[string]json.RawMessage `json:"capabilities"`
	Pricing      *struct {
		Input          float64 `json:"prompt_per_1m"`
		Output         float64 `json:"completion_per_1m"`
		Unit           float64 `json:"sell_per_unit"`
		InputDiscount  float64 `json:"input_discount_pct"`
		OutputDiscount float64 `json:"output_discount_pct"`
		UnitDiscount   float64 `json:"unit_discount_pct"`
	} `json:"pricing_summary"`
}

func (s *Server) qubaxFeed(ctx context.Context, path string) ([]json.RawMessage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qubaxBase+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.businessHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Qubax %s returned HTTP %d", path, resp.StatusCode)
	}
	raw, truncated, err := boundedBody(resp.Body, 8<<20)
	if err != nil || truncated {
		return nil, fmt.Errorf("incomplete Qubax %s response", path)
	}
	var list struct {
		Data []json.RawMessage `json:"data"`
	}
	if err = json.Unmarshal(raw, &list); err != nil || len(list.Data) == 0 {
		return nil, fmt.Errorf("invalid Qubax %s response", path)
	}
	return list.Data, nil
}

type qubaxSyncRow struct {
	ID         string            `json:"id"`
	Key        string            `json:"key"`
	Chat       bool              `json:"chat"`
	Embeddings bool              `json:"embeddings"`
	Profile    map[string]string `json:"profile"`
	Input      float64           `json:"i"`
	Output     float64           `json:"o"`
	Request    float64           `json:"r"`
}

func qubaxSyncModel(raw, market json.RawMessage, observed time.Time) (qubaxSyncRow, error) {
	var m qubaxItem
	if json.Unmarshal(raw, &m) != nil || !qubaxModelID.MatchString(m.ID) || m.Name == "" || m.Currency != "USD" || m.Ready == nil || m.Pricing == nil {
		return qubaxSyncRow{}, fmt.Errorf("invalid Qubax model %q", m.ID)
	}
	var snapshot map[string]json.RawMessage
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return qubaxSyncRow{}, err
	}
	delete(snapshot, "description")
	snapshot["captured_at"], _ = json.Marshal(observed)
	snapshot["source"], _ = json.Marshal(qubaxBase + "/models")
	var marketSummary struct {
		Discount float64 `json:"discount_pct"`
	}
	if market != nil {
		if err := json.Unmarshal(market, &marketSummary); err != nil {
			return qubaxSyncRow{}, fmt.Errorf("invalid market data for %s: %w", m.ID, err)
		}
		snapshot["market"] = market
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return qubaxSyncRow{}, err
	}
	p := m.Pricing
	row := qubaxSyncRow{Key: m.ID, Chat: m.Modality == "TEXT" || m.Modality == "MULTIMODAL", Embeddings: m.Modality == "EMBEDDING" && m.Unit == "1M tokens", Input: p.Input, Output: p.Output}
	image := m.Modality == "IMAGE" && m.Unit == "image"
	if row.Embeddings {
		row.Input, row.Output = p.Unit, 0
	}
	if image {
		row.Input, row.Output, row.Request = 0, 0, p.Unit
	}
	available := *m.Ready && (row.Chat || row.Embeddings || image) &&
		(p.InputDiscount > 0 || p.OutputDiscount > 0 || p.UnitDiscount > 0 || marketSummary.Discount > 0) &&
		row.Input >= 0 && row.Output >= 0 && row.Request >= 0 && row.Input+row.Output+row.Request >= 0.000001
	row.Profile = map[string]string{
		"display_name": m.Name, "qubax_catalog": string(data), "qubax_unit": m.Unit, "qubax_available": "false",
		"model_type": strings.ToLower(m.Modality), "input_modalities": strings.Join(m.Inputs, ","),
		"output_modalities": strings.Join(m.Outputs, ","), "context_window": fmt.Sprint(m.Context),
		"max_output_tokens": fmt.Sprint(m.Output),
	}
	if available {
		row.Profile["qubax_available"] = "true"
	}
	if row.Embeddings {
		row.Profile["model_type"] = "embeddings"
	}
	var levels []string
	if json.Unmarshal(m.Capabilities["reasoningEffortLevels"], &levels) == nil {
		row.Profile["reasoning_levels"] = strings.Join(levels, ",")
	}
	for key, source := range map[string]string{"images": "vision", "thinking": "reasoning", "tools": "tools", "parallel_tool_calls": "parallelTools", "streaming": "streaming", "structured_outputs": "structuredOutput", "json_output": "jsonSchema", "web_search": "webSearch", "audio_output": "audioOutput"} {
		var value *bool
		if json.Unmarshal(m.Capabilities[source], &value) == nil && value != nil {
			row.Profile[key] = "unsupported"
			if *value {
				row.Profile[key] = "supported"
			}
		}
	}
	return row, nil
}

func (s *Server) syncDealQubax(ctx context.Context) error {
	var provider string
	if err := s.deal.db.QueryRow(ctx, "SELECT id FROM providers WHERE rtrim(base_url,'/')=$1 ORDER BY id LIMIT 1", qubaxBase).Scan(&provider); err != nil {
		return err
	}
	var due bool
	if err := s.deal.db.QueryRow(ctx, "SELECT last_attempt_at IS NULL OR last_attempt_at <= now()-($1 * interval '1 second') FROM deal_sync WHERE id=1", int64(dealSyncInterval/time.Second)).Scan(&due); err != nil || !due {
		return err
	}
	release, err := s.lockCatalogJob(ctx, "deal:qubax:refresh", 4*time.Minute)
	if err != nil || release == nil {
		return err
	}
	defer release()
	claim, err := s.deal.db.Exec(ctx, "UPDATE deal_sync SET last_attempt_at=now() WHERE id=1 AND (last_attempt_at IS NULL OR last_attempt_at <= now()-($1 * interval '1 second'))", int64(dealSyncInterval/time.Second))
	if err != nil || claim.RowsAffected() != 1 {
		return err
	}
	models, err := s.qubaxFeed(ctx, "/models")
	if err != nil {
		return err
	}
	market, err := s.qubaxFeed(ctx, "/market/models")
	if err != nil {
		return err
	}
	byID := map[string]json.RawMessage{}
	for _, raw := range market {
		var item struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &item) != nil || item.ID == "" || byID[item.ID] != nil {
			return fmt.Errorf("invalid Qubax market row")
		}
		byID[item.ID] = raw
	}
	seen := map[string]bool{}
	rows := make([]qubaxSyncRow, 0, len(models))
	now := time.Now().UTC()
	for _, raw := range models {
		var item struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &item) != nil || seen[item.ID] {
			return fmt.Errorf("duplicate or invalid Qubax model")
		}
		seen[item.ID] = true
		row, err := qubaxSyncModel(raw, byID[item.ID], now)
		if err != nil {
			return err
		}
		row.ID, err = newID("mdl")
		if err != nil {
			return err
		}
		rows = append(rows, row)
	}
	tx, err := s.deal.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('deal-qubax-catalog'))"); err != nil {
		return err
	}

	var previous int
	if err = tx.QueryRow(ctx, "SELECT source_count FROM deal_sync WHERE id=1 FOR UPDATE").Scan(&previous); err != nil {
		return err
	}
	if previous == 0 {
		previous = 523
	}
	if len(rows)*10 < previous*8 || len(byID)*10 < len(rows)*8 {
		return fmt.Errorf("Qubax returned a partial catalog (%d models, %d market records)", len(rows), len(byID))
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `CREATE TEMP TABLE deal_qubax_stage (id text,key text,chat bool,embeddings bool,profile jsonb,i numeric,o numeric,r numeric) ON COMMIT DROP`); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO deal_qubax_stage SELECT * FROM jsonb_populate_recordset(NULL::deal_qubax_stage,$1::jsonb)`, encoded); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `
 INSERT INTO model_routes(id, provider_id, public_alias, upstream_model, supports_chat, supports_messages, supports_embeddings, capability_status, capability_profile, capabilities_checked_at, input_cost_per_million_usd, output_cost_per_million_usd, request_cost_usd)
 SELECT q.id,$1,'deal/'||q.key,q.key,q.chat,q.chat,q.embeddings,'catalog_verified',q.profile,$2,GREATEST(i,0),GREATEST(o,0),NULLIF(GREATEST(r,0),0)
 FROM deal_qubax_stage q WHERE q.profile->>'qubax_available'='true' OR EXISTS(SELECT 1 FROM model_routes m WHERE m.provider_id=$1 AND m.public_alias='deal/'||q.key)
 ON CONFLICT(provider_id,public_alias) DO UPDATE SET capability_profile=model_routes.capability_profile||excluded.capability_profile,
 supports_chat=excluded.supports_chat,supports_messages=excluded.supports_messages,supports_embeddings=excluded.supports_embeddings,
 capability_status=CASE WHEN model_routes.capability_status='probe_verified' THEN 'probe_verified' ELSE 'catalog_verified' END,
 capabilities_checked_at=$2,updated_at=$2,input_cost_per_million_usd=excluded.input_cost_per_million_usd,
 output_cost_per_million_usd=excluded.output_cost_per_million_usd,request_cost_usd=excluded.request_cost_usd
 WHERE model_routes.upstream_model=excluded.upstream_model
 `, provider, now); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE model_routes m SET capability_profile=jsonb_set(capability_profile,'{qubax_available}','"false"'),updated_at=$2 WHERE provider_id=$1 AND capability_profile ? 'qubax_catalog' AND capability_profile->>'qubax_available' IS DISTINCT FROM 'false' AND NOT EXISTS(SELECT 1 FROM deal_qubax_stage q WHERE q.key=m.upstream_model AND m.public_alias='deal/'||q.key)`, provider, now); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `
 INSERT INTO deal_prices(model_id,input_usd,output_usd,request_usd)
 SELECT m.id,q.i,q.o,q.r FROM deal_qubax_stage q JOIN model_routes m ON m.provider_id=$1 AND m.public_alias='deal/'||q.key AND m.upstream_model=q.key
 WHERE q.profile->>'qubax_available'='true' AND round(q.i,6)+round(q.o,6)+round(q.r,6)>0
 AND NOT EXISTS(SELECT 1 FROM deal_price_overrides x WHERE x.model_id=m.id)
 ON CONFLICT(model_id) DO UPDATE SET input_usd=excluded.input_usd,output_usd=excluded.output_usd,request_usd=excluded.request_usd
 `, provider); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE deal_sync SET checked_at=$1,source_count=$2,revision=revision+1,next_attempt_at=now() WHERE id=1", now, len(rows)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Server) dealSyncLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		work, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if err := s.syncDealQubax(work); err != nil {
			s.logger.Warn("Deal catalog sync failed", "error", err)
		}
		s.deliverDealCatalog(work)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) deliverDealCatalog(ctx context.Context) {
	var delivery catalogWebhookDelivery
	err := s.db.QueryRow(ctx, "SELECT business_id,config_id,destination,secret_cipher FROM business_catalog_webhooks WHERE destination=$1 ORDER BY business_id LIMIT 1", torveCatalogReceiver).Scan(&delivery.business, &delivery.id, &delivery.destination, &delivery.secret)
	if err != nil {
		return
	}
	var revision int64
	var checked time.Time
	if err = s.deal.db.QueryRow(ctx, `UPDATE deal_sync SET next_attempt_at=now()+interval '5 minutes'
 WHERE id=1 AND revision>delivered_revision AND next_attempt_at<=now()
 RETURNING revision,checked_at`).Scan(&revision, &checked); err != nil {
		return
	}
	eventID := fmt.Sprintf("%s:deal:%d:%d", delivery.business, revision, checked.UnixNano())
	body := encodeBusinessJSON(map[string]any{
		"type": "catalog.updated", "scope": "deal", "event_id": eventID, "business_id": delivery.business,
		"revision": fmt.Sprint(revision), "checked_at": checked, "catalog_path": "/v1/deal/catalog",
	})
	status, accepted := s.sendSignedCatalogEvent(ctx, delivery, eventID, body, true)
	if accepted {
		_, _ = s.deal.db.Exec(ctx, "UPDATE deal_sync SET delivered_revision=GREATEST(delivered_revision,$1),last_status=$2 WHERE id=1", revision, status)
	} else {
		_, _ = s.deal.db.Exec(ctx, "UPDATE deal_sync SET last_status=NULLIF($1,0) WHERE id=1", status)
	}
	s.audit(ctx, "", "catalog.webhook", "catalog", "qubax", map[string]any{"revision": revision, "http_status": status, "acknowledged": accepted})
}
