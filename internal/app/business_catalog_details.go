package app

import (
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func (s *Server) lockPartnerCatalog(ctx context.Context) (func(), error) {
	return s.lockCatalogJob(ctx, partnerCatalogKey+":refresh", 30*time.Second)
}

func (s *Server) lockCatalogJob(ctx context.Context, key string, ttl time.Duration) (func(), error) {
	token, err := newID("catalog")
	if err != nil {
		return nil, err
	}
	locked, err := s.redis.SetNX(ctx, key, token, ttl).Result()
	if err != nil || !locked {
		return nil, err
	}
	return func() {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_ = s.redis.Eval(work, `if redis.call("GET",KEYS[1])==ARGV[1] then return redis.call("DEL",KEYS[1]) end return 0`, []string{key}, token).Err()
	}, nil
}

func keepPartnerCatalogDetails(old, next []partnerModelCard) {
	prior := make(map[string]partnerModelCard, len(old))
	for _, card := range old {
		prior[card.upstreamID()] = card
	}
	for i := range next {
		previous := prior[next[i].upstreamID()]
		next[i].ProviderDetails = previous.ProviderDetails
		next[i].ImageCatalog = previous.ImageCatalog
		next[i].SpeechCatalog = previous.SpeechCatalog
		next[i].SpecializedCatalogs = maps.Clone(previous.SpecializedCatalogs)
	}
}

func (s *Server) refreshPartnerCatalogDetails(ctx context.Context, catalog partnerCatalog) {
	if catalog.SchemaVersion != partnerCatalogSchema || catalog.CheckedAt == nil || catalog.LastRefreshFailed ||
		(catalog.DetailsCheckedAt != nil && !catalog.DetailsCheckedAt.Before(*catalog.CheckedAt)) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 14*time.Minute)
	defer cancel()
	release, err := s.lockCatalogJob(ctx, partnerCatalogKey+":details", 15*time.Minute)
	if err != nil || release == nil {
		return
	}
	defer release()
	cards := slices.Clone(catalog.Data)
	sources := s.fetchPartnerSpecializedDetails(ctx, cards)
	failures, imageFailures := s.fetchPartnerProviderDetails(ctx, cards)
	if imageFailures > 0 {
		sources = append(sources, "/v1/images/models/{model}/endpoints")
	}
	if ctx.Err() != nil {
		return
	}

	work, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	unlock, err := s.lockPartnerCatalog(work)
	if err != nil || unlock == nil {
		return
	}
	defer unlock()
	latest, err := s.loadPartnerCatalog(work)
	if err != nil || latest.CheckedAt == nil || !latest.CheckedAt.Equal(*catalog.CheckedAt) ||
		(latest.DetailsCheckedAt != nil && !latest.DetailsCheckedAt.Before(*latest.CheckedAt)) {
		return
	}
	now := time.Now().UTC()
	latest.DetailsCheckedAt, latest.DetailsFailures, latest.DetailSourceFailures = &now, failures, sources
	// Preserve edits made after this detail sweep started.
	result := slices.Clone(latest.Data)
	keepPartnerCatalogDetails(cards, result)
	for i := range result {
		result[i].PricingDetails = buildPartnerModelPricing(result[i])
	}
	if err := s.savePartnerCatalog(work, revisePartnerCatalog(latest, result, now)); err != nil {
		s.logger.Warn("business catalog detail save failed", "error", err)
	}
}

