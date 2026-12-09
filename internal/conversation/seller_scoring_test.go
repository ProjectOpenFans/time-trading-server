package conversation

import (
	"fmt"
	"testing"
	"time"

	"time-trading-server/internal/profile"
)

func TestValuationFollowsCommittedProfileChanges(t *testing.T) {
	s, db, a, id := setupSeller(t)
	ctx := t.Context()
	check := func(cards, valuations int) {
		t.Helper()
		var gotCards, gotValuations int
		err := db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE kind='card'),count(*) FILTER (WHERE kind='valuation') FROM discovery_jobs WHERE seller_id=?`, a.UserID).Scan(&gotCards, &gotValuations)
		if err != nil || gotCards != cards || gotValuations != valuations {
			t.Fatalf("card/valuation jobs = %d/%d, want %d/%d: %v", gotCards, gotValuations, cards, valuations, err)
		}
	}
	check(1, 1)
	profiles := profile.NewService(db)
	p, err := profiles.GetByUserID(ctx, a.UserID)
	if err != nil {
		t.Fatal(err)
	}
	p.Nickname = "新昵称"
	if _, err := profiles.Update(ctx, a.UserID, p.Identity); err != nil {
		t.Fatal(err)
	}
	if _, err := profiles.UpdateListing(ctx, a.UserID, profile.ListingPatch{TradingPreferences: new([]string{"周末优先"})}); err != nil {
		t.Fatal(err)
	}
	check(1, 3)
	if _, err := profiles.UpdateListing(ctx, a.UserID, profile.ListingPatch{Bio: new("一起练习摄影")}); err != nil {
		t.Fatal(err)
	}
	check(2, 4)
	act(t, s, a, id, "tag", "edit_seller_preview", `{"tag_changes":{"add":["选片"]}}`)
	check(2, 4)
	for range 2 {
		act(t, s, a, id, "save", "save_seller_profile", `{}`)
	}
	check(3, 5)
	var tags string
	if err := db.QueryRowContext(ctx, `SELECT valuation_tags FROM discovery_jobs WHERE seller_id=? AND kind='valuation' ORDER BY id DESC LIMIT 1`, a.UserID).Scan(&tags); err != nil || tags != `["摄影","选片"]` {
		t.Fatal(tags, err)
	}
	id = openChat(t, s, a, TimeListing).Conversation.ID
	start := time.Now().UTC().Truncate(time.Hour).Add(48 * time.Hour)
	act(t, s, a, id, "slot", "edit_seller_preview", fmt.Sprintf(`{"availability_changes":[{"op":"add","start_at":%q,"end_at":%q}]}`, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339)))
	act(t, s, a, id, "save", "save_seller_profile", `{}`)
	check(3, 5)
}
