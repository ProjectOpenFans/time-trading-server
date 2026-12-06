package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/testfixture"
)

const bookingsPath = "/api/bookings"

func bookingConsoleRouter(t *testing.T) (http.Handler, *sql.DB) {
	t.Helper()
	router, db := authRouter(t, false)
	RegisterConsolePayment(router.(*gin.Engine), auth.NewService(db), booking.NewService(db, calendar.NewService(db)))
	return router, db
}

func simulateBookingPayment(t *testing.T, router http.Handler, buyer *http.Cookie, held booking.Booking) booking.Booking {
	t.Helper()
	path := fmt.Sprintf("/api-console/bookings/%d/simulate-payment", held.ID)
	return expectHTTPBooking(t, profileRequest(router, "POST", path, versionBody(held.Version), buyer, ""), 200, booking.Accepted)
}

func contractBody(title string, slot calendar.Slot) string {
	return fmt.Sprintf(`{"title":%q,"details":"就约定主题交流","meeting_mode":"online","expected_total_price_cents":20000,"time_windows":[{"start_at":%q,"end_at":%q}]}`, title, slot.StartAt.Format(time.RFC3339), slot.EndAt.Format(time.RFC3339))
}
func futureWindow() calendar.Slot {
	start := time.Now().UTC().Truncate(time.Hour).Add(72 * time.Hour)
	return calendar.Slot{StartAt: start, EndAt: start.Add(3 * time.Hour)}
}
func bookingBody(t *testing.T, h http.Handler, buyer *http.Cookie, seller int64, slot calendar.Slot) string {
	t.Helper()
	r := readBuyRequest(t, callBuyRequest(h, "POST", "", contractBody("咨询委托", slot), buyer), 201)
	readBuyRequest(t, callBuyRequest(h, "POST", fmt.Sprintf("/%d/publish", r.ID), "", buyer), 200)
	price := int64(20000)
	minutes := int64(slot.EndAt.Sub(slot.StartAt) / time.Minute)
	if price*60%minutes != 0 {
		price = minutes * 300
	}
	return fmt.Sprintf(`{"buy_request_id":%d,"seller_id":%d,"start_at":%q,"end_at":%q,"price_cents":%d,"title":"  咨询  "}`, r.ID, seller, slot.StartAt.Format(time.RFC3339Nano), slot.EndAt.Format(time.RFC3339Nano), price)
}
func signFirst(t *testing.T, h http.Handler, who *http.Cookie, b booking.Booking) booking.Booking {
	t.Helper()
	return expectHTTPBooking(t, profileRequest(h, "POST", fmt.Sprintf("%s/%d/accept", bookingsPath, b.ID), versionBody(b.Version), who, ""), 200, booking.Pending)
}

func offerBody(version int64, slot calendar.Slot, price int64, title string) string {
	return fmt.Sprintf(`{"expected_version":%d,"start_at":%q,"end_at":%q,"price_cents":%d,"title":%q}`,
		version, slot.StartAt.Format(time.RFC3339Nano), slot.EndAt.Format(time.RFC3339Nano), price, title)
}

func versionBody(version int64) string {
	return fmt.Sprintf(`{"expected_version":%d}`, version)
}

func offerJSON(o booking.Offer) map[string]any {
	return map[string]any{
		"offer_no": o.OfferNo, "proposer_role": o.ProposerRole, "proposer_no": o.ProposerNo,
		"start_at": o.StartAt.UTC(), "end_at": o.EndAt.UTC(), "price_cents": o.PriceCents,
		"title": o.Title, "created_at": o.CreatedAt.UTC().Truncate(time.Second),
	}
}

