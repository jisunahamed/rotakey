package app

import (
	"context"
	"encoding/json"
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
	failures := s.fetchPartnerProviderDetails(ctx, cards)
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
	if err := s.savePartnerCatalog(work, revisePartnerCatalog(latest, result, now)); err != nil {
		s.logger.Warn("business catalog detail save failed", "error", err)
	}
}

func (s *Server) fetchPartnerSpecializedDetails(ctx context.Context, cards []partnerModelCard) []string {
	failed := []string{}
	for _, path := range []string{"/v1/images/models", "/v1/audio/speech/models"} {
		request, cancel := context.WithTimeout(ctx, 8*time.Second)
		raw, err := s.fetchPublicCatalogJSON(request, path, nil, 8<<20)
		cancel()
		var envelope struct{ Data []json.RawMessage }
		if err != nil || json.Unmarshal(raw, &envelope) != nil || len(envelope.Data) == 0 {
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
			if path == "/v1/images/models" {
				cards[i].ImageCatalog = detail
			} else {
				cards[i].SpeechCatalog = detail
			}
		}
	}
	return failed
}

func (s *Server) fetchPartnerProviderDetails(ctx context.Context, cards []partnerModelCard) int {
	pacer := time.NewTicker(250 * time.Millisecond)
	defer pacer.Stop()
	jobs := make(chan int)
	var failures atomic.Int32
	var workers sync.WaitGroup
	for range 6 {
		workers.Go(func() {
			for i := range jobs {
				id := cards[i].upstreamID()
				if !strings.Contains(id, "/") {
					failures.Add(1)
					continue
				}
				select {
				case <-ctx.Done():
					return
				case <-pacer.C:
				}
				request, cancel := context.WithTimeout(ctx, 8*time.Second)
				raw, err := s.fetchPublicCatalogJSON(request, "/v1/models/"+escapeOpenRouterModel(id)+"/endpoints", nil, 4<<20)
				cancel()
				var envelope struct {
					Data struct {
						ID        string
						Endpoints []json.RawMessage
					}
				}
				if err != nil || json.Unmarshal(raw, &envelope) != nil || envelope.Data.ID != id || envelope.Data.Endpoints == nil {
					failures.Add(1)
					continue
				}
				cards[i].ProviderDetails = canonicalCatalogJSON(raw)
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
	return int(failures.Load())
}
