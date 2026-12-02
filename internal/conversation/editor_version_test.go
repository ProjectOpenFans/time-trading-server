package conversation

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	"time-trading-server/internal/buyrequest"
)

func versionData(t *testing.T, cards []Card) json.RawMessage {
	t.Helper()
	if len(cards) != 1 || cards[0].Version == "" {
		t.Fatal("missing editor version", cards)
	}
	return json.RawMessage(fmt.Sprintf(`{"expected_version":%q}`, cards[0].Version))
}

func currentVersionData(t *testing.T, s *Service, a Actor, id int64) json.RawMessage {
	t.Helper()
	d, err := s.Get(t.Context(), a, id)
	if err != nil {
		t.Fatal(err)
	}
	return versionData(t, d.PinnedCards)
}

func TestPublishRequiresDisplayedBudget(t *testing.T) {
	s, _, a := conversationDB(t)
	ctx := t.Context()
	id := openChat(t, s, a, BuyRequest).Conversation.ID
	result := act(t, s, a, id, "draft", "edit_draft", `{"title":"约球","expected_total_price_cents":50000}`)
	draft := draftCard(t, result.PinnedCards)
	stale := ActionInput{"publish", "publish_buy_request", versionData(t, result.PinnedCards)}
	owner := buyrequest.Owner{UserID: a.UserID}
	if _, err := s.requests.Update(ctx, owner, draft.ID, buyrequest.Patch{ExpectedTotalPriceCents: buyrequest.Set(new(int64(80000)))}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, a, id, stale); !errors.Is(err, ErrEditorVersion) {
		t.Fatal(err)
	}
	fresh, err := s.Get(ctx, a, id)
	if err != nil || draftCard(t, fresh.PinnedCards).Status != buyrequest.Draft || len(fresh.Messages.Items) != 1 {
		t.Fatal(fresh, err)
	}
	stale.Data = versionData(t, fresh.PinnedCards)
	published, err := s.Act(ctx, a, id, stale)
	if err != nil {
		t.Fatal(err)
	}
	saved := draftCard(t, published.PinnedCards)
	if saved.Status != buyrequest.Published || *saved.ExpectedTotalPriceCents != 80000 {
		t.Fatal(saved)
	}
	again, err := s.Act(ctx, a, id, stale)
	if err != nil || again.Message.ID != published.Message.ID {
		t.Fatal(again, err)
	}
}

func TestSellerSavePublishesLatestStagedTags(t *testing.T) {
	s, _, a, id := setupSeller(t)
	first := act(t, s, a, id, "first", "edit_seller_preview", `{"tag_changes":{"add":["网球"]}}`)
	if len(first.PinnedCards) != 1 || first.PinnedCards[0].Version != "" {
		t.Fatal("unexpected seller card", first.PinnedCards)
	}
	act(t, s, a, id, "second", "edit_seller_preview", `{"tag_changes":{"add":["音乐"],"remove":["网球"]}}`)
	want := []string{"摄影", "音乐"}
	if p := sellerPanel(t, s, a, id); !slices.Equal(p.Current.Tags, []string{"摄影"}) || p.Pending == nil || !slices.Equal(p.Pending.Tags, want) {
		t.Fatal(p)
	}
	act(t, s, a, id, "save", "save_seller_profile", `{}`)
	if _, err := s.Get(t.Context(), a, id); !errors.Is(err, ErrNotFound) {
		t.Fatal("saved session", err)
	}
	fresh := openChat(t, s, a, TimeListing)
	if p := sellerPanel(t, s, a, fresh.Conversation.ID); !slices.Equal(p.Current.Tags, want) || p.Pending != nil {
		t.Fatal(p)
	}
}