func expectHTTPBooking(t *testing.T, resp *httptest.ResponseRecorder, code int, status booking.Status) booking.Booking {
	t.Helper()
	var body struct {
		Booking booking.Booking `json:"booking"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	b := body.Booking
	if resp.Code != code || b.Status != status || b.ID <= 0 || b.BuyerID <= 0 || b.SellerID <= 0 || b.CreatedAt.IsZero() || b.UpdatedAt.IsZero() {
		t.Fatalf("booking = %d %s, want %d %s", resp.Code, resp.Body.String(), code, status)
	}
	if len(b.Offers) == 0 || b.LatestOffer != b.Offers[len(b.Offers)-1] {
		t.Fatalf("latest offer and history differ: %+v", b)
	}
	counts := map[booking.Role]int{booking.Buyer: 0, booking.Seller: 0}
	history := make([]map[string]any, len(b.Offers))
	for i, o := range b.Offers {
		if o.ProposerRole != booking.Broker {
			counts[o.ProposerRole]++
		} else if i != 0 {
			t.Fatal("broker proposed a later version")
		}
		if o.OfferNo != i+1 || o.ProposerNo != counts[o.ProposerRole] || o.CreatedAt.IsZero() {
			t.Fatalf("offer at position %d = %+v", i, o)
		}
		history[i] = offerJSON(o)
	}
	version := int64(len(b.Offers))
	if len(b.Offers) == 1 {
		if b.BuyerAccepted {
			version++
		}
		if b.SellerAccepted {
			version++
		}
	} else if b.BuyerAccepted && b.SellerAccepted {
		version++
	}
	var awaiting any
	switch status {
	case booking.Pending:
		if b.BuyerAccepted {
			awaiting = booking.Seller
		} else if b.SellerAccepted {
			awaiting = booking.Buyer
		}
	case booking.AwaitingPayment, booking.Accepted:
		if !b.BuyerAccepted || !b.SellerAccepted {
			t.Fatal("missing signatures", b)
		}
		if status == booking.Accepted {
			version++
		}
	case booking.Rejected:
		version++
	}
	if b.BuyRequestID <= 0 || b.Version != version || (code == 201 && len(b.Offers) == 1 && (b.Version != 1 || b.BuyerAccepted || b.SellerAccepted)) {
		t.Fatalf("invalid initial contract or revision: %+v", b)
	}
	want := map[string]any{
		"id": b.ID, "buyer_id": b.BuyerID, "seller_id": b.SellerID, "status": status, "version": b.Version, "buy_request_id": b.BuyRequestID, "buyer_accepted": b.BuyerAccepted, "seller_accepted": b.SellerAccepted,
		"offers": history, "latest_offer": history[len(history)-1], "offers_used": counts, "awaiting_role": awaiting,
		"created_at": b.CreatedAt.UTC().Truncate(time.Second), "updated_at": b.UpdatedAt.UTC().Truncate(time.Second),
	}
	if status == booking.Accepted {
		if b.ChatConversationID == nil {
			t.Fatal("paid booking missing chat")
		}
		want["chat_conversation_id"] = *b.ChatConversationID
	}
	if status == booking.AwaitingPayment {
		deadline := b.UpdatedAt.Add(24 * time.Hour)
		if b.LatestOffer.StartAt.Before(deadline) {
			deadline = b.LatestOffer.StartAt
		}
		if b.PaymentDueAt == nil || !b.PaymentDueAt.Truncate(time.Second).Equal(deadline) || b.PaymentDueAt.After(b.LatestOffer.StartAt) {
			t.Fatalf("payment deadline = %v, want %v to the second", b.PaymentDueAt, deadline)
		}
		want["payment_due_at"] = b.PaymentDueAt.UTC()
	}
	expectCalendarJSON(t, resp, code, map[string]any{"booking": want})
	return b
}

func expectHTTPCancellation(t *testing.T, resp *httptest.ResponseRecorder, before booking.Booking) {
	t.Helper()
	var body struct{ Booking booking.Booking }
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Booking.UpdatedAt.Before(before.UpdatedAt) {
		t.Fatalf("cancellation timestamp %v predates %v", body.Booking.UpdatedAt, before.UpdatedAt)
	}
	before.Status = booking.Cancelled
	before.PaymentDueAt = nil
	before.Version++
	before.UpdatedAt = body.Booking.UpdatedAt.UTC().Truncate(time.Second)
	expectCalendarJSON(t, resp, 200, map[string]any{"booking": before})
}

func expectPublicSlots(t *testing.T, router http.Handler, userID int64, window calendar.Slot, slots ...calendar.Slot) {
	t.Helper()
	path := fmt.Sprintf("/api/users/%d/calendar%s", userID, calendarQuery(window.StartAt, window.EndAt))
	if slots == nil {
		slots = []calendar.Slot{}
	}
	expectCalendarJSON(t, profileRequest(router, "GET", path, "", nil, ""), 200, map[string]any{"calendar": map[string]any{
		"user_id": userID, "from": window.StartAt, "to": window.EndAt, "available_slots": slots, "available_minutes": calendar.TotalMinutes(slots),
	}})
}

func expectHTTPBoundBookings(t *testing.T, resp *httptest.ResponseRecorder, want ...booking.Booking) {
	t.Helper()
	var body struct{ Message string }
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil || body.Message == "" {
		t.Fatalf("missing conflict message: %s", resp.Body.String())
	}
	bookings := make([]map[string]any, 0, len(want))
	for _, b := range want {
		o := b.LatestOffer
		bookings = append(bookings, map[string]any{
			"booking_id": b.ID, "buyer_id": b.BuyerID, "title": o.Title, "start_at": o.StartAt, "end_at": o.EndAt,
		})
	}
	expectCalendarJSON(t, resp, 409, map[string]any{"code": "calendar_slot_bound", "message": body.Message, "bookings": bookings})
}

func TestBookingHTTPCalendarFlow(t *testing.T) {
	router, _ := bookingConsoleRouter(t)
	buyer, buyerID := profileAccount(t, router, "buyer@example.com")
	seller, sellerID := profileAccount(t, router, "seller@example.com")
	other, otherID := profileAccount(t, router, "other@example.com")
	enableTestCalendar(t, router, buyer)
	enableTestCalendar(t, router, seller)
	enableTestCalendar(t, router, other)
	start := time.Now().UTC().Truncate(time.Minute).Add(72 * time.Hour)
	open := calendar.Slot{StartAt: start, EndAt: start.Add(3 * time.Hour)}
	slot := calendar.Slot{StartAt: start.Add(time.Hour), EndAt: start.Add(2 * time.Hour)}
	query := calendarQuery(open.StartAt, open.EndAt)
	sellerOpen := expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(open), seller, ""), 201, open)
	expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(open), buyer, ""), 201, open)
	create := func(who *http.Cookie, requested calendar.Slot) booking.Booking {
		t.Helper()
		return expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, who, sellerID, requested), who, ""), 201, booking.Pending)
	}
	initial := calendar.Slot{StartAt: start, EndAt: start.Add(30 * time.Minute)}
	b := create(buyer, initial)
	if b.LatestOffer.Slot != initial || b.LatestOffer.Title != "咨询" || b.LatestOffer.PriceCents != 20000 || b.BuyerID != buyerID || b.SellerID != sellerID {
		t.Fatalf("created = %+v", b)
	}
	otherBooking := signFirst(t, router, other, create(other, slot))
	path := fmt.Sprintf("%s/%d", bookingsPath, b.ID)
	otherPath := fmt.Sprintf("%s/%d", bookingsPath, otherBooking.ID)
	counter := expectHTTPBooking(t, profileRequest(router, "POST", path+"/offers", offerBody(b.Version, slot, 24000, "  最终咨询  "), seller, ""), 201, booking.Pending)
	if counter.LatestOffer.Terms != (booking.Terms{Slot: slot, PriceCents: 24000, Title: "最终咨询"}) || counter.Offers[0] != b.LatestOffer {
		t.Fatalf("counteroffer = %+v", counter)
	}
	expectPublicSlots(t, router, sellerID, open, open)
	expectPublicSlots(t, router, buyerID, open, open)
	parallel := create(buyer, slot)
	expectAuthError(t, profileRequest(router, "POST", path+"/accept", versionBody(b.Version), buyer, ""), 409, "booking_version_conflict")
	accepted := expectHTTPBooking(t, profileRequest(router, "POST", path+"/accept", versionBody(counter.Version), buyer, ""), 200, booking.AwaitingPayment)
	if !reflect.DeepEqual(accepted.Offers, counter.Offers) {
		t.Fatalf("accepted history = %+v", accepted.Offers)
	}
	if read := expectHTTPBooking(t, profileRequest(router, "GET", path, "", buyer, ""), 200, booking.AwaitingPayment); !reflect.DeepEqual(read, accepted) {
		t.Fatalf("detail = %+v, accepted = %+v", read, accepted)
	}
	expectAuthError(t, profileRequest(router, "POST", otherPath+"/accept", versionBody(otherBooking.Version), seller, ""), 409, "seller_calendar_conflict")
	expectHTTPBooking(t, profileRequest(router, "GET", otherPath, "", other, ""), 200, booking.Pending)

	left := calendar.Slot{StartAt: open.StartAt, EndAt: slot.StartAt}
	right := calendar.Slot{StartAt: slot.EndAt, EndAt: open.EndAt}
	expectPublicSlots(t, router, buyerID, open, left, right)
	expectPublicSlots(t, router, sellerID, open, left, right)
	checkEvents := func(who *http.Cookie, want int, status booking.Status) {
		t.Helper()
		resp := profileRequest(router, "GET", ownCalendarPath+query, "", who, "")
		var response struct {
			Calendar calendar.Schedule `json:"calendar"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		events := response.Calendar.Events
		if resp.Code != 200 || events == nil || len(events) != want {
			t.Fatalf("calendar = %d %s", resp.Code, resp.Body.String())
		}
		if want > 0 {
			e := events[0]
			if e.BookingID != b.ID || e.Slot != slot || e.Title != "最终咨询" || e.CreatedAt != accepted.UpdatedAt || e.BookingStatus != string(status) {
				t.Fatalf("event = %+v", e)
			}
		}
	}
	checkEvents(buyer, 1, booking.AwaitingPayment)
	checkEvents(seller, 1, booking.AwaitingPayment)
	checkEvents(other, 0, "")
	var unavailable string
	for _, id := range []int64{sellerID, otherID, 9999} {
		resp := profileRequest(router, "POST", bookingsPath, bookingBody(t, router, buyer, id, slot), buyer, "")
		expectAuthError(t, resp, 409, "slot_unavailable")
		if unavailable != "" && resp.Body.String() != unavailable {
			t.Fatal("response discloses seller calendar or registration")
		}
		unavailable = resp.Body.String()
	}
	expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(open), other, ""), 201, open)
	busyBuyer := expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, buyer, otherID, slot), buyer, ""), 201, booking.Pending)
	expectAuthError(t, profileRequest(router, "POST", fmt.Sprintf("%s/%d/accept", bookingsPath, busyBuyer.ID), versionBody(busyBuyer.Version), other, ""), 409, "buyer_calendar_conflict")
	shorter := calendar.Slot{StartAt: start, EndAt: start.Add(90 * time.Minute)}
	target := fmt.Sprintf("%s/%d", availabilityPath, sellerOpen.ID)
	expectHTTPBoundBookings(t, profileRequest(router, "PUT", target, availabilityBody(shorter), seller, ""), otherBooking, parallel)
	shorter.EndAt = slot.EndAt
	expectAvailability(t, profileRequest(router, "PUT", target, availabilityBody(shorter), seller, ""), 200, shorter)
	paid := simulateBookingPayment(t, router, buyer, accepted)
	checkEvents(buyer, 1, booking.Accepted)
	checkEvents(seller, 1, booking.Accepted)
	expectPublicSlots(t, router, sellerID, open, left)
	expectHTTPCancellation(t, profileRequest(router, "POST", path+"/cancel", versionBody(paid.Version), buyer, ""), paid)
	checkEvents(buyer, 0, "")
	checkEvents(seller, 0, "")
	expectPublicSlots(t, router, buyerID, open, open)
	expectPublicSlots(t, router, sellerID, open, shorter)
	expectHTTPBooking(t, profileRequest(router, "POST", otherPath+"/accept", versionBody(otherBooking.Version), seller, ""), 200, booking.AwaitingPayment)
	expectPublicSlots(t, router, sellerID, open, left)
}

