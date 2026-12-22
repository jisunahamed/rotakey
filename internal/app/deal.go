package app

import (
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/http"
	"net/url"
	"strings"
)

const dealKeyPrefix = "deal_"

// Deal has a dedicated connection pool with no fallback to the primary schema.
// Reuse the gateway migrations, admission and provider handlers without ever
// sharing model rows, credentials, aliases, fallbacks, settings or request logs.
func (s *Server) openDeal(ctx context.Context) (*Server, error) {
	var primary string
	if err := s.db.QueryRow(ctx, "SELECT current_schema()").Scan(&primary); err != nil {
		return nil, err
	}
	schema := primary + "_deal"
	if len(schema) > 63 {
		return nil, errors.New("database schema name too long for Deal")
	}
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := s.db.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+quoted); err != nil {
		return nil, err
	}
	cfg := s.db.Config()
	cfg.ConnConfig.RuntimeParams["search_path"] = quoted
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			pool.Close()
		}
	}()
	if err = runMigrations(ctx, pool); err != nil {
		return nil, err
	}
	// Legacy migrations 005 and 010 check constraint names across schemas.
	// Restore the checks in this schema without changing migration checksums.
	if _, err = pool.Exec(ctx, `
 DO $$ BEGIN
 IF NOT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='providers'::regclass AND conname='providers_api_format_check') THEN
 ALTER TABLE providers ADD CONSTRAINT providers_api_format_check CHECK(api_format IN ('openai','anthropic'));
 END IF;
 IF NOT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='app_settings'::regclass AND conname='app_settings_routing_mode_check') THEN
 ALTER TABLE app_settings ADD CONSTRAINT app_settings_routing_mode_check CHECK(routing_mode IN ('provider','model'));
 END IF;
 IF NOT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='model_routes'::regclass AND conname='model_routes_provider_alias_key') THEN
 ALTER TABLE model_routes ADD CONSTRAINT model_routes_provider_alias_key UNIQUE(provider_id,public_alias);
 END IF;
 END $$;
 CREATE TABLE IF NOT EXISTS deal_prices (
 model_id text PRIMARY KEY REFERENCES model_routes(id) ON DELETE CASCADE,
 input_usd numeric(16,6) NOT NULL CHECK(input_usd>=0),
 output_usd numeric(16,6) NOT NULL CHECK(output_usd>=0),
 request_usd numeric(16,6) NOT NULL CHECK(request_usd>=0),
 CHECK(input_usd+output_usd+request_usd>0)
 );
 CREATE TABLE IF NOT EXISTS deal_price_overrides (
   model_id text PRIMARY KEY REFERENCES model_routes(id) ON DELETE CASCADE
 );
 CREATE TABLE IF NOT EXISTS deal_sync (
   id integer PRIMARY KEY CHECK(id=1),
   source_count integer NOT NULL DEFAULT 0,
   checked_at timestamptz,
   last_attempt_at timestamptz,
   revision bigint NOT NULL DEFAULT 0,
   delivered_revision bigint NOT NULL DEFAULT 0,
   next_attempt_at timestamptz NOT NULL DEFAULT now(),
   last_status integer
 );
 INSERT INTO deal_sync(id) VALUES(1) ON CONFLICT DO NOTHING;`); err != nil {
		return nil, err
	}
	d := &Server{owner: s, db: pool, cfg: s.cfg, redis: s.redis, limiter: s.limiter, vault: s.vault, logger: s.logger, repairWorkers: s.repairWorkers}
	mux := http.NewServeMux()
	d.registerAdminRoutes(mux)
	mux.Handle("GET /api/admin/prices", d.requireAdmin(http.HandlerFunc(d.handleDealPrices)))
	mux.Handle("PUT /api/admin/prices/{id}", d.requireAdmin(http.HandlerFunc(d.handleDealPrices)))
	mux.Handle("DELETE /api/admin/prices/{id}", d.requireAdmin(http.HandlerFunc(d.handleDealPrices)))
	d.registerInferenceRoutes(mux)
	mux.Handle("GET /api/admin/requests/{id}/usage", d.requireAdmin(http.HandlerFunc(d.handleRequestUsage)))
	mux.Handle("GET /v1/deal/catalog", d.requireGatewayKey(http.HandlerFunc(d.handleDealCatalog)))
	mux.Handle("POST /v1/images/generations", d.requireGatewayKey(http.HandlerFunc(d.handleOpenRouterInference)))
	d.handler = d.requestIDMiddleware(d.securityHeaders(d.recoverMiddleware(mux)))
	ok = true
	return d, nil
}

func (s *Server) eligibleRoutes() string {
	if s.owner != nil {
		return routeFilter + " AND m.capability_profile->>'qubax_available' IS DISTINCT FROM 'false' AND EXISTS (SELECT 1 FROM deal_prices dp WHERE dp.model_id=m.id) "
	}
	return routeFilter
}