func (s *Server) fetchPartnerSpecializedDetails(ctx context.Context, cards []partnerModelCard) []string {
	failed := []string{}
	for _, source := range []struct {
		key, path string
		query     url.Values
	}{
		{key: "image", path: "/v1/images/models"},
		{key: "speech", path: "/v1/audio/speech/models"},
		{key: "video", path: "/v1/videos/models"},
		{key: "transcription", path: "/v1/audio/transcriptions/models"},
		{key: "rerank", path: "/v1/rerank/models"},
		{key: "embeddings", path: "/v1/embeddings/models"},
		{key: "decisions", path: "/v1/models", query: url.Values{"output_modalities": {"decisions"}}},
	} {
		request, cancel := context.WithTimeout(ctx, 8*time.Second)
		raw, err := s.fetchPublicCatalogJSON(request, source.path, source.query, 16<<20)
		cancel()
		var envelope struct{ Data []json.RawMessage }
		if err != nil || json.Unmarshal(raw, &envelope) != nil || len(envelope.Data) == 0 {
			path := source.path
			if len(source.query) > 0 {
				path += "?" + source.query.Encode()
			}
			failed = append(failed, path)
			continue
		}
		index := make(map[string]json.RawMessage, len(envelope.Data))
		for _, item := range envelope.Data {
			var entry struct{ ID string }
			if json.Unmarshal(item, &entry) == nil && entry.ID != "" {
				index[entry.ID] = canonicalCatalogJSON(item)
			}
		}
		for i := range cards {
			detail := index[cards[i].upstreamID()]
			switch source.key {
			case "image":
				cards[i].ImageCatalog = detail
				if detail == nil {
					delete(cards[i].SpecializedCatalogs, "image_endpoints")
				}
			case "speech":
				cards[i].SpeechCatalog = detail
			default:
				if detail != nil {
					cards[i].setSpecializedCatalog(source.key, detail)
				} else {
					delete(cards[i].SpecializedCatalogs, source.key)
				}
			}
		}
	}
	return failed
}

func (card *partnerModelCard) setSpecializedCatalog(key string, value json.RawMessage) {
	if card.SpecializedCatalogs == nil {
		card.SpecializedCatalogs = make(map[string]json.RawMessage)
	}
	card.SpecializedCatalogs[key] = value
}

func (s *Server) fetchPartnerProviderDetails(ctx context.Context, cards []partnerModelCard) (int, int) {
	pacer := time.NewTicker(250 * time.Millisecond)
	defer pacer.Stop()
	jobs := make(chan int)
	var failures, imageFailures atomic.Int32
	var workers sync.WaitGroup
	for range 6 {
		workers.Go(func() {
			for i := range jobs {
				id := cards[i].upstreamID()
				if !strings.Contains(id, "/") {
					failures.Add(1)
					continue
				}
				path := escapeOpenRouterModel(id) + "/endpoints"
				raw := s.fetchPacedCatalogDetail(ctx, pacer.C, "/v1/models/"+path)
				var envelope struct{ Data json.RawMessage }
				if json.Unmarshal(raw, &envelope) != nil || !matchesPartnerEndpoints(envelope.Data, id) {
					failures.Add(1)
				} else {
					cards[i].ProviderDetails = canonicalCatalogJSON(raw)
				}
				if len(cards[i].ImageCatalog) > 0 {
					raw = s.fetchPacedCatalogDetail(ctx, pacer.C, "/v1/images/models/"+path)
					if !matchesPartnerEndpoints(raw, id) {
						imageFailures.Add(1)
					} else {
						cards[i].setSpecializedCatalog("image_endpoints", canonicalCatalogJSON(raw))
					}
				}
			}
		})
	}
loop:
	for i := range cards {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break loop
		}
	}
	close(jobs)
	workers.Wait()
	return int(failures.Load()), int(imageFailures.Load())
}

func matchesPartnerEndpoints(raw json.RawMessage, id string) bool {
	var model struct {
		ID        string
		Endpoints []json.RawMessage
	}
	return json.Unmarshal(raw, &model) == nil && model.ID == id && model.Endpoints != nil
}

func (s *Server) fetchPacedCatalogDetail(ctx context.Context, ticks <-chan time.Time, path string) json.RawMessage {
	select {
	case <-ctx.Done():
		return nil
	case <-ticks:
	}
	request, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, _ := s.fetchPublicCatalogJSON(request, path, nil, 4<<20)
	return raw
}