func TestBookingHTTPSellerSlotsStayPublicAfterReschedulingAndRejection(t *testing.T) {
	router, _ := authRouter(t, false)
	buyer, _ := profileAccount(t, router, "offer-buyer@example.com")
	seller, sellerID := profileAccount(t, router, "offer-seller@example.com")
	other, _ := profileAccount(t, router, "offer-other@example.com")
	enableTestCalendar(t, router, seller)
	start := time.Now().UTC().Truncate(time.Minute).Add(72 * time.Hour)
	first := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	second := calendar.Slot{StartAt: start.Add(24 * time.Hour), EndAt: first.EndAt.Add(24 * time.Hour)}
	third := calendar.Slot{StartAt: start.Add(48 * time.Hour), EndAt: first.EndAt.Add(48 * time.Hour)}
	window := calendar.Slot{StartAt: first.StartAt, EndAt: third.EndAt}
	expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(first), seller, ""), 201, first)
	expectAuthError(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, buyer, sellerID, second), buyer, ""), 409, "slot_unavailable")
	b := expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, buyer, sellerID, first), buyer, ""), 201, booking.Pending)
	path := fmt.Sprintf("%s/%d", bookingsPath, b.ID)
	expectAuthError(t, profileRequest(router, "POST", path+"/offers", offerBody(b.Version, second, 22000, "改约"), buyer, ""), 409, "slot_unavailable")
	expectPublicSlots(t, router, sellerID, window, first)

	b = expectHTTPBooking(t, profileRequest(router, "POST", path+"/offers", offerBody(b.Version, second, 22000, "改约"), seller, ""), 201, booking.Pending)
	expectPublicSlots(t, router, sellerID, window, first, second)
	b = expectHTTPBooking(t, profileRequest(router, "POST", path+"/offers", offerBody(b.Version, third, 25000, "再次改约"), seller, ""), 201, booking.Pending)
	expectPublicSlots(t, router, sellerID, window, first, second, third)
	otherBooking := expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, other, sellerID, second), other, ""), 201, booking.Pending)
	otherBooking = signFirst(t, router, other, otherBooking)
	expectHTTPBooking(t, profileRequest(router, "POST", path+"/reject", versionBody(b.Version), buyer, ""), 200, booking.Rejected)
	expectPublicSlots(t, router, sellerID, window, first, second, third)
	expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, other, sellerID, third), other, ""), 201, booking.Pending)

	otherPath := fmt.Sprintf("%s/%d", bookingsPath, otherBooking.ID)
	accepted := expectHTTPBooking(t, profileRequest(router, "POST", otherPath+"/accept", versionBody(otherBooking.Version), seller, ""), 200, booking.AwaitingPayment)
	expectPublicSlots(t, router, sellerID, window, first, third)
	expectHTTPCancellation(t, profileRequest(router, "POST", otherPath+"/cancel", versionBody(accepted.Version), other, ""), accepted)
	expectPublicSlots(t, router, sellerID, window, first, second, third)
}

