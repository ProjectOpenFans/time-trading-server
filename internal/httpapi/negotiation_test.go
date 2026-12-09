package httpapi

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/testfixture"
)

func TestNegotiationMessageDraftContract(t *testing.T) {
	h, db := bookingConsoleRouter(t)
	buyer, buyerID := profileAccount(t, h, "room-buyer@example.test")
	if err := testfixture.ReadyFile(t.Context(), db, buyerID, "trade", "private-file"); err != nil {
		t.Fatal(err)
	}
	seller, sellerID := profileAccount(t, h, "room-seller@example.test")
	b := negotiateTestBooking(t, h, db, buyer, seller, sellerID)
	bookingPath := fmt.Sprintf("%s/%d", bookingsPath, b.ID)
	detail := func(c *http.Cookie) booking.Detail {
		t.Helper()
		return chatJSON[struct{ Booking booking.Detail }](t, chatRequest(h, "GET", bookingPath, "", c), 200).Booking
	}
	own := detail(buyer).NegotiationConversationID
	if own == 0 || own == detail(seller).NegotiationConversationID {
		t.Fatal(own)
	}
	path := fmt.Sprintf("%s/%d", chatsPath, own)
	expectAuthError(t, chatRequest(h, "GET", path, "", seller), 404, "conversation_not_found")
	expectAuthError(t, chatRequest(h, "GET", path+"/messages?after_id=0", ""), 401, "unauthorized")
	expectAuthError(t, chatRequest(h, "POST", chatsPath, `{"scene":"booking_negotiation"}`, buyer), 400, "invalid_request")
	expectAuthError(t, chatRequest(h, "DELETE", path, "", buyer), 404, "conversation_not_found")
	expectAuthError(t, chatRequest(h, "POST", path+"/actions", `{"client_action_id":"a","action":"publish_buy_request","data":{}}`, buyer), 400, "invalid_request")
	expectAuthError(t, chatRequest(h, "PUT", path+"/read", `{"last_read_message_id":1}`, buyer), 400, "invalid_request")
	input := func(key, context string) string {
		return fmt.Sprintf(`{"client_message_id":%q,"text":"讨论合同","draft_context":%s}`, key, context)
	}
	for _, context := range []string{`{}`, `{"base_version_no":1}`, `{"base_version_no":1,"changes":{"total_price_cents":50}}`, `{"base_version_no":1,"changes":{"title":null}}`, `{"base_version_no":1,"changes":{"location":"甲"}}`, `{"base_version_no":1,"changes":{},"extra":1}`} {
		expectAuthError(t, chatRequest(h, "POST", path+"/messages", input("bad", context), buyer), 400, "invalid_request")
	}
	raw := `{"base_version_no":1,"changes":{"title":"仅我可见","attachment_file_ids":["private-file"]}}`
	first := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", input("msg", raw), buyer), 200)
	swapped := `{"changes":{"attachment_file_ids":["private-file"],"title":"仅我可见"},"base_version_no":1}`
	replay := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", input("msg", swapped), buyer), 200)
	if replay.Message.ID != first.Message.ID || first.Reply != nil {
		t.Fatal(first, replay)
	}
	expectAuthError(t, chatRequest(h, "POST", path+"/messages", input("msg", strings.Replace(raw, "仅我可见", "另一个值", 1)), buyer), 409, "message_id_conflict")
	expectAuthError(t, chatRequest(h, "POST", path+"/messages", input("new", strings.Replace(raw, "version_no\":1", "version_no\":2", 1)), buyer), 409, "booking_version_conflict")
	after := detail(seller)
	if after.Revision != b.Version || after.Contract.Versions[0].Terms.Title == "仅我可见" {
		t.Fatal(after)
	}
	held := finalizeTestBooking(t, h, buyer, seller, b)
	expectAuthError(t, chatRequest(h, "POST", path+"/messages", input("held", raw), buyer), 409, "invalid_booking_state")
	paid := simulateBookingPayment(t, h, buyer, held)
	shared := fmt.Sprintf("%s/%d", chatsPath, *paid.ChatConversationID)
	expectAuthError(t, chatRequest(h, "POST", shared+"/messages", input("shared", raw), buyer), 400, "invalid_request")
	expectAuthError(t, chatRequest(h, "POST", path+"/messages", testMessage, buyer), 409, "conversation_read_only")
	if got := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", input("msg", raw), buyer), 200); got.Message.ID != first.Message.ID {
		t.Fatal(got)
	}
}
