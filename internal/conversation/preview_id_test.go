package conversation

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestSellerPreviewIDsSurviveDiscardReplaceAndSave(t *testing.T) {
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
	act(t, s, a, id, "save", "save_seller_profile", string(currentVersionData(t, s, a, id)))
	fourth := add(4, false)
	for _, old := range []int64{first, second, third} {
		input := ActionInput{"stale", "edit_seller_preview", json.RawMessage(fmt.Sprintf(`{"availability_changes":[{"op":"remove","id":%d}]}`, old))}
		if _, err := s.Act(t.Context(), a, id, input); !errors.Is(err, calendar.ErrAvailabilityNotFound) {
			t.Fatalf("old ID %d: %v", old, err)
		}
	}
	e := sellerPanel(t, s, a, id)
	if !(first > second && second > third && third > fourth) || len(e.Current.Availabilities) != 1 || len(e.Preview.Availabilities) != 2 {
		t.Fatal(first, second, third, fourth, e)
	}
}
