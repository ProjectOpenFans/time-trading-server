package conversation

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestSellerPreviewIDsAreScopedToOneSession(t *testing.T) {
	s, _, a, id := setupSeller(t)
	start := time.Now().UTC().Truncate(time.Hour).Add(48 * time.Hour)
	add := func(n int, replace bool) int64 {
		t.Helper()
		from := start.Add(time.Duration(n) * 2 * time.Hour)
		body := fmt.Sprintf(`{"replace":%t,"availability_changes":[{"op":"add","start_at":%q,"end_at":%q}]}`, replace, from.Format(time.RFC3339), from.Add(time.Hour).Format(time.RFC3339))
		act(t, s, a, id, fmt.Sprintf("add-%d", n), "edit_seller_preview", body)
		for _, slot := range sellerPanel(t, s, a, id).Preview.Availabilities {
			if slot.StartAt.Equal(from) && slot.ID < 0 {
				return slot.ID
			}
		}
		t.Fatal("missing pending slot")
		return 0
	}
	first := add(1, false)
	second := add(2, true)
	act(t, s, a, id, "discard", "edit_seller_preview", `{"replace":true}`)
	third := add(3, false)
	if !(first < 0 && first > second && second > third) {
		t.Fatal("reused temporary ID", first, second, third)
	}
	for _, old := range []int64{first, second} {
		input := ActionInput{"stale", "edit_seller_preview", json.RawMessage(fmt.Sprintf(`{"availability_changes":[{"op":"remove","id":%d}]}`, old))}
		if _, err := s.Act(t.Context(), a, id, input); !errors.Is(err, calendar.ErrAvailabilityNotFound) {
			t.Fatalf("old ID %d: %v", old, err)
		}
	}
	act(t, s, a, id, "save", "save_seller_profile", `{}`)
	removeSaved := ActionInput{"remove", "edit_seller_preview", json.RawMessage(fmt.Sprintf(`{"availability_changes":[{"op":"remove","id":%d}]}`, third))}
	if _, err := s.Act(t.Context(), a, id, removeSaved); !errors.Is(err, ErrNotFound) {
		t.Fatal("ended session", err)
	}
	fresh := openChat(t, s, a, TimeListing)
	e := sellerPanel(t, s, a, fresh.Conversation.ID)
	if e.Pending != nil || len(e.Current.Availabilities) != 1 || e.Current.Availabilities[0].ID <= 0 || !e.Current.Availabilities[0].StartAt.Equal(start.Add(6*time.Hour)) {
		t.Fatal("saved slot", e)
	}
	if _, err := s.Act(t.Context(), a, fresh.Conversation.ID, removeSaved); !errors.Is(err, calendar.ErrAvailabilityNotFound) {
		t.Fatal("temporary ID from previous session", err)
	}
}
