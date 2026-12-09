package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/testfixture"
	tm "time-trading-server/internal/trademanagement"
)

const managementPath = "/api/trade-management"

func tradeGet[T any](t *testing.T, h http.Handler, who *http.Cookie, path string) T {
	t.Helper()
	return chatJSON[T](t, profileRequest(h, "GET", managementPath+path, "", who, ""), 200)
}

func TestTradeManagementPublishedContractAndPaidHistory(t *testing.T) {
	h, db := bookingConsoleRouter(t)
	buyer, buyerID := profileAccount(t, h, "trade-buyer@example.test")
	if err := testfixture.ReadyFile(t.Context(), db, buyerID, "trade", "intro"); err != nil {
		t.Fatal(err)
	}
	seller, sellerID := profileAccount(t, h, "trade-seller@example.test")
	outsider, _ := profileAccount(t, h, "trade-other@example.test")
	enableTestCalendar(t, h, seller)
	start := futureWindow().StartAt
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(90 * time.Minute)}
	expectAvailability(t, profileRequest(h, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
	draft := readBuyRequest(t, callBuyRequest(h, "POST", "", contractBody("创业 咨询", slot), buyer), 201)
	id := fmt.Sprintf("/%d", draft.ID)
	path := "/buy-requests" + id
	for _, route := range []string{"/bookings", "/summary", "/buy-requests", path} {
		expectAuthError(t, profileRequest(h, "GET", managementPath+route, "", nil, ""), 401, "unauthorized")
	}
	expectAuthError(t, profileRequest(h, "GET", managementPath+path, "", buyer, ""), 404, "buy_request_not_found")
	payload := fmt.Sprintf(`{"buy_request_id":%d,"seller_id":%d,"start_at":%q,"end_at":%q,"price_cents":135000,"title":"和创业者聊 90 分钟"}`, draft.ID, sellerID, start.Format(time.RFC3339), slot.EndAt.Format(time.RFC3339))
	expectAuthError(t, profileRequest(h, "POST", bookingsPath, "{"+strings.SplitN(payload, ",", 2)[1], buyer, ""), 400, "invalid_request")
	expectAuthError(t, profileRequest(h, "POST", bookingsPath, payload, buyer, ""), 404, "booking_not_found")
	readBuyRequest(t, callBuyRequest(h, "PATCH", id, `{"expected_total_price_cents":120000,"duration_minutes":90,"counterparty_requirements":"有创业经验","private_notes":"只告诉经纪人","attachment_file_ids":["intro"]}`, buyer), 200)
	readBuyRequest(t, callBuyRequest(h, "POST", id+"/publish", "", buyer), 200)
	for _, who := range []*http.Cookie{seller, outsider} {
		expectAuthError(t, profileRequest(h, "GET", managementPath+path, "", who, ""), 404, "buy_request_not_found")
		if p := tradeGet[tm.Page[tm.RequestCard]](t, h, who, "/buy-requests"); p.TotalCount != 0 || p.Items == nil {
			t.Fatal(p)
		}
	}
	expectAuthError(t, profileRequest(h, "POST", bookingsPath, payload, outsider, ""), 404, "booking_not_found")
	first := expectHTTPBooking(t, profileRequest(h, "POST", bookingsPath, payload, buyer, ""), 201, booking.Negotiating)
	checkCard := func(who *http.Cookie, role string, peer int64, status, action string) tm.BookingCard {
		t.Helper()
		page := tradeGet[tm.Page[tm.BookingCard]](t, h, who, "/bookings?role="+role)
		if page.TotalCount != 1 || len(page.Items) != 1 {
			t.Fatal(page)
		}
		c := page.Items[0]
		actual := ""
		if c.MyAction != nil {
			actual = *c.MyAction
		}
		if c.ID != first.ID || c.BuyRequestID != draft.ID || c.Counterparty.UserID != peer || c.Status != status || actual != action || c.Role != role {
			t.Fatal(c)
		}
		return c
	}
	checkCard(buyer, "buyer", sellerID, "negotiating", "respond")
	checkCard(seller, "seller", buyerID, "negotiating", "respond")
	signed := signFirst(t, h, seller, first)
	checkCard(seller, "seller", buyerID, "negotiating", "")
	checkCard(buyer, "buyer", sellerID, "negotiating", "respond")
	held := expectHTTPBooking(t, profileRequest(h, "POST", fmt.Sprintf("%s/%d/contract-versions/1/accept", bookingsPath, first.ID), versionBody(signed.Version), buyer, ""), 200, booking.AwaitingPayment)
	checkCard(buyer, "buyer", sellerID, "awaiting_payment", "pay")
	checkCard(seller, "seller", buyerID, "awaiting_payment", "")
	paid := simulateBookingPayment(t, h, buyer, held)
	chats := conversation.NewService(db)
	for i := range 2 {
		if _, err := chats.Send(t.Context(), conversation.Actor{UserID: sellerID}, *paid.ChatConversationID, conversation.SendInput{ClientMessageID: fmt.Sprintf("update-%d", i), Text: "到时见"}); err != nil {
			t.Fatal(err)
		}
	}
	card := checkCard(buyer, "buyer", sellerID, "scheduled", "")
	if card.UnreadCount != 2 || !card.IsFinal || card.TotalPriceCents != 135000 || card.HourlyRateCents != 90000 || card.DurationMinutes != 90 {
		t.Fatal(card)
	}
	d := tradeGet[tm.Detail](t, h, buyer, path)
	if !d.Matching.Open || d.Matching.SlotsUsed != 1 || d.Matching.SlotsLimit != 3 || d.BuyRequest.Status != "in_progress" || d.Progress.Stage != "booked" || d.Progress.FirstPaidAt == nil || d.Progress.FirstVersionAt == nil || d.Outcome != nil || d.Actions.Primary == nil || *d.Actions.Primary != "end_request" || len(d.Actions.CancelableBookingIDs) != 0 || !reflect.DeepEqual(d.Bookings, []tm.BookingCard{card}) {
		t.Fatal(d)
	}
	if d.Contract.ExpectedTotalPriceCents != 120000 || d.Contract.HourlyRateCents == nil || *d.Contract.HourlyRateCents != 80000 || d.Contract.BrokerOnly.PrivateNotes == nil || *d.Contract.BrokerOnly.PrivateNotes != "只告诉经纪人" || len(d.Contract.Attachments) != 1 {
		t.Fatal(d.Contract)
	}
	for _, who := range []*http.Cookie{seller, buyer} {
		resp := profileRequest(h, "GET", managementPath+"/bookings", "", who, "")
		if strings.Contains(resp.Body.String(), "只告诉经纪人") || strings.Contains(resp.Body.String(), "counterparty_requirements") {
			t.Fatal(resp.Body)
		}
	}
	getSummary := func(role string) tm.Summary { return tradeGet[tm.Summary](t, h, buyer, "/summary?role="+role) }
	total := getSummary("buyer")
	if total.AttentionCount != 1 || total.Bookings.Counts["booked"] != 1 || total.Bookings.Totals.Booked.AmountCents != 135000 || total.BuyRequests.Totals.Active.AmountCents.Int64() != 120000 || total.BuyRequests.Totals.Booked.Minutes != 90 {
		t.Fatal(total)
	}
	otherRole := getSummary("seller")
	if otherRole.AttentionCount != 1 || otherRole.Bookings.Counts["booked"] != 0 || !reflect.DeepEqual(total.BuyRequests, otherRole.BuyRequests) {
		t.Fatal(otherRole)
	}
	page, err := chats.Messages(t.Context(), conversation.Actor{UserID: buyerID}, *paid.ChatConversationID, conversation.MessageFilter{Limit: 20})
	if err != nil || len(page.Items) != 2 {
		t.Fatal(err)
	}
	if card := checkCard(buyer, "buyer", sellerID, "scheduled", ""); card.UnreadCount != 2 {
		t.Fatal(card)
	}
	chatJSON[map[string]int64](t, chatRequest(h, "PUT", fmt.Sprintf("%s/%d/read", chatsPath, *paid.ChatConversationID), fmt.Sprintf(`{"last_read_message_id":%d}`, page.Items[1].ID), buyer), 200)
	if card := checkCard(buyer, "buyer", sellerID, "scheduled", ""); card.UnreadCount != 0 {
		t.Fatal(card)
	}
	expectHTTPCancellation(t, profileRequest(h, "POST", fmt.Sprintf("%s/%d/cancel", bookingsPath, paid.ID), versionBody(paid.Version), buyer, ""), paid)
	d = tradeGet[tm.Detail](t, h, buyer, path)
	if d.BuyRequest.Status != "matching" || d.Matching.SlotsUsed != 0 || len(d.Bookings) != 1 || d.Bookings[0].Status != "cancelled" {
		t.Fatal(d)
	}
	total = getSummary("buyer")
	if total.Bookings.Counts["ended"] != 1 || total.Bookings.Counts["booked"] != 0 || total.Bookings.Totals.Booked.AmountCents != 135000 || total.BuyRequests.Totals.Booked.AmountCents != 135000 || total.AttentionCount != 0 {
		t.Fatal(total)
	}
	expectAuthError(t, callBuyRequest(h, "DELETE", id, "", buyer), 409, "buy_request_published")
}

func TestTradeManagementFiltersAndCursor(t *testing.T) {
	h, _ := authRouter(t, false)
	buyer, _ := profileAccount(t, h, "paging-buyer@example.test")
	other, _ := profileAccount(t, h, "paging-other@example.test")
	seller, sellerID := profileAccount(t, h, "paging-seller@example.test")
	enableTestCalendar(t, h, seller)
	var ids []int64
	start := futureWindow().StartAt
	for i, title := range []string{"交易甲", "交易乙", "独立主题"} {
		from := start.Add(time.Duration(i) * time.Hour)
		slot := calendar.Slot{StartAt: from, EndAt: from.Add(time.Hour)}
		expectAvailability(t, profileRequest(h, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
		r := readBuyRequest(t, callBuyRequest(h, "POST", "", contractBody(title, slot), buyer), 201)
		readBuyRequest(t, callBuyRequest(h, "POST", fmt.Sprintf("/%d/publish", r.ID), "", buyer), 200)
		in := fmt.Sprintf(`{"buy_request_id":%d,"seller_id":%d,"title":%q,"price_cents":5000,"start_at":%q,"end_at":%q}`, r.ID, sellerID, title, from.Format(time.RFC3339), slot.EndAt.Format(time.RFC3339))
		expectHTTPBooking(t, profileRequest(h, "POST", bookingsPath, in, buyer, ""), 201, booking.Negotiating)
		ids = append(ids, r.ID)
	}
	for _, path := range []string{"/bookings", "/buy-requests"} {
		query := path + "?sort=scheduled&q=" + url.QueryEscape("交易") + "&limit=1"
		type card struct {
			ID    int64
			Title string
		}
		p := tradeGet[tm.Page[card]](t, h, buyer, query)
		if p.TotalCount != 2 || len(p.Items) != 1 || p.Items[0].Title != "交易甲" || p.NextCursor == nil {
			t.Fatal(p)
		}
		cursor := "&cursor=" + url.QueryEscape(*p.NextCursor)
		p = tradeGet[tm.Page[card]](t, h, buyer, query+cursor)
		if p.TotalCount != 2 || len(p.Items) != 1 || p.Items[0].Title != "交易乙" || p.NextCursor != nil {
			t.Fatal(p)
		}
		for _, scope := range []struct {
			who   *http.Cookie
			query string
		}{{other, query}, {buyer, path + "?sort=updated"}, {buyer, path + "?sort=scheduled"}} {
			expectAuthError(t, profileRequest(h, "GET", managementPath+scope.query+cursor, "", scope.who, ""), 400, "invalid_request")
		}
	}
	p := tradeGet[tm.Page[tm.RequestCard]](t, h, buyer, "/buy-requests?sort=scheduled&group=in_progress")
	if len(p.Items) != 3 || !slices.Equal(ids, []int64{p.Items[0].ID, p.Items[1].ID, p.Items[2].ID}) || p.Items[0].Counterparties[0].UserID != sellerID {
		t.Fatal(p)
	}
	zero := tradeGet[tm.Page[tm.BookingCard]](t, h, buyer, "/bookings?group=ended")
	if zero.TotalCount != 0 || zero.Items == nil || zero.NextCursor != nil {
		t.Fatal(zero)
	}
	totals := tradeGet[tm.Summary](t, h, buyer, "/summary")
	if totals.BuyRequests.Totals.Active.UnknownDurationCount != 3 || totals.Bookings.Counts["negotiating"] != 3 || totals.Bookings.Totals.Negotiating.Minutes != 180 {
		t.Fatal(totals)
	}
	for _, path := range []string{"/summary?q=x", "/bookings?group=in_progress", "/buy-requests?role=seller", "/bookings?limit=51", "/bookings?role=seller&role=buyer", "/buy-requests?sort=priority", "/buy-requests/0"} {
		expectAuthError(t, profileRequest(h, "GET", managementPath+path, "", buyer, ""), 400, "invalid_request")
	}
}
