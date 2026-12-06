package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sqlite"
	"time-trading-server/internal/trademanagement"
)

func TestFulfillmentHTTPContract(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "trade.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	accounts := auth.NewService(db)
	cal := calendar.NewServiceWithClock(db, clock)
	bookings := booking.NewServiceWithClock(db, cal, clock)
	router := NewRouter(db, accounts, profile.NewService(db), cal, bookings, buyrequest.NewServiceWithClock(db, cal, clock), false)
	RegisterConsolePayment(router, accounts, bookings)
	buyer, _ := profileAccount(t, router, "flowbuyer@example.com")
	seller, sellerID := profileAccount(t, router, "flowseller@example.com")
	other, _ := profileAccount(t, router, "otherbuyer@example.com")
	enableTestCalendar(t, router, seller)
	start := now.Truncate(time.Minute).Add(72 * time.Hour)
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
	initial := expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, buyer, sellerID, slot), buyer, ""), 201, booking.Negotiating)
	path := fmt.Sprintf("%s/%d", bookingsPath, initial.ID)
	run := func(suffix, body string, cookie *http.Cookie, status int) booking.Detail {
		t.Helper()
		r := profileRequest(router, "POST", path+suffix, body, cookie, "")
		var out struct{ Booking booking.Detail }
		if r.Code != status || json.Unmarshal(r.Body.Bytes(), &out) != nil || out.Booking.ID != initial.ID {
			t.Fatalf("%s: %d %s", suffix, r.Code, r.Body)
		}
		return out.Booking
	}
	for _, suffix := range []string{"/accept", "/reject", "/offers"} {
		expectAuthError(t, profileRequest(router, "POST", path+suffix, "{}", buyer, ""), 404, "not_found")
	}
	run("/contract-versions/1/accept", versionBody(1), seller, 200)
	run("/contract-versions/1/accept", versionBody(2), buyer, 200)
	simulateBookingPayment(t, router, buyer, httpBooking{Summary: booking.Summary{ID: initial.ID, Version: 3}})
	reqPath := fmt.Sprintf("/api/trade-management/buy-requests/%d", initial.BuyRequestID)
	r := profileRequest(router, "GET", reqPath, "", buyer, "")
	var req trademanagement.Detail
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &req) != nil {
		t.Fatal(r.Body)
	}
	match := fmt.Sprintf("/api/buy-requests/%d/matching", initial.BuyRequestID)
	body := fmt.Sprintf(`{"expected_revision":%d,"stop_matching":true,"cancel_booking_ids":[]}`, req.BuyRequest.Revision)
	expectAuthError(t, profileRequest(router, "PATCH", match, body, nil, ""), 401, "unauthorized")
	if response := profileRequest(router, "PATCH", match, body, buyer, ""); response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &req) != nil || req.Matching.Open {
		t.Fatal(response.Body)
	}
	expectAuthError(t, profileRequest(router, "PATCH", match, body, buyer, ""), 409, "buy_request_revision_conflict")
	now = start
	open := `{"expected_revision":4,"reason":"服务提早结束","allocation":{"buyer_refund_cents":10000}}`
	expectAuthError(t, profileRequest(router, "POST", path+"/dispute", open, nil, ""), 401, "unauthorized")
	expectAuthError(t, profileRequest(router, "POST", path+"/dispute", open, other, ""), 404, "booking_not_found")
	expectAuthError(t, profileRequest(router, "POST", path+"/dispute", open, seller, ""), 403, "forbidden")
	expectAuthError(t, profileRequest(router, "POST", path+"/dispute", open, buyer, "https://other.example"), 403, "cross_origin_denied")
	for _, allocation := range []string{
		`{}`, `{"buyer_refund_cents":null}`, `{"buyer_refund_cents":null,"buyer_refund_bps":0}`,
		`{"buyer_refund_bps":0.5}`, `{"seller_payout_cents":20}`,
	} {
		body := fmt.Sprintf(`{"expected_revision":4,"reason":"服务提早结束","allocation":%s}`, allocation)
		expectAuthError(t, profileRequest(router, "POST", path+"/dispute", body, buyer, ""), 400, "invalid_request")
	}
	d := run("/dispute", open, buyer, 201)
	if d.Status != "disputed" || d.WaitingFor[0] != booking.Seller || d.NextDeadline.Kind != "dispute_response" || d.Settlement != nil {
		t.Fatal(d)
	}
	d = run("/dispute/proposals", `{"expected_revision":5,"allocation":{"buyer_refund_bps":2500}}`, seller, 201)
	if len(d.Dispute.Proposals) != 2 || d.Dispute.Proposals[1].BuyerRefundCents != 5000 || d.WaitingFor[0] != booking.Buyer {
		t.Fatal(d)
	}
	expectAuthError(t, profileRequest(router, "POST", path+"/dispute/proposals/1/accept", versionBody(6), buyer, ""), 409, "booking_version_conflict")
	d = run("/dispute/settle-equally", versionBody(6), buyer, 200)
	if d.Status != "settled" || d.Settlement.Basis != "equal_split" || d.Settlement.SellerPayoutCents != 10000 || d.ChatClosesAt == nil {
		t.Fatal(d)
	}
	key := `{"client_request_id":"same-click"}`
	var id int64
	for _, status := range []int{201, 200} {
		resp := profileRequest(router, "POST", path+"/rebook", key, buyer, "")
		var out struct {
			ID int64 `json:"buy_request_id"`
		}
		if resp.Code != status || json.Unmarshal(resp.Body.Bytes(), &out) != nil || out.ID <= 0 || id != 0 && out.ID != id {
			t.Fatal(resp.Body)
		}
		id = out.ID
	}
	resp := profileRequest(router, "DELETE", fmt.Sprintf("/api/buy-requests/%d", id), "", buyer, "")
	if resp.Code != 204 {
		t.Fatal(resp.Code, resp.Body)
	}
	expectAuthError(t, profileRequest(router, "POST", path+"/rebook", key, buyer, ""), 410, "rebook_draft_deleted")
}
