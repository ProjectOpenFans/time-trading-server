package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"time-trading-server/internal/a2a"
	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/llm"
	tm "time-trading-server/internal/trademanagement"
)

type openBrokerModel struct {
	brokerModel
	gateCalls, angleCalls int
}

func (m *openBrokerModel) Complete(ctx context.Context, r llm.Request) (llm.Result, error) {
	var msg struct{ Content string }
	if err := json.Unmarshal(r.Messages[len(r.Messages)-1], &msg); err != nil {
		return llm.Result{}, err
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal([]byte(msg.Content), &in); err != nil {
		return llm.Result{}, err
	}
	if in["side"] != nil {
		return m.brokerModel.Complete(ctx, r)
	}
	var output string
	switch {
	case in["slots"] != nil:
		m.gateCalls++
		output = `{"pass":true,"reading":"可以洽谈","lead":"摄影"}`
	case in["seller"] != nil:
		m.angleCalls++
		output = `{"open":false,"why":"卖家的公开标签是摄影。"}`
	default:
		return llm.Result{}, fmt.Errorf("unexpected matching call")
	}
	raw, err := json.Marshal(map[string]string{"role": "assistant", "content": output})
	return llm.Result{Choices: []llm.Choice{{Message: raw, FinishReason: llm.FinishStop}}}, err
}

func TestOpenBuyRequestPublicationToSharedContract(t *testing.T) {
	for _, entry := range []string{"http", "conversation"} {
		t.Run(entry, func(t *testing.T) {
			h, _, db := conversationRouter(t)
			buyer, _ := profileAccount(t, h, "buyer@example.test")
			seller, sellerID := profileAccount(t, h, "seller@example.test")
			slot := sampleListingRequest().Availabilities[0].Slot
			listing := sampleListingRequest()
			listing.Availabilities = []calendar.AvailabilityInput{{Slot: slot}}
			if entry == "http" {
				createTestListing(t, h, seller, listing)
			}
			d, room := createOwnedConversation(t, h, conversation.BuyRequest, buyer)
			id := conversationDraft(t, d).ID
			path := fmt.Sprintf("/%d", id)
			readBuyRequest(t, callBuyRequest(h, "PATCH", path, `{"title":"点评摄影作品","details":"线上点评两份作品","private_notes":"只给买家","meeting_mode":"online"}`, buyer), 200)
			chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", room+"/actions", `{"client_action_id":"budget","action":"confirm_pricing","data":{"expected_total_price_cents":60000}}`, buyer), 200)
			panel := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", room+"/actions", fmt.Sprintf(`{"client_action_id":"time","action":"confirm_time","data":{"time_windows":[%s]}}`, listingJSON(t, slot)), buyer), 200)
			for range 2 {
				if entry == "http" {
					readBuyRequest(t, callBuyRequest(h, "POST", path+"/publish", "", buyer), 200)
				} else {
					body := fmt.Sprintf(`{"client_action_id":"publish","action":"publish_buy_request","data":{"expected_version":%q}}`, panel.PinnedCards[0].Version)
					chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", room+"/actions", body, buyer), 200)
				}
			}
			before := tradeGet[tm.Detail](t, h, buyer, "/buy-requests"+path)
			if before.BuyRequest.Kind != "open" || !before.Matching.Open || len(before.Bookings) != 0 || before.Contract.DurationMinutes != nil {
				t.Fatal(before)
			}
			catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, time.Now))
			if err != nil {
				t.Fatal(err)
			}
			model := &openBrokerModel{brokerModel: brokerModel{start: slot.StartAt}}
			w := a2a.NewWorker(db, agent.NewRuntime(catalog, model), booking.NewService(db, calendar.NewService(db)))
			if entry == "conversation" {
				if worked, err := w.ProcessMatching(t.Context()); err != nil || !worked || model.gateCalls != 0 {
					t.Fatal("initially empty pool", worked, err)
				}
				createTestListing(t, h, seller, listing)
			}
			for _, step := range []func(context.Context) (bool, error){w.ProcessMatching, w.ProcessNext} {
				if worked, err := step(t.Context()); err != nil || !worked {
					t.Fatal(worked, err)
				}
			}
			if worked, err := w.ProcessMatching(t.Context()); err != nil || worked {
				t.Fatal("duplicate scan", worked, err)
			}
			after := tradeGet[tm.Detail](t, h, buyer, "/buy-requests"+path)
			if !after.Matching.Open || after.Matching.SlotsUsed != 1 || after.Matching.SlotsLimit != 3 || len(after.Bookings) != 1 || after.Bookings[0].Counterparty.UserID != sellerID || model.gateCalls != 1 || model.angleCalls != 1 || model.calls != 2 {
				t.Fatal(after, model)
			}
			for _, viewer := range []*http.Cookie{buyer, seller} {
				path := fmt.Sprintf("%s/%d", bookingsPath, after.Bookings[0].ID)
				b := chatJSON[struct{ Booking booking.Detail }](t, chatRequest(h, "GET", path, "", viewer), 200).Booking
				v := b.Contract.Versions[0]
				if v.ProposedBy != booking.Broker || v.AcceptedAt.Buyer != nil || v.AcceptedAt.Seller != nil || len(b.WaitingFor) != 2 {
					t.Fatal(b)
				}
			}
		})
	}
}
