package app

import (
	"encoding/json"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type partnerModelPricing struct {
	Currency string               `json:"currency"`
	Source   string               `json:"source"`
	Status   string               `json:"status"`
	Rates    []partnerPricingRate `json:"rates"`
}

type partnerPricingRate struct {
	Billable string          `json:"billable"`
	Unit     string          `json:"unit"`
	CostUSD  string          `json:"cost_usd"`
	Provider string          `json:"provider,omitempty"`
	Terms    json.RawMessage `json:"terms,omitempty"`
}

var partnerPriceDecimal = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]{1,2})?$`)

func partnerPriceAmount(raw json.RawMessage) string {
	value := strings.Trim(string(raw), `"`)
	if len(value) > 100 || !partnerPriceDecimal.MatchString(value) {
		return ""
	}
	return value
}

func buildPartnerModelPricing(card partnerModelCard) *partnerModelPricing {
	price := &partnerModelPricing{Currency: "USD", Source: "model_catalog", Rates: []partnerPricingRate{}}
	if rates := partnerImageRates(card.SpecializedCatalogs["image_endpoints"]); len(rates) != 0 {
		price.Source, price.Rates = "image_endpoints", rates
	} else if rates := partnerVideoRates(card.SpecializedCatalogs["video"]); len(rates) != 0 {
		price.Source, price.Rates = "video_catalog", rates
	} else {
		published := card.Pricing
		for _, key := range []string{"rerank", "embeddings", "decisions"} {
			var dedicated struct{ Pricing json.RawMessage }
			if json.Unmarshal(card.SpecializedCatalogs[key], &dedicated) == nil && len(partnerLegacyRates(card, dedicated.Pricing, "")) > 0 {
				price.Source, published = key+"_catalog", dedicated.Pricing
				break
			}
		}
		price.Rates = partnerLegacyRates(card, published, "")
		if !hasPositivePartnerRate(price.Rates) {
			var providerDetails struct {
				Data struct {
					Endpoints []struct {
						Tag     string          `json:"tag"`
						Name    string          `json:"provider_name"`
						Pricing json.RawMessage `json:"pricing"`
					}
				}
			}
			_ = json.Unmarshal(card.ProviderDetails, &providerDetails)
			var rates []partnerPricingRate
			for _, endpoint := range providerDetails.Data.Endpoints {
				rates = append(rates, partnerLegacyRates(card, endpoint.Pricing, valueOr(endpoint.Tag, endpoint.Name))...)
			}
			if hasPositivePartnerRate(rates) {
				price.Source, price.Rates = "provider_endpoints", rates
			}
		}
	}
	price.Status = "unavailable"
	if len(price.Rates) > 0 {
		price.Status = "no_positive_rate_published"
	}
	if hasPositivePartnerRate(price.Rates) {
		price.Status = "published"
	}
	return price
}

func hasPositivePartnerRate(rates []partnerPricingRate) bool {
	return slices.ContainsFunc(rates, func(rate partnerPricingRate) bool {
		amount, ok := new(big.Rat).SetString(rate.CostUSD)
		return ok && amount.Sign() > 0
	})
}

func partnerLegacyRates(card partnerModelCard, raw json.RawMessage, provider string) []partnerPricingRate {
	rates := []partnerPricingRate{}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		if field == "discount" {
			continue
		}
		if amount := partnerPriceAmount(fields[field]); amount != "" {
			rates = append(rates, partnerPricingRate{
				Billable: field, Unit: partnerLegacyPriceUnit(card, field), CostUSD: amount, Provider: provider,
			})
		}
	}
	return rates
}

func partnerLegacyPriceUnit(card partnerModelCard, field string) string {
	switch field {
	case "prompt", "completion":
		// Legacy audio catalog prices mix character, duration and token rates.
		if slices.Contains(card.Output, "speech") || slices.Contains(card.Output, "transcription") || slices.Contains(card.Output, "video") {
			return "unspecified"
		}
		return "token"
	case "image":
		return "image"
	case "image_token", "internal_reasoning", "input_cache_read", "input_cache_write", "input_cache_write_1h":
		return "token"
	case "request":
		return "request"
	case "web_search":
		return "search"
	default:
		return "unspecified"
	}
}

func partnerImageRates(raw json.RawMessage) []partnerPricingRate {
	var payload struct {
		Endpoints []struct {
			Name    string            `json:"provider_name"`
			Tag     string            `json:"provider_tag"`
			Pricing []json.RawMessage `json:"pricing"`
		}
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	var rates []partnerPricingRate
	for _, endpoint := range payload.Endpoints {
		for _, item := range endpoint.Pricing {
			var fields map[string]json.RawMessage
			if json.Unmarshal(item, &fields) != nil {
				continue
			}
			var billable, unit string
			_ = json.Unmarshal(fields["billable"], &billable)
			_ = json.Unmarshal(fields["unit"], &unit)
			if amount := partnerPriceAmount(fields["cost_usd"]); amount != "" && billable != "" && unit != "" {
				delete(fields, "billable")
				delete(fields, "unit")
				delete(fields, "cost_usd")
				rate := partnerPricingRate{Billable: billable, Unit: unit, CostUSD: amount, Provider: valueOr(endpoint.Tag, endpoint.Name)}
				if len(fields) > 0 {
					rate.Terms = encodeBusinessJSON(fields)
				}
				rates = append(rates, rate)
			}
		}
	}
	return rates
}

func partnerVideoRates(raw json.RawMessage) []partnerPricingRate {
	var payload struct {
		SKUs map[string]json.RawMessage `json:"pricing_skus"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	var rates []partnerPricingRate
	for _, sku := range slices.Sorted(maps.Keys(payload.SKUs)) {
		amount := partnerPriceAmount(payload.SKUs[sku])
		if amount == "" {
			continue
		}
		unit := "unspecified"
		switch {
		case strings.HasPrefix(sku, "video_tokens"):
			unit = "video_token"
		case strings.HasPrefix(sku, "cents_per_megapixel_second"):
			unit = "megapixel_second"
		case strings.HasPrefix(sku, "cents_per_image_input"), strings.HasPrefix(sku, "reference_images"), strings.HasPrefix(sku, "reference_input_images"):
			unit = "image"
		case strings.HasPrefix(sku, "minimum_cents_per_generation"):
			unit = "generation"
		case strings.HasPrefix(sku, "cents_per_second"), strings.HasPrefix(sku, "cents_per_video_output_second"), strings.Contains(sku, "duration_seconds"):
			unit = "second"
		}
		if strings.HasPrefix(sku, "cents_per_") || strings.HasPrefix(sku, "minimum_cents_") {
			amount = partnerCentsToUSD(amount)
		}
		rates = append(rates, partnerPricingRate{Billable: sku, Unit: unit, CostUSD: amount})
	}
	return rates
}

func partnerCentsToUSD(amount string) string {
	mantissa, exponent, _ := strings.Cut(strings.ToLower(amount), "e")
	shift, _ := strconv.Atoi(exponent)
	_, fraction, _ := strings.Cut(mantissa, ".")
	value, _ := new(big.Rat).SetString(amount)
	value.Quo(value, big.NewRat(100, 1))
	return value.FloatString(max(0, len(fraction)+2-shift))
}
