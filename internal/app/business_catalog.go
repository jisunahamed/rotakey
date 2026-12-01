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

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

const (
	partnerCatalogKey      = "business:public-model-catalog:v1"
	partnerCatalogInterval = 6 * time.Hour
	partnerCatalogSchema   = 5
	partnerCatalogRetry    = 15 * time.Minute
)

type partnerModelCard struct {
	ID                  string                     `json:"id"`
	Name                string                     `json:"name"`
	Description         string                     `json:"description"`
	Context             *int                       `json:"context_length"`
	MaxOutput           *int                       `json:"max_output_tokens"`
	Input               []string                   `json:"input_modalities"`
	Output              []string                   `json:"output_modalities"`
	Tools               *bool                      `json:"tool_calling"`
	Vision              *bool                      `json:"vision_input"`
	Pricing             json.RawMessage            `json:"pricing"`
	Parameters          json.RawMessage            `json:"supported_parameters"`
	Endpoints           json.RawMessage            `json:"endpoints"`
	InferencePaths      []string                   `json:"inference_endpoints"`
	ModelType           string                     `json:"model_type,omitempty"`
	Voices              json.RawMessage            `json:"supported_voices"`
	Limits              json.RawMessage            `json:"per_request_limits"`
	Tasks               []string                   `json:"modality_pairs"`
	Metadata            json.RawMessage            `json:"upstream_metadata"`
	UpstreamID          string                     `json:"upstream_id,omitempty"`
	UpstreamName        string                     `json:"upstream_name,omitempty"`
	ProviderDetails     json.RawMessage            `json:"provider_details,omitempty"`
	ImageCatalog        json.RawMessage            `json:"image_catalog,omitempty"`
	SpeechCatalog       json.RawMessage            `json:"speech_catalog,omitempty"`
	SpecializedCatalogs map[string]json.RawMessage `json:"specialized_catalogs,omitempty"`
	PricingDetails      *partnerModelPricing       `json:"pricing_details,omitempty"`
}

type partnerCatalog struct {
	SchemaVersion        int                   `json:"schema_version"`
	Data                 []partnerModelCard    `json:"data"`
	Revision             string                `json:"revision"`
	PreviousRevision     string                `json:"previous_revision,omitempty"`
	CheckedAt            *time.Time            `json:"checked_at"`
	ChangedAt            *time.Time            `json:"changed_at"`
	AttemptedAt          *time.Time            `json:"attempted_at"`
	LastRefreshFailed    bool                  `json:"last_refresh_failed"`
	DetailsCheckedAt     *time.Time            `json:"details_checked_at,omitempty"`
	DetailsFailures      int                   `json:"details_failures"`
	DetailSourceFailures []string              `json:"detail_source_failures,omitempty"`
	NativeIDs            []string              `json:"upstream_ids,omitempty"`
	ModelCount           int                   `json:"model_count"`
	ProviderDetailsCount int                   `json:"provider_details_count"`
	Changes              partnerCatalogChanges `json:"changes"`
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
	old.CheckedAt, old.AttemptedAt = &now, &now
	old.SchemaVersion = partnerCatalogSchema
	old.LastRefreshFailed = false
	return revisePartnerCatalog(old, cards, now)
}

func revisePartnerCatalog(old partnerCatalog, cards []partnerModelCard, now time.Time) partnerCatalog {
	digest := sha256.Sum256(encodeBusinessJSON(cards))
	revision := hex.EncodeToString(digest[:])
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
	return s.readPartnerCatalog(ctx, false)
}

func (s *Server) readPartnerCatalog(ctx context.Context, summary bool) (partnerCatalog, error) {
	var catalog partnerCatalog
	var state, cards []byte
	var err error
	if summary {
		err = s.db.QueryRow(ctx, `SELECT metadata FROM business_catalog_state WHERE singleton`).Scan(&state)
	} else {
		err = s.db.QueryRow(ctx, `SELECT metadata,cards FROM business_catalog_state
 LEFT JOIN business_catalog_snapshots USING(revision) WHERE singleton`).Scan(&state, &cards)
	}
	if err == nil {
		if err = json.Unmarshal(state, &catalog); err == nil && len(cards) > 0 {
			err = json.Unmarshal(cards, &catalog.Data)
		}
		return catalog, err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return catalog, err
	}
	// Existing installations may already have a usable snapshot in Redis.
	raw, err := s.redis.Get(ctx, partnerCatalogKey).Bytes()
	if errors.Is(err, redis.Nil) {
		return catalog, nil
	}
	if err != nil {
		return catalog, err
	}
	err = json.Unmarshal(raw, &catalog)
	catalog.countCards()
	return catalog, err
}

func (catalog *partnerCatalog) countCards() {
	catalog.ModelCount = len(catalog.Data)
	catalog.ProviderDetailsCount = 0
	for _, card := range catalog.Data {
		if len(card.ProviderDetails) > 0 {
			catalog.ProviderDetailsCount++
		}
	}
}

func (s *Server) savePartnerCatalog(ctx context.Context, catalog partnerCatalog) error {
	return savePartnerCatalog(ctx, s.db, catalog)
}

