package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/sellerprofile"
)

func TestConsoleEditorSamplesHaveHistoricalAndCurrentCards(t *testing.T) {
	withAPIConsoleSession(t, func(h http.Handler, _ *http.Cookie) {
		ctx := t.Context()
		detail := func(email, scene string) conversation.Detail {
			t.Helper()
			login := serverRequest(ctx, h, "POST", "/api/auth/login", fmt.Sprintf(`{"email":%q,"password":"time-trading-demo"}`, email), nil)
			if login.Code != 200 {
				t.Fatal(login.Body)
			}
			cookie := login.Result().Cookies()[0]
			resp := serverRequest(ctx, h, "GET", "/api/conversations?scene="+scene, "", cookie)
			var list struct{ Items []conversation.Summary }
			if err := json.Unmarshal(resp.Body.Bytes(), &list); err != nil || len(list.Items) != 1 {
				t.Fatal(resp.Body)
			}
			resp = serverRequest(ctx, h, "GET", fmt.Sprintf("/api/conversations/%d", list.Items[0].ID), "", cookie)
			var d conversation.Detail
			if err := json.Unmarshal(resp.Body.Bytes(), &d); err != nil || len(d.PinnedCards) != 1 {
				t.Fatal(resp.Body)
			}
			return d
		}
		open := detail("runner@example.test", conversation.BuyRequest)
		var budget buyrequest.Editor
		if err := json.Unmarshal(open.PinnedCards[0].Data, &budget); err != nil || !budget.Pricing.Confirmed || budget.ExpectedTotalPriceCents == nil || *budget.ExpectedTotalPriceCents != 50000 || budget.DurationMinutes != nil || len(open.Messages.Items[1].Cards) != 0 {
			t.Fatal(budget, err)
		}
		target := detail("photo-seller@example.test", conversation.BuyRequest)
		var draft buyrequest.Editor
		if err := json.Unmarshal(target.PinnedCards[0].Data, &draft); err != nil || draft.Pricing.HourlyRateCents == nil || *draft.Pricing.HourlyRateCents != 60000 || len(draft.TimeWindows) != 1 || len(draft.TimeSelection.Target.AvailableSlots) == 0 {
			t.Fatal(draft, err)
		}
		first := target.Messages.Items[2]
		var price buyrequest.Pricing
		if len(first.Cards) != 3 || json.Unmarshal(first.Cards[0].Data, &price) != nil || price.HourlyRateCents == nil || *price.HourlyRateCents != 80000 {
			t.Fatal(first)
		}
		listing := detail("design-seller@example.test", conversation.TimeListing)
		var seller sellerprofile.Editor
		if err := json.Unmarshal(listing.PinnedCards[0].Data, &seller); err != nil || seller.Pending == nil || !slices.Contains(seller.Preview.Tags, "跑步") || slices.Contains(seller.Current.Tags, "网球") || len(seller.Pending.Availabilities) != 1 {
			t.Fatal(seller, err)
		}
		if len(listing.Messages.Items[1].Cards) != 2 || len(listing.Messages.Items[3].Cards) != 1 || len(listing.Messages.Items[5].Cards) != 1 {
			t.Fatal(listing.Messages.Items)
		}
	})
}
