package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/a2a"
	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/testfixture"
	tm "time-trading-server/internal/trademanagement"
)

type brokerModel struct {
	start time.Time
	calls int
}

func (m *brokerModel) Complete(_ context.Context, r llm.Request) (llm.Result, error) {
	m.calls++
	payload := map[string]any{"assessment": "私有评估", "choice": "accept", "message": "同意这个方案。"}
	if m.calls == 1 {
		payload["choice"] = "propose"
		payload["message"] = "我们逐张点评两份作品，25分钟后总结。"
		payload["contract"] = map[string]any{"title": "点评两份作品", "details": "逐张点评，最后给出一份清单。", "duration_minutes": 25, "hourly_rate_cents": 10000, "location_mode": "online", "start_at": m.start.Format(time.RFC3339)}
	}
	content, err := json.Marshal(payload)
	if err != nil {
		return llm.Result{}, err
	}
	msg, err := json.Marshal(map[string]string{"role": "assistant", "content": string(content)})
	return llm.Result{Choices: []llm.Choice{{Message: msg, FinishReason: llm.FinishStop}}}, err
}

func TestDirectedPublishAgreementAndPublicTranscript(t *testing.T) {
	for _, via := range []string{"http", "conversation"} {
		t.Run(via, func(t *testing.T) {
			h, _, db := conversationRouter(t)
			buyer, buyerID := profileAccount(t, h, "buy@example.test")
			seller, sellerID := profileAccount(t, h, "sell@example.test")
			outsider, _ := profileAccount(t, h, "other@example.test")
			enableTestCalendar(t, h, seller)
			day := time.Now().UTC().AddDate(0, 0, 3)
			at := time.Date(day.Year(), day.Month(), day.Day(), 4, 0, 0, 0, time.UTC)
			slot := calendar.Slot{StartAt: at, EndAt: at.Add(time.Hour)}
			expectAvailability(t, profileRequest(h, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
			d, room := createOwnedConversation(t, h, conversation.BuyRequest, buyer)
			id := conversationDraft(t, d).ID
			ctx := t.Context()
			if err := testfixture.ReadyFile(ctx, db, buyerID, "trade", "trade-photo"); err != nil {
				t.Fatal(err)
			}
			path := fmt.Sprintf("/%d", id)
			body := fmt.Sprintf(`{"target_user_id":%d,"title":"咨询","details":"讨论三张作品","private_notes":"这条只给买家经纪人看","meeting_mode":"online","attachment_file_ids":["trade-photo"]}`, sellerID)
			readBuyRequest(t, callBuyRequest(h, "PATCH", path, body, buyer), 200)
			chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", room+"/actions", `{"client_action_id":"price","action":"confirm_pricing","data":{"hourly_rate_cents":10000,"duration_minutes":25}}`, buyer), 200)
			panel := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", room+"/actions", fmt.Sprintf(`{"client_action_id":"time","action":"confirm_time","data":{"time_windows":[%s]}}`, listingJSON(t, slot)), buyer), 200)
			if via == "http" {
				readBuyRequest(t, callBuyRequest(h, "POST", path+"/publish", "", buyer), 200)
			} else {
				action := fmt.Sprintf(`{"client_action_id":"publish","action":"publish_buy_request","data":{"expected_version":%q}}`, panel.PinnedCards[0].Version)
				for range 2 {
					chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", room+"/actions", action, buyer), 200)
				}
			}
			retryPath := "/api/buy-requests" + path + "/reissue"
			req := `{"client_request_id":"again"}`
			expectAuthError(t, chatRequest(h, "POST", retryPath, req), 401, "unauthorized")
			expectAuthError(t, chatRequest(h, "POST", retryPath, req, seller), 404, "buy_request_not_found")
			expectAuthError(t, chatRequest(h, "POST", retryPath, req, buyer), 409, "buy_request_not_reissuable")
			before := tradeGet[tm.Detail](t, h, buyer, "/buy-requests"+path)
			if !before.Matching.Open || len(before.Bookings) != 0 {
				t.Fatal(before)
			}
			catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, time.Now))
			if err != nil {
				t.Fatal(err)
			}
			client := &brokerModel{start: at}
			worker := a2a.NewWorker(db, agent.NewRuntime(catalog, client), booking.NewService(db, calendar.NewService(db)))
			for _, want := range []bool{true, false} {
				worked, err := worker.ProcessNext(ctx)
				if err != nil || worked != want {
					t.Fatal(worked, err)
				}
			}
			after := tradeGet[tm.Detail](t, h, buyer, "/buy-requests"+path)
			if after.Matching.Open || len(after.Bookings) != 1 || after.BuyRequest.Status != "in_progress" || client.calls != 2 {
				t.Fatal(after, client.calls)
			}
			card := after.Bookings[0]
			bp := fmt.Sprintf("%s/%d", bookingsPath, card.ID)
			full := chatJSON[struct{ Booking booking.Detail }](t, chatRequest(h, "GET", bp, "", seller), 200).Booking
			v := full.Contract.Versions[0]
			if len(full.WaitingFor) != 2 || v.AcceptedAt.Buyer != nil || v.AcceptedAt.Seller != nil || v.ProposedBy != booking.Broker || v.Terms.TotalPriceCents != 4167 || len(v.Terms.Attachments) != 1 || v.Terms.Attachments[0].FileID != "trade-photo" {
				t.Fatal(full)
			}
			transcript := bp + "/a2a-transcript"
			var expected string
			for _, cookie := range []*http.Cookie{buyer, seller} {
				res := chatRequest(h, "GET", transcript, "", cookie)
				data := chatJSON[struct{ Messages []map[string]any }](t, res, 200)
				if len(data.Messages) != 2 || len(data.Messages[0]) != 5 || data.Messages[0]["side"] != "buyer" || data.Messages[1]["side"] != "seller" || strings.Contains(res.Body.String(), "私有") || strings.Contains(res.Body.String(), "只给买家") || expected != "" && expected != res.Body.String() {
					t.Fatal(res.Body)
				}
				expected = res.Body.String()
			}
			for _, p := range []string{transcript, bookingsPath + "/99999/a2a-transcript"} {
				expectAuthError(t, chatRequest(h, "GET", p, "", outsider), 404, "booking_not_found")
			}
			expectAuthError(t, chatRequest(h, "GET", transcript, ""), 401, "unauthorized")
			expectAuthError(t, chatRequest(h, "POST", bookingsPath, "{}", buyer), 405, "method_not_allowed")
		})
	}
}
