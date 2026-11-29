package app

import (
	"strings"
	"testing"
	"time"
)

func TestPartnerCatalogTracksChangesAndMissingFacts(t *testing.T) {
	first := []byte(`{"data":[{"id":"v/vision","context_length":1000000,"architecture":{"input_modalities":["text","image"]},"supported_parameters":["tools"],"pricing":{"prompt":"0.000001"}},{"id":"v/unknown"}]}`)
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
	now := time.Now().UTC()
	initial := updatePartnerCatalog(partnerCatalog{}, cards, now)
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