func seedPastBooking(t *testing.T, db *sql.DB, buyer, seller int64) int64 {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	id, err := testfixture.Booking(ctx, tx, buyer, seller, nil, time.Unix(900, 0), time.Unix(1800, 0), time.Unix(17, 0), "咨询")
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestBookingHTTPAccessAndTransitions(t *testing.T) {
	router, db := bookingConsoleRouter(t)
	buyer, buyerID := profileAccount(t, router, "b@example.com")
	seller, sellerID := profileAccount(t, router, "s@example.com")
	other, otherID := profileAccount(t, router, "o@example.com")
	expired, expiredID := profileAccount(t, router, "expired@example.com")
	enableTestCalendar(t, router, seller)
	if _, err := db.ExecContext(t.Context(), "UPDATE sessions SET expires_at=0 WHERE user_id=?", expiredID); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Minute).Add(8 * time.Hour)
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
	create := func(who *http.Cookie) string {
		t.Helper()
		b := expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, who, sellerID, slot), who, ""), 201, booking.Pending)
		return fmt.Sprintf("%s/%d", bookingsPath, b.ID)
	}
	path := create(buyer)
	for _, route := range []struct{ method, path string }{
		{"POST", bookingsPath}, {"GET", bookingsPath}, {"GET", path}, {"POST", path + "/offers"},
		{"POST", path + "/accept"}, {"POST", path + "/reject"}, {"POST", path + "/cancel"},
	} {
		for _, who := range []*http.Cookie{nil, expired} {
			expectAuthError(t, profileRequest(router, route.method, route.path, "", who, ""), 401, "unauthorized")
		}
		if route.method == "POST" {
			for _, who := range []*http.Cookie{nil, seller} {
				expectAuthError(t, profileRequest(router, route.method, route.path, "", who, "https://other.example"), 403, "cross_origin_denied")
			}
		}
		expectAuthError(t, profileRequest(router, "PUT", route.path, "", nil, ""), 405, "method_not_allowed")
	}
	for _, action := range []string{"", "/offers", "/accept", "/reject", "/cancel"} {
		method := "POST"
		body := versionBody(77)
		switch action {
		case "":
			method = "GET"
			body = ""
		case "/offers":
			body = offerBody(77, slot, 30000, "还价")
		}
		third := profileRequest(router, method, path+action, body, other, "")
		missing := profileRequest(router, method, bookingsPath+"/9999"+action, body, other, "")
		expectAuthError(t, third, 404, "booking_not_found")
		expectAuthError(t, missing, 404, "booking_not_found")
		if third.Body.String() != missing.Body.String() {
			t.Fatalf("%s disclosed the order", action)
		}
	}
	expectHTTPBooking(t, profileRequest(router, "POST", path+"/accept", versionBody(1), buyer, ""), 200, booking.Pending)
	expectAuthError(t, profileRequest(router, "POST", path+"/accept", versionBody(2), buyer, ""), 403, "forbidden")
	for _, who := range []*http.Cookie{buyer, seller} {
		expectAuthError(t, profileRequest(router, "POST", path+"/cancel", versionBody(2), who, ""), 409, "invalid_booking_state")
	}
	expectHTTPBooking(t, profileRequest(router, "POST", path+"/reject", versionBody(2), buyer, ""), 200, booking.Rejected)
	expectAuthError(t, profileRequest(router, "POST", path+"/reject", versionBody(2), seller, ""), 409, "booking_version_conflict")
	expectAuthError(t, profileRequest(router, "POST", path+"/accept", versionBody(3), seller, ""), 409, "invalid_booking_state")
	expectAuthError(t, profileRequest(router, "POST", path+"/cancel", versionBody(3), buyer, ""), 409, "invalid_booking_state")
	path = fmt.Sprintf("%s/%d", bookingsPath, seedPastBooking(t, db, otherID, sellerID))
	expectAuthError(t, profileRequest(router, "POST", path+"/accept", versionBody(1), seller, ""), 409, "booking_expired")
	path = create(buyer)
	expectHTTPBooking(t, profileRequest(router, "POST", path+"/accept", versionBody(1), buyer, ""), 200, booking.Pending)
	held := expectHTTPBooking(t, profileRequest(router, "POST", path+"/accept", versionBody(2), seller, ""), 200, booking.AwaitingPayment)
	paid := simulateBookingPayment(t, router, buyer, held)
	expectAuthError(t, profileRequest(router, "POST", path+"/cancel", versionBody(paid.Version), buyer, ""), 409, "cancel_deadline_passed")
	expectAuthError(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, buyer, buyerID, slot), buyer, ""), 400, "invalid_request")
}