func (s *Server) requestServer(r *http.Request) *Server {
	if s.deal == nil {
		return s
	}
	if path, ok := strings.CutPrefix(r.URL.Path, "/api/deal/"); ok {
		r.URL.Path = "/api/admin/" + path
		r.URL.RawPath = ""
		return s.deal
	}
	if r.URL.Path == "/v1/deal/catalog" {
		return s.deal
	}
	if strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasPrefix(r.URL.Path, "/alpha/") {
		bearer, key, _ := gatewayKeysFromHeaders(r.Header)
		if strings.HasPrefix(bearer, dealKeyPrefix) || strings.HasPrefix(key, dealKeyPrefix) {
			return s.deal
		}
	}
	return s
}

type dealPrice struct {
	Input   float64 `json:"input_per_million_usd"`
	Output  float64 `json:"output_per_million_usd"`
	Request float64 `json:"request_usd"`
}

func (s *Server) dealPrices(ctx context.Context) (map[string]dealPrice, error) {
	rows, err := s.db.Query(ctx, "SELECT model_id,input_usd::float8,output_usd::float8,request_usd::float8 FROM deal_prices")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	data := map[string]dealPrice{}
	for rows.Next() {
		var id string
		var p dealPrice
		if err = rows.Scan(&id, &p.Input, &p.Output, &p.Request); err != nil {
			return nil, err
		}
		data[id] = p
	}
	return data, rows.Err()
}

func (s *Server) handleDealPrices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == "GET" {
		data, err := s.dealPrices(ctx)
		if err != nil {
			writeError(w, 503, "pricing_unavailable", "Prices unavailable.")
			return
		}
		writeJSON(w, 200, data)
		return
	}
	id := r.PathValue("id")
	if r.Method == "DELETE" {
		tx, err := s.db.Begin(ctx)
		if err != nil {
			writeError(w, 503, "pricing_unavailable", "Could not withdraw price.")
			return
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('deal-qubax-catalog'))"); err != nil {
			writeError(w, 503, "pricing_unavailable", "Could not lock Deal pricing.")
			return
		}

		_, err = tx.Exec(ctx, "INSERT INTO deal_price_overrides SELECT id FROM model_routes WHERE id=$1 ON CONFLICT DO NOTHING", id)
		if err == nil {
			_, err = tx.Exec(ctx, "DELETE FROM deal_prices WHERE model_id=$1", id)
		}
		if err != nil || tx.Commit(ctx) != nil {
			writeError(w, 503, "pricing_unavailable", "Could not withdraw price.")
			return
		}
		s.audit(ctx, adminIDFromContext(ctx), "pricing.withdraw", "model", id, nil)
		w.WriteHeader(204)
		return
	}
	var input struct {
		Buy  dealPrice `json:"buy"`
		Sell dealPrice `json:"sell"`
	}
	if decodeJSON(w, r, 4096, &input) != nil {
		return
	}
	for _, p := range []dealPrice{input.Buy, input.Sell} {
		if p.Input < 0 || p.Output < 0 || p.Request < 0 || p.Input+p.Output+p.Request < 0.000001 || p.Input >= 1e10 || p.Output >= 1e10 || p.Request >= 1e10 {
			writeError(w, 400, "invalid_price", "Enter a positive supplier cost and customer price in USD.")
			return
		}
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeError(w, 503, "pricing_unavailable", "Prices unavailable.")
		return
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('deal-qubax-catalog'))"); err != nil {
		writeError(w, 503, "pricing_unavailable", "Could not lock Deal pricing.")
		return
	}

	b, p := input.Buy, input.Sell
	var updated string
	err = tx.QueryRow(ctx, `UPDATE model_routes SET input_cost_per_million_usd=$2,output_cost_per_million_usd=$3, request_cost_usd=NULLIF($4::numeric,0),updated_at=now() WHERE id=$1 RETURNING id`, id, b.Input, b.Output, b.Request).Scan(&updated)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "not_found", "Unknown Deal route.")
		return
	}
	if err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO deal_prices(model_id,input_usd,output_usd,request_usd) VALUES($1,$2,$3,$4) ON CONFLICT(model_id) DO UPDATE SET input_usd=excluded.input_usd,output_usd=excluded.output_usd,request_usd=excluded.request_usd`, id, p.Input, p.Output, p.Request)
	}
	if err == nil {
		_, err = tx.Exec(ctx, "INSERT INTO deal_price_overrides(model_id) VALUES($1) ON CONFLICT DO NOTHING", id)
	}
	if err != nil || tx.Commit(ctx) != nil {
		writeError(w, 400, "invalid_price", "Could not save pricing. Use up to six decimal places.")
		return
	}
	s.audit(ctx, adminIDFromContext(ctx), "pricing.save", "model", id, map[string]any{"buy": b, "sell": p})
	writeJSON(w, 200, p)
}

func isDealQubaxImage(route routeRuntime, req dispatchRequest) bool {
	if req.PublicMode != messageModeOpenRouter || req.Endpoint != "images/generations" ||
		route.Model.CapabilityProfile["qubax_unit"] != "image" {
		return false
	}
	u, err := url.Parse(route.Provider.BaseURL)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "api.qubax.ai")
}

func addDealModelInfo(info map[string]any, model ModelRoute, price dealPrice) {
	if name := model.CapabilityProfile["display_name"]; name != "" {
		info["display_name"] = name
	}
	if model.CapabilityProfile["qubax_unit"] == "image" {
		info["pricing"] = map[string]any{"unit": "image", "unit_usd": price.Request}
	} else {
		info["pricing"] = price
	}
}
