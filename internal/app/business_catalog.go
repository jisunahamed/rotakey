package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	partnerCatalogKey      = "business:public-model-catalog:v1"
	partnerCatalogInterval = 6 * time.Hour
	partnerCatalogSchema   = 3
	partnerCatalogRetry    = 15 * time.Minute
)

type partnerModelCard struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Description    string          `json:"description"`
	Context        *int            `json:"context_length"`
	MaxOutput      *int            `json:"max_output_tokens"`
	Input          []string        `json:"input_modalities"`
	Output         []string        `json:"output_modalities"`
	Tools          *bool           `json:"tool_calling"`
	Vision         *bool           `json:"vision_input"`
	Pricing        json.RawMessage `json:"pricing"`
	Parameters     json.RawMessage `json:"supported_parameters"`
	Endpoints      json.RawMessage `json:"endpoints"`
	InferencePaths []string        `json:"inference_endpoints"`
	ModelType      string          `json:"model_type,omitempty"`
	Voices         json.RawMessage `json:"supported_voices"`
	Limits         json.RawMessage `json:"per_request_limits"`
	Tasks          []string        `json:"modality_pairs"`
	Metadata       json.RawMessage `json:"upstream_metadata"`
}

type partnerCatalog struct {
	SchemaVersion     int                   `json:"schema_version"`
	Data              []partnerModelCard    `json:"data"`
	Revision          string                `json:"revision"`
	PreviousRevision  string                `json:"previous_revision,omitempty"`
	CheckedAt         *time.Time            `json:"checked_at"`
	ChangedAt         *time.Time            `json:"changed_at"`
	AttemptedAt       *time.Time            `json:"attempted_at"`
	LastRefreshFailed bool                  `json:"last_refresh_failed"`
	Changes           partnerCatalogChanges `json:"changes"`
}

type partnerCatalogChanges struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Updated []string `json:"updated"`
}

func catalogBool(v bool) *bool { return &v }
func positiveCatalogInt(v int) *int {
	if v > 0 {
		return &v
	}
	return nil
}

func decodePartnerCatalog(body []byte) ([]partnerModelCard, error) {
	var envelope struct{ Data []json.RawMessage }
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	if len(envelope.Data) == 0 {
		return nil, errors.New("upstream model catalog is empty")
	}
	cards := make([]partnerModelCard, 0, len(envelope.Data))
	seen := map[string]bool{}
	for _, raw := range envelope.Data {
		var model openRouterModel
		var extra struct {
			Description string
			Endpoints   json.RawMessage
			Voices      json.RawMessage `json:"supported_voices"`
			Limits      json.RawMessage `json:"per_request_limits"`
		}
		if json.Unmarshal(raw, &model) != nil || json.Unmarshal(raw, &extra) != nil || model.ID == "" {
			return nil, errors.New("upstream model catalog contains an invalid model")
		}
		if seen[model.ID] {
			continue
		}
		seen[model.ID] = true
		card := partnerModelCard{ID: model.ID, Name: valueOr(model.Name, model.ID), Description: extra.Description,
			Context: positiveCatalogInt(model.ContextLength), MaxOutput: positiveCatalogInt(model.TopProvider.MaxCompletionTokens), Input: model.Architecture.Input, Output: model.Architecture.Output,
			Pricing: canonicalCatalogJSON(model.Pricing), Parameters: canonicalCatalogJSON(model.Supported), Endpoints: canonicalCatalogJSON(extra.Endpoints),
			Voices: canonicalCatalogJSON(extra.Voices), Limits: canonicalCatalogJSON(extra.Limits),
			InferencePaths: openRouterInferencePaths(model.Endpoints), Tasks: catalogModalityPairs(model.Architecture.Input, model.Architecture.Output), Metadata: canonicalCatalogJSON(raw)}
		if len(model.Architecture.Output) > 0 {
			card.ModelType = openRouterModelType(model.Architecture.Output)
		}
		if card.Context == nil {
			card.Context = positiveCatalogInt(model.TopProvider.ContextLength)
		}
		if card.Input != nil {
			card.Vision = catalogBool(slices.Contains(card.Input, "image"))
		}
		if len(model.Supported) > 0 && string(model.Supported) != "null" {
			var names []string
			var shapes map[string]json.RawMessage
			if json.Unmarshal(model.Supported, &names) == nil {
				card.Tools = catalogBool(slices.Contains(names, "tools"))
			} else if json.Unmarshal(model.Supported, &shapes) == nil {
				_, ok := shapes["tools"]
				card.Tools = catalogBool(ok)
			}
		}
		cards = append(cards, card)
	}
	slices.SortFunc(cards, func(a, b partnerModelCard) int { return strings.Compare(a.ID, b.ID) })
	return cards, nil
}

// Catalog modalities describe possible input/output combinations, not a
// guarantee that every provider endpoint serves every combination.
func catalogModalityPairs(input, output []string) []string {
	pairs := []string{}
	for _, from := range input {
		for _, to := range output {
			pairs = appendUniqueStrings(pairs, from+"_to_"+to)
		}
	}
	return pairs
}

func canonicalCatalogJSON(raw json.RawMessage) json.RawMessage {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return nil
	}
	return encodeBusinessJSON(value)
}