func TestBookingHTTPList(t *testing.T) {
	router, db := authRouter(t, false)
	who, actor := profileAccount(t, router, "list@example.com")
	enableTestCalendar(t, router, who)
	_, peer := profileAccount(t, router, "peer@example.com")
	_, third := profileAccount(t, router, "third@example.com")
	first := seedPastBooking(t, db, actor, peer)
	second := seedPastBooking(t, db, peer, actor)
	seedPastBooking(t, db, peer, third)
	start := time.Now().UTC().Truncate(time.Minute).Add(48 * time.Hour)
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(slot), who, ""), 201, slot)
	counter := expectHTTPBooking(t, profileRequest(router, "POST", fmt.Sprintf("%s/%d/offers", bookingsPath, second),
		offerBody(1, slot, 35000, "改约"), who, ""), 201, booking.Pending)
	read := func(query string, ids ...int64) *string {
		t.Helper()
		resp := profileRequest(router, "GET", bookingsPath+query, "", who, "")
		var page struct {
			Items []booking.Summary `json:"items"`
			Next  *string           `json:"next_cursor"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if resp.Code != 200 || page.Items == nil || len(page.Items) != len(ids) {
			t.Fatalf("query %s: %d %s", query, resp.Code, resp.Body.String())
		}
		expectCalendarJSON(t, resp, 200, page)
		for i, id := range ids {
			if page.Items[i].ID != id || id == second && !reflect.DeepEqual(page.Items[i], counter.Summary) {
				t.Fatalf("query %s: item %d = %+v", query, i, page.Items[i])
			}
		}
		return page.Next
	}
	next := read("?status=pending&limit=1", second)
	if next == nil {
		t.Fatal("missing cursor")
	}
	created, id, ok := decodeCursor(*next)
	if !ok || created != 17 || id != second {
		t.Fatalf("invalid cursor %q", *next)
	}
	if read("?status=pending&limit=1&cursor="+*next, first) != nil {
		t.Fatal("cursor on last page")
	}
	read("?role=buyer", first)
	read("?role=seller&status=pending", second)
	expectCalendarJSON(t, profileRequest(router, "GET", bookingsPath+"?status=accepted", "", who, ""), 200, map[string]any{"items": []any{}, "next_cursor": nil})
}

func TestBookingHTTPInputsAndDatabaseFailure(t *testing.T) {
	router, db := authRouter(t, false)
	buyer, _ := profileAccount(t, router, "inputs@example.com")
	seller, id := profileAccount(t, router, "seller@example.com")
	enableTestCalendar(t, router, seller)
	start := time.Now().UTC().Truncate(time.Minute).Add(72 * time.Hour)
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	valid := bookingBody(t, router, buyer, id, slot)
	for _, body := range []string{"", "null", "{}", valid + "{}", valid + "!", strings.Replace(valid, `"seller_id"`, `"buyer_id"`, 1),
		strings.Replace(valid, `"price_cents":20000`, `"price_cents":1.5`, 1), strings.Replace(valid, `"title":"  咨询  "`, `"title":null`, 1),
		strings.Replace(valid, `,"title":"  咨询  "`, "", 1), strings.Replace(valid, "咨询", string([]byte{0xff}), 1),
		strings.Replace(valid, `"title"`, `"topic"`, 1), strings.Replace(valid, "{", `{"expected_version":1,`, 1),
		strings.Replace(valid, slot.EndAt.Format(time.RFC3339), start.Add(4*time.Minute).Format(time.RFC3339), 1),
		strings.Replace(valid, start.Format(time.RFC3339), "2030-01-04T08:00:00+24:00", 1),
	} {
		expectAuthError(t, profileRequest(router, "POST", bookingsPath, body, buyer, ""), 400, "invalid_request")
	}
	for _, query := range []string{"role=", "role=both", "status=expired", "limit=0", "limit=51", "cursor=bad", "cursor=AAAAAAAAAAAAAAAAAAAAAA", "role=buyer&role=seller", "extra=0", "role=%zz", "limit=1;status=pending"} {
		expectAuthError(t, profileRequest(router, "GET", bookingsPath+"?"+query, "", buyer, ""), 400, "invalid_request")
	}
	expectAuthError(t, profileRequest(router, "POST", bookingsPath+"?x=1", valid, buyer, ""), 400, "invalid_request")
	for _, pid := range []string{"0", "abc", "-1", "9223372036854775808"} {
		expectAuthError(t, profileRequest(router, "GET", bookingsPath+"/"+pid, "", buyer, ""), 400, "invalid_request")
	}
	for _, action := range []string{"/accept", "/reject", "/cancel", "/offers"} {
		for _, body := range []string{"", "{}", " ", "null", versionBody(0), versionBody(-1), `{"expected_version":null}`,
			`{"expected_version":1.5}`, `{"expected_version":"1"}`, `{"expected_version":1,"unknown":2}`, versionBody(1) + "{}"} {
			expectAuthError(t, profileRequest(router, "POST", bookingsPath+"/1"+action, body, seller, ""), 400, "invalid_request")
		}
		expectAuthError(t, profileRequest(router, "POST", bookingsPath+"/1"+action+"?x=1", "", seller, ""), 400, "invalid_request")
	}
	expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
	b := expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, valid, buyer, ""), 201, booking.Pending)
	path := bookingsPath + "/" + strconv.FormatInt(b.ID, 10)
	expectAuthError(t, profileRequest(router, "GET", path+"?x=1", "", buyer, ""), 400, "invalid_request")
	appendBody := offerBody(b.Version, slot, 30000, "还价")
	for _, body := range []string{versionBody(1), valid, strings.Replace(appendBody, `"expected_version":1,`, "", 1),
		strings.Replace(appendBody, `"start_at"`, `"seller_id"`, 1), strings.Replace(appendBody, `,"price_cents":30000`, "", 1),
		strings.Replace(appendBody, `"end_at"`, `"end"`, 1), strings.Replace(appendBody, `"title"`, `"topic"`, 1),
		strings.Replace(appendBody, `"还价"`, `null`, 1), strings.Replace(appendBody, "{", `{"buyer_id":1,`, 1),
	} {
		expectAuthError(t, profileRequest(router, "POST", path+"/offers", body, seller, ""), 400, "invalid_request")
	}
	expectAuthError(t, profileRequest(router, "POST", path+"/accept", appendBody, seller, ""), 400, "invalid_request")
	if _, err := db.ExecContext(t.Context(), "DROP TABLE calendar_events"); err != nil {
		t.Fatal(err)
	}
	resp := profileRequest(router, "POST", path+"/accept", versionBody(b.Version), seller, "")
	expectAuthError(t, resp, 500, "internal_error")
	if strings.Contains(resp.Body.String(), "calendar_events") {
		t.Fatal("leaked table name")
	}
	if got := expectHTTPBooking(t, profileRequest(router, "GET", path, "", buyer, ""), 200, booking.Pending); !reflect.DeepEqual(got, b) {
		t.Fatalf("failed writes altered booking: %+v", got)
	}
}

func TestBookingHTTPConsecutiveOffers(t *testing.T) {
	router, _ := authRouter(t, false)
	buyer, _ := profileAccount(t, router, "resubmit-buyer@example.com")
	seller, sellerID := profileAccount(t, router, "resubmit-seller@example.com")
	enableTestCalendar(t, router, seller)
	start := time.Now().UTC().Truncate(time.Minute).Add(72 * time.Hour)
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
	b := expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, buyer, sellerID, slot), buyer, ""), 201, booking.Pending)
	path := fmt.Sprintf("%s/%d", bookingsPath, b.ID)
	expectAuthError(t, profileRequest(router, "POST", path+"/offers", offerBody(b.Version, slot, 20000, "咨询"), seller, ""), 409, "offer_unchanged")
	for _, price := range []int64{25000, 20000, 24000} {
		b = expectHTTPBooking(t, profileRequest(router, "POST", path+"/offers", offerBody(b.Version, slot, price, "咨询"), buyer, ""), 201, booking.Pending)
	}
	expectAuthError(t, profileRequest(router, "POST", path+"/offers", offerBody(b.Version, slot, 26000, "咨询"), buyer, ""), 409, "offer_limit_reached")
	expectAuthError(t, profileRequest(router, "POST", path+"/reject", versionBody(1), seller, ""), 409, "booking_version_conflict")
	b = expectHTTPBooking(t, profileRequest(router, "POST", path+"/offers", offerBody(b.Version, slot, 26000, "卖方报价"), seller, ""), 201, booking.Pending)
	expectAuthError(t, profileRequest(router, "POST", path+"/accept", versionBody(b.Version), seller, ""), 403, "forbidden")
	rejected := expectHTTPBooking(t, profileRequest(router, "POST", path+"/reject", versionBody(b.Version), seller, ""), 200, booking.Rejected)
	if !reflect.DeepEqual(rejected.Offers, b.Offers) {
		t.Fatalf("rejection altered history: %+v", rejected)
	}
}
