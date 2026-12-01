package app

import (
	"strings"
	"testing"
	"time"
)

func TestPartnerCatalogTracksChangesAndMissingFacts(t *testing.T) {
	first := []byte(`{"data":[{"id":"v/vision","context_length":1000000,"architecture":{"input_modalities":["text","image"],"output_modalities":["text","image"]},"default_parameters":{"temperature":0.6},"supported_parameters":["tools"],"pricing":{"prompt":"0.000001"}},{"id":"v/unknown"}]}`)
	cards, err := decodePartnerCatalog(first)
	if err != nil {
		t.Fatal(err)
	}
	if cards[0].Vision != nil || cards[0].Tools != nil || cards[0].Context != nil {
		t.Fatalf("missing capabilities must remain unknown: %+v", cards[0])
	}
	card := cards[1]
	if card.Vision == nil || !*card.Vision || card.Tools == nil || !*card.Tools || card.Context == nil || *card.Context != 1000000 {
		t.Fatalf("lost capabilities: %+v", card)
	}
	if strings.Join(card.Tasks, ",") != "text_to_text,text_to_image,image_to_text,image_to_image" ||
		!strings.Contains(string(card.Metadata), `"default_parameters":{"temperature":0.6}`) {
		t.Fatalf("lost modality or upstream metadata: %+v", card)
	}
	now := time.Now().UTC()
	initial := updatePartnerCatalog(partnerCatalog{}, cards, now)
	if partnerRefreshDue(initial, now.Add(6*time.Hour-time.Second)) || !partnerRefreshDue(initial, now.Add(6*time.Hour)) {
		t.Fatal("catalog must refresh after six hours")
	}
	legacy := initial
	legacy.SchemaVersion = 0
	if !partnerRefreshDue(legacy, now) {
		t.Fatal("legacy snapshots must refresh after deploy")
	}
	checked := updatePartnerCatalog(initial, cards, now.Add(time.Hour))
	if checked.Revision != initial.Revision || !checked.ChangedAt.Equal(now) || !checked.CheckedAt.Equal(now.Add(time.Hour)) {
		t.Fatal("check with no changes changed the revision or change date")
	}
	second := []byte(`{"data":[{"id":"v/vision","context_length":1000000,"architecture":{"input_modalities":["text","image"]},"supported_parameters":["tools"],"pricing":{"prompt":"0.000002"}},{"id":"v/video"}]}`)
	cards, err = decodePartnerCatalog(second)
	if err != nil {
		t.Fatal(err)
	}
	changed := updatePartnerCatalog(checked, cards, now.Add(2*time.Hour))
	if checked.Revision == changed.Revision || changed.PreviousRevision != checked.Revision || strings.Join(changed.Changes.Added, ",") != "v/video" ||
		strings.Join(changed.Changes.Removed, ",") != "v/unknown" || strings.Join(changed.Changes.Updated, ",") != "v/vision" {
		t.Fatalf("wrong delta: %+v", changed.Changes)
	}
	if _, err = decodePartnerCatalog([]byte(`{"data":[]}`)); err == nil {
		t.Fatal("empty catalog should not replace a good snapshot")
	}
}

func TestPartnerCatalogPublishesGatewayPathsForDecider(t *testing.T) {
	cards, err := decodePartnerCatalog([]byte(`{"data":[{"id":"perplexity/pplx-decider-v1.3:free","architecture":{"output_modalities":["decisions"]},"endpoints":["/api/alpha/extractions","/api/alpha/decisions"]}]}`))
	if err != nil || len(cards) != 1 || cards[0].ModelType != "decisions" ||
		strings.Join(cards[0].InferencePaths, ",") != "/alpha/decisions,/alpha/extractions" {
		t.Fatalf("invalid Decider discovery: %v %v", cards, err)
	}
}
