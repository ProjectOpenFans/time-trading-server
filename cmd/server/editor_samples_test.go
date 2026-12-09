package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/sellerprofile"
)

func TestConsoleEditorSamplesShowBuyerHistoryAndFreshSellerListing(t *testing.T) {
	withAPIConsoleSession(t, func(h http.Handler, _ *http.Cookie) {
		ctx := t.Context()
		login := func(email string) *http.Cookie {
			t.Helper()
			resp := serverRequest(ctx, h, "POST", "/api/auth/login", fmt.Sprintf(`{"email":%q,"password":"time-trading-demo"}`, email), nil)
			if resp.Code != 200 || len(resp.Result().Cookies()) != 1 {
				t.Fatal(resp.Body)
			}
			return resp.Result().Cookies()[0]
		}
		buyerDetail := func(cookie *http.Cookie) conversation.Detail {
			t.Helper()
			resp := serverRequest(ctx, h, "GET", "/api/conversations?scene=buy_request", "", cookie)
			var list struct{ Items []conversation.Summary }
			if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &list) != nil || len(list.Items) != 1 {
				t.Fatal(resp.Body)
			}
			resp = serverRequest(ctx, h, "GET", fmt.Sprintf("/api/conversations/%d", list.Items[0].ID), "", cookie)
			var d conversation.Detail
			if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &d) != nil || len(d.PinnedCards) != 1 {
				t.Fatal(resp.Body)
			}
			return d
		}
		open := buyerDetail(login("runner@example.test"))
		var budget buyrequest.Editor
		if err := json.Unmarshal(open.PinnedCards[0].Data, &budget); err != nil || !budget.Pricing.Confirmed || budget.ExpectedTotalPriceCents == nil || *budget.ExpectedTotalPriceCents != 50000 || budget.DurationMinutes != nil || len(open.Messages.Items[1].Cards) != 0 {
			t.Fatal(budget, err)
		}
		photographer := login("photo-seller@example.test")
		target := buyerDetail(photographer)
		var draft buyrequest.Editor
		if err := json.Unmarshal(target.PinnedCards[0].Data, &draft); err != nil || draft.Pricing.HourlyRateCents == nil || *draft.Pricing.HourlyRateCents != 60000 || len(draft.TimeWindows) != 1 || len(draft.TimeSelection.Target.AvailableSlots) == 0 {
			t.Fatal(draft, err)
		}
		firstIndex := slices.IndexFunc(target.Messages.Items, func(m conversation.Message) bool { return m.ClientMessageID == "directed-time" })
		if firstIndex < 0 || firstIndex+1 >= len(target.Messages.Items) {
			t.Fatal("missing directed seller turn")
		}
		first := target.Messages.Items[firstIndex+1]
		if first.ReplyToID == nil || *first.ReplyToID != target.Messages.Items[firstIndex].ID {
			t.Fatal("missing reply to selected seller turn", first)
		}
		var price buyrequest.Pricing
		if len(first.Cards) != 3 || json.Unmarshal(first.Cards[0].Data, &price) != nil || price.HourlyRateCents == nil || *price.HourlyRateCents != 80000 {
			t.Fatal(first)
		}
		list := serverRequest(ctx, h, "GET", "/api/conversations?scene=time_listing", "", photographer)
		var history struct{ Items []conversation.Summary }
		if list.Code != 200 || json.Unmarshal(list.Body.Bytes(), &history) != nil || len(history.Items) != 0 {
			t.Fatal("seller seed history", list.Body)
		}
		created := serverRequest(ctx, h, "POST", "/api/conversations", `{"scene":"time_listing"}`, photographer)
		var listing conversation.Detail
		if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &listing) != nil || len(listing.PinnedCards) != 1 || len(listing.Messages.Items) != 0 {
			t.Fatal("new seller session", created.Body)
		}
		var seller sellerprofile.Editor
		if err := json.Unmarshal(listing.PinnedCards[0].Data, &seller); err != nil || seller.Pending != nil ||
			!slices.Contains(seller.Current.Tags, "夜景摄影") || !reflect.DeepEqual(seller.Preview, seller.Current) {
			t.Fatal(seller, err)
		}
		beijing := time.FixedZone("北京时间", 8*60*60)
		if !slices.ContainsFunc(seller.Current.Availabilities, func(slot calendar.Availability) bool {
			return slot.ID > 0 && slot.StartAt.In(beijing).Hour() == 19 && slot.EndAt.Sub(slot.StartAt) == time.Hour
		}) {
			t.Fatal("missing saved evening slot", seller.Current.Availabilities)
		}
	})
}