func savePartnerCatalog(ctx context.Context, db catalogExecutor, catalog partnerCatalog) error {
	var cards []byte
	if catalog.Revision != "" {
		cards = encodeBusinessJSON(catalog.Data)
	}
	catalog.countCards()
	catalog.NativeIDs = make([]string, 0, len(catalog.Data))
	for _, card := range catalog.Data {
		catalog.NativeIDs = append(catalog.NativeIDs, card.upstreamID())
	}
	catalog.Data = nil
	_, err := db.Exec(ctx, `WITH snapshot AS (
 INSERT INTO business_catalog_snapshots(revision,cards)
 SELECT $1,$2 WHERE $1<>'' ON CONFLICT(revision) DO NOTHING
 )
 INSERT INTO business_catalog_state(singleton,revision,metadata) VALUES(TRUE,NULLIF($1,''),$3)
 ON CONFLICT(singleton) DO UPDATE SET revision=EXCLUDED.revision,metadata=EXCLUDED.metadata`,
		catalog.Revision, cards, encodeBusinessJSON(catalog))
	return err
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
	release, err := s.lockPartnerCatalog(ctx)
	if err != nil || release == nil {
		return catalog, err
	}
	defer release()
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
		keepPartnerCatalogDetails(latest.Data, cards)
		for i := range cards {
			cards[i].PricingDetails = buildPartnerModelPricing(cards[i])
		}
		identities, identityErr := businessCatalogIdentities(ctx, s.db)
		if identityErr != nil {
			return latest, identityErr
		}
		cards = applyCatalogIdentities(cards, identities)
		latest = updatePartnerCatalog(latest, cards, now)
	}
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer stop()
	if saveErr := s.savePartnerCatalog(saveCtx, latest); saveErr != nil {
		return catalog, saveErr
	}
	return latest, err
}

func (s *Server) fetchPartnerCatalog(ctx context.Context) ([]partnerModelCard, error) {
	raw, err := s.fetchPublicCatalogJSON(ctx, "/v1/models", url.Values{"output_modalities": {"all"}}, 16<<20)
	if err != nil {
		return nil, err
	}
	return decodePartnerCatalog(raw)
}

func (s *Server) fetchPublicCatalogJSON(ctx context.Context, path string, query url.Values, maxBytes int64) ([]byte, error) {
	req, err := businessUpstream(ctx, "GET", path, query, nil, nil)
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
	raw, truncated, err := boundedBody(res.Body, maxBytes)
	if err != nil || truncated || !json.Valid(raw) {
		return nil, errors.New("OpenRouter catalog response could not be read")
	}
	return raw, nil
}

func (s *Server) partnerCatalogLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		var used bool
		if s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM businesses)").Scan(&used) == nil && used {
			if current, err := s.loadPartnerCatalog(ctx); err == nil {
				current, _ = s.refreshPartnerCatalog(ctx, current)
				s.refreshPartnerCatalogDetails(ctx, current)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) servePartnerCatalog(w http.ResponseWriter, r *http.Request, summary bool, businessID string) {
	w.Header().Set("Cache-Control", "no-store")
	catalog, err := s.readPartnerCatalog(r.Context(), summary)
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
	if catalog.Data != nil {
		catalog.countCards()
	}
	response := map[string]any{
		"source": "openrouter_public_catalog", "availability_scope": "discovery_only", "currency": "USD",
		"model_count": catalog.ModelCount, "revision": catalog.Revision, "previous_revision": catalog.PreviousRevision,
		"checked_at": catalog.CheckedAt, "changed_at": catalog.ChangedAt, "attempted_at": catalog.AttemptedAt,
		"last_refresh_failed": catalog.LastRefreshFailed, "stale": catalog.SchemaVersion != partnerCatalogSchema || catalog.CheckedAt == nil || now.Sub(*catalog.CheckedAt) >= partnerCatalogInterval,
		"schema_version": catalog.SchemaVersion, "refresh_interval_hours": int(partnerCatalogInterval / time.Hour),
		"changes":                catalog.Changes,
		"provider_details_count": catalog.ProviderDetailsCount, "details_checked_at": catalog.DetailsCheckedAt,
		"details_failures": catalog.DetailsFailures, "detail_source_failures": catalog.DetailSourceFailures,
	}
	if catalog.CheckedAt != nil {
		response["next_check_at"] = catalog.CheckedAt.Add(partnerCatalogInterval)
	}
	if catalog.LastRefreshFailed && catalog.AttemptedAt != nil {
		response["next_check_at"] = catalog.AttemptedAt.Add(partnerCatalogRetry)
	}
	if !summary {
		response["data"] = catalog.Data
		if businessID == "" {
			ids := make([]string, 0, len(catalog.Data))
			for _, card := range catalog.Data {
				ids = append(ids, card.ID)
			}
			rows, err := s.db.Query(r.Context(), `SELECT DISTINCT public_alias FROM model_routes WHERE public_alias=ANY($1::text[]) ORDER BY public_alias`, ids)
			if err != nil {
				businessDBError(w)
				return
			}
			overlaps, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				businessDBError(w)
				return
			}
			response["provider_id_overlaps"] = overlaps
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(response); err == nil && !summary && businessID != "" {
		s.logBusinessCatalog(r.Context(), businessID, "business.catalog.snapshot_served", catalog, http.StatusOK)
	}
}

func (s *Server) adminBusinessCatalogModels(w http.ResponseWriter, r *http.Request) {
	revision := r.URL.Query().Get("revision")
	if revision == "" {
		s.servePartnerCatalog(w, r, false, "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var cards json.RawMessage
	err := s.db.QueryRow(r.Context(), `SELECT cards FROM business_catalog_snapshots WHERE revision=$1`, revision).Scan(&cards)
	if errors.Is(err, pgx.ErrNoRows) {
		businessNotFound(w)
		return
	}
	if err != nil {
		businessDBError(w)
		return
	}
	writeJSON(w, 200, map[string]any{"revision": revision, "data": cards})
}
