package app

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"time"
)

type dealCatalogSource struct {
	Market *struct {
		Price     *float64 `json:"price"`
		Input     *float64 `json:"input_per_1m"`
		Output    *float64 `json:"output_per_1m"`
		Unit      *string  `json:"unit"`
		Change    *float64 `json:"change_24h_pct"`
		Discount  *float64 `json:"discount_pct"`
		Benchmark *float64 `json:"benchmark"`
	} `json:"market"`
	CapturedAt           string          `json:"captured_at"`
	Capabilities         json.RawMessage `json:"capabilities"`
	SupportedParameters  []string        `json:"supported_parameters"`
	SamplingParameters   []string        `json:"supported_sampling_parameters"`
	SupportedFeatures    []string        `json:"supported_features"`
	PerRequestLimits     json.RawMessage `json:"per_request_limits"`
	InputModalities      []string        `json:"input_modalities"`
	OutputModalities     []string        `json:"output_modalities"`
	DiscountedCapacity   *float64        `json:"discounted_liquidity_usd"`
	DiscountedOfferCount *int            `json:"discounted_offer_count"`
	ReleaseDate          string          `json:"releaseDate"`
	Availability7d       *float64        `json:"availability_7d"`
	Pricing              struct {
		InputBenchmark  *float64 `json:"benchmark_prompt_per_1m"`
		OutputBenchmark *float64 `json:"benchmark_completion_per_1m"`
		UnitBenchmark   *float64 `json:"benchmark_per_unit"`
		InputDiscount   *float64 `json:"input_discount_pct"`
		OutputDiscount  *float64 `json:"output_discount_pct"`
		UnitDiscount    *float64 `json:"unit_discount_pct"`
	} `json:"pricing_summary"`
}

func dealCustomerDiscount(rate float64, benchmark *float64) any {
	if benchmark == nil || *benchmark <= 0 {
		return nil
	}
	return math.Round((1 - rate / *benchmark)*10000) / 100
}

func dealCatalogModel(route routeRuntime, price dealPrice) map[string]any {
	model := route.Model
	profile := model.CapabilityProfile
	capabilities := capabilityEnvelope(model.PublicAlias, []routeRuntime{route})
	info := map[string]any{
		"id": model.PublicAlias, "display_name": model.PublicAlias,
		"type": publicModelMetadata(model)["type"], "currency": "USD",
		"context_window":            positiveCapability(profile["context_window"]),
		"max_output_tokens":         positiveCapability(profile["max_output_tokens"]),
		"default_max_output_tokens": model.DefaultMaxOutputTokens,
		"features":                  capabilities["features"], "endpoints": capabilities["endpoints"],
		"reasoning_effort_levels": capabilities["reasoning_effort_levels"],
		"updated_at":              model.UpdatedAt.UTC(),
	}
	addDealModelInfo(info, model, price)
	var source dealCatalogSource
	if json.Unmarshal([]byte(profile["qubax_catalog"]), &source) == nil {
		info["catalog_observed_at"] = source.CapturedAt
		if source.Market != nil {
			info["market"] = source.Market
		}
		info["source_capabilities"] = source.Capabilities
		info["supported_parameters"] = source.SupportedParameters
		info["supported_sampling_parameters"] = source.SamplingParameters
		info["supported_features"] = source.SupportedFeatures
		info["per_request_limits"] = source.PerRequestLimits
		info["release_date"] = source.ReleaseDate
		info["availability_7d_pct"] = source.Availability7d
		info["discounted_capacity_usd"] = source.DiscountedCapacity
		info["discounted_offer_count"] = source.DiscountedOfferCount
		info["input_modalities"] = source.InputModalities
		info["output_modalities"] = source.OutputModalities
		if profile["qubax_unit"] == "image" {
			info["benchmark_pricing"] = map[string]any{"unit": "image", "unit_usd": source.Pricing.UnitBenchmark}
			info["source_discount_pct"] = map[string]any{"unit": source.Pricing.UnitDiscount}
			info["customer_discount_pct"] = map[string]any{"unit": dealCustomerDiscount(price.Request, source.Pricing.UnitBenchmark)}
		} else {
			inputBenchmark, inputDiscount := source.Pricing.InputBenchmark, source.Pricing.InputDiscount
			if profile["qubax_unit"] == "1M tokens" {
				inputBenchmark, inputDiscount = source.Pricing.UnitBenchmark, source.Pricing.UnitDiscount
			}
			info["benchmark_pricing"] = map[string]any{"input_per_million_usd": inputBenchmark, "output_per_million_usd": source.Pricing.OutputBenchmark}
			info["source_discount_pct"] = map[string]any{"input": inputDiscount, "output": source.Pricing.OutputDiscount}
			info["customer_discount_pct"] = map[string]any{"input": dealCustomerDiscount(price.Input, inputBenchmark), "output": dealCustomerDiscount(price.Output, source.Pricing.OutputBenchmark)}
		}
	} else {
		for _, key := range []string{"input_modalities", "output_modalities"} {
			if value := profile[key]; value != "" {
				info[key] = strings.Split(value, ",")
			}
		}
	}
	return info
}

func (s *Server) handleDealCatalog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "private, no-store")
	prices, err := s.dealPrices(ctx)
	if err != nil {
		writeError(w, 503, "catalog_unavailable", "Deal catalog is unavailable.")
		return
	}
	rows, err := s.db.Query(ctx, "SELECT "+routeColumns+" FROM model_routes m JOIN providers p ON p.id=m.provider_id WHERE "+s.eligibleRoutes()+" ORDER BY m.public_alias,m.created_at,m.id")
	if err != nil {
		writeError(w, 503, "catalog_unavailable", "Deal catalog is unavailable.")
		return
	}
	defer rows.Close()
	routes := []routeRuntime{}
	counts := map[string]int{}
	for rows.Next() {
		route, err := scanRoute(rows)
		if err != nil {
			writeError(w, 503, "catalog_unavailable", "Deal catalog is unavailable.")
			return
		}
		routes = append(routes, route)
		counts[route.Model.PublicAlias]++
	}
	if rows.Err() != nil {
		writeError(w, 503, "catalog_unavailable", "Deal catalog is unavailable.")
		return
	}
	rows.Close()
	data := []map[string]any{}
	seen := map[string]bool{}
	for _, route := range routes {
		alias := route.Model.PublicAlias
		if seen[alias] {
			continue
		}
		seen[alias] = true
		if counts[alias] > 1 {
			route, err = s.loadRoute(ctx, alias)
			if err != nil {
				writeError(w, 503, "catalog_unavailable", "Deal catalog is unavailable.")
				return
			}
		}
		price, ok := prices[route.Model.ID]
		if !ok {
			writeError(w, 503, "catalog_unavailable", "Deal catalog changed. Retry shortly.")
			return
		}
		data = append(data, dealCatalogModel(route, price))
	}
	var revision int64
	var checked *time.Time
	if err := s.db.QueryRow(ctx, "SELECT revision,checked_at FROM deal_sync WHERE id=1").Scan(&revision, &checked); err != nil {
		writeError(w, 503, "catalog_unavailable", "Deal catalog is unavailable.")
		return
	}
	writeJSON(w, 200, map[string]any{"object": "list", "schema_version": 1, "generated_at": time.Now().UTC(), "count": len(data), "data": data, "revision": revision, "checked_at": checked})
}