func updatePartnerCatalog(old partnerCatalog, cards []partnerModelCard, now time.Time) partnerCatalog {
	digest := sha256.Sum256(encodeBusinessJSON(cards))
	revision := hex.EncodeToString(digest[:])
	old.CheckedAt, old.AttemptedAt = &now, &now
	old.SchemaVersion = partnerCatalogSchema
	old.LastRefreshFailed = false
	if old.Revision == revision {
		return old
	}
	prior := map[string][]byte{}
	for _, card := range old.Data {
		prior[card.ID] = encodeBusinessJSON(card)
	}
	changes := partnerCatalogChanges{Added: []string{}, Removed: []string{}, Updated: []string{}}
	for _, card := range cards {
		value, ok := prior[card.ID]
		if !ok {
			changes.Added = append(changes.Added, card.ID)
		} else if !bytes.Equal(value, encodeBusinessJSON(card)) {
			changes.Updated = append(changes.Updated, card.ID)
		}
		delete(prior, card.ID)
	}
	for id := range prior {
		changes.Removed = append(changes.Removed, id)
	}
	slices.Sort(changes.Removed)
	old.Data, old.PreviousRevision, old.Revision, old.ChangedAt, old.Changes = cards, old.Revision, revision, &now, changes
	return old
}

func (s *Server) loadPartnerCatalog(ctx context.Context) (partnerCatalog, error) {
	var catalog partnerCatalog
	raw, err := s.redis.Get(ctx, partnerCatalogKey).Bytes()
	if errors.Is(err, redis.Nil) {
		return catalog, nil
	}
	if err != nil {
		return catalog, err
	}
	return catalog, json.Unmarshal(raw, &catalog)
}

func partnerRefreshDue(catalog partnerCatalog, now time.Time) bool {
	if catalog.SchemaVersion == partnerCatalogSchema && catalog.CheckedAt != nil && now.Sub(*catalog.CheckedAt) < partnerCatalogInterval {
		return false
	}
	if catalog.SchemaVersion != partnerCatalogSchema && !catalog.LastRefreshFailed {
		return true
	}
	return catalog.AttemptedAt == nil || now.Sub(*catalog.AttemptedAt) >= partnerCatalogRetry
}

func (s *Server) refreshPartnerCatalog(ctx context.Context, catalog partnerCatalog) (partnerCatalog, error) {
	now := time.Now().UTC()
	if !partnerRefreshDue(catalog, now) {
		return catalog, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	locked, err := s.redis.SetNX(ctx, partnerCatalogKey+":refresh", true, 30*time.Second).Result()
	if err != nil || !locked {
		return catalog, err
	}
	// Recheck after acquiring the lock to avoid refreshing a recently completed snapshot.
	latest, err := s.loadPartnerCatalog(ctx)
	if err != nil {
		return catalog, err
	}
	if !partnerRefreshDue(latest, now) {
		return latest, nil
	}
	cards, err := s.fetchPartnerCatalog(ctx)
	if err != nil {
		latest.AttemptedAt = &now
		latest.LastRefreshFailed = true
		s.logger.Warn("business model catalog refresh failed", "error", err)
	} else {
		latest = updatePartnerCatalog(latest, cards, now)
	}
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer stop()
	if saveErr := s.redis.Set(saveCtx, partnerCatalogKey, encodeBusinessJSON(latest), 0).Err(); saveErr != nil {
		return catalog, saveErr
	}
	return latest, err
}

func (s *Server) fetchPartnerCatalog(ctx context.Context) ([]partnerModelCard, error) {
	req, err := businessUpstream(ctx, "GET", "/v1/models", url.Values{"output_modalities": {"all"}}, nil, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Del("Authorization")
	res, err := s.businessHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("OpenRouter catalog returned HTTP %d", res.StatusCode)
	}
	raw, truncated, err := boundedBody(res.Body, 16<<20)
	if err != nil || truncated {
		return nil, errors.New("OpenRouter catalog response could not be read")
	}
	return decodePartnerCatalog(raw)
}

func (s *Server) partnerCatalogLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		var used bool
		if s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM businesses)").Scan(&used) == nil && used {
			if current, err := s.loadPartnerCatalog(ctx); err == nil {
				_, _ = s.refreshPartnerCatalog(ctx, current)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) servePartnerCatalog(w http.ResponseWriter, r *http.Request, summary bool) {
	w.Header().Set("Cache-Control", "no-store")
	catalog, err := s.loadPartnerCatalog(r.Context())
	if err != nil {
		businessDBError(w)
		return
	}
	if catalog.Revision == "" && partnerRefreshDue(catalog, time.Now()) {
		catalog, _ = s.refreshPartnerCatalog(r.Context(), catalog)
	}
	if catalog.Revision == "" {
		w.Header().Set("Retry-After", "30")
		writeError(w, 503, "catalog_unavailable", "The model catalog has no successful snapshot yet.")
		return
	}
	now := time.Now().UTC()
	response := map[string]any{
		"source": "openrouter_public_catalog", "availability_scope": "discovery_only", "currency": "USD",
		"model_count": len(catalog.Data), "revision": catalog.Revision, "previous_revision": catalog.PreviousRevision,
		"checked_at": catalog.CheckedAt, "changed_at": catalog.ChangedAt, "attempted_at": catalog.AttemptedAt,
		"last_refresh_failed": catalog.LastRefreshFailed, "stale": catalog.SchemaVersion != partnerCatalogSchema || catalog.CheckedAt == nil || now.Sub(*catalog.CheckedAt) >= partnerCatalogInterval,
		"schema_version": catalog.SchemaVersion, "refresh_interval_hours": int(partnerCatalogInterval / time.Hour),
		"changes": catalog.Changes,
	}
	if catalog.CheckedAt != nil {
		response["next_check_at"] = catalog.CheckedAt.Add(partnerCatalogInterval)
	}
	if catalog.LastRefreshFailed && catalog.AttemptedAt != nil {
		response["next_check_at"] = catalog.AttemptedAt.Add(partnerCatalogRetry)
	}
	if !summary {
		response["data"] = catalog.Data
	}
	writeJSON(w, 200, response)
}
