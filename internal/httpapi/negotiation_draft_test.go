package httpapi

import (
	"fmt"
	"net/http"
	"testing"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/testfixture"
)

func TestNegotiationDraftHTTPIsolationRebaseAndPublication(t *testing.T) {
	h, db := bookingConsoleRouter(t)
	buyer, buyerID := profileAccount(t, h, "draft-buyer@example.test")
	seller, sellerID := profileAccount(t, h, "draft-seller@example.test")
	outsider, _ := profileAccount(t, h, "draft-other@example.test")
	b := negotiateTestBooking(t, h, db, buyer, seller, sellerID)
	path := fmt.Sprintf("%s/%d/negotiation-draft", bookingsPath, b.ID)
	type draftResult struct{ Draft booking.RoomDraft }
	read := func(c *http.Cookie) booking.RoomDraft {
		t.Helper()
		return chatJSON[draftResult](t, chatRequest(h, "GET", path, "", c), 200).Draft
	}
	save := func(c *http.Cookie, rev int64, base int, patch string) booking.RoomDraft {
		t.Helper()
		body := fmt.Sprintf(`{"expected_draft_revision":%d,"base_version_no":%d,"changes":%s}`, rev, base, patch)
		return chatJSON[draftResult](t, chatRequest(h, "PUT", path, body, c), 200).Draft
	}
	publish := func(c *http.Cookie, rev, draft int64) booking.Detail {
		t.Helper()
		body := fmt.Sprintf(`{"expected_revision":%d,"expected_draft_revision":%d}`, rev, draft)
		return chatJSON[struct{ Booking booking.Detail }](t, chatRequest(h, "POST", path+"/send", body, c), 201).Booking
	}
	expectAuthError(t, chatRequest(h, "GET", path, ""), 401, "unauthorized")
	expectAuthError(t, chatRequest(h, "GET", path, "", outsider), 404, "booking_not_found")
	expectAuthError(t, chatRequest(h, "PUT", path, `{"base_version_no":1,"changes":{}}`, buyer), 400, "invalid_request")
	if err := testfixture.ReadyFile(t.Context(), db, buyerID, "trade", "buyer-draft-file"); err != nil {
		t.Fatal(err)
	}
	expectAuthError(t, chatRequest(h, "PUT", path, `{"expected_draft_revision":0,"base_version_no":1,"changes":{"attachment_file_ids":["buyer-draft-file"]}}`, seller), 400, "invalid_request")
	base := read(buyer)
	d := save(buyer, base.Revision, base.BaseVersionNo, `{"title":"买家私稿","details":"保留的要求","attachment_file_ids":["buyer-draft-file"]}`)
	if d.Revision != 1 || read(buyer).Revision != d.Revision || len(read(seller).Changes) != 0 {
		t.Fatal(d)
	}
	expectAuthError(t, chatRequest(h, "PUT", path, `{"expected_draft_revision":0,"base_version_no":1,"changes":{}}`, buyer), 409, "booking_draft_conflict")
	expectAuthError(t, chatRequest(h, "POST", path+"/send", fmt.Sprintf(`{"expected_revision":%d,"expected_draft_revision":0}`, b.Version), buyer), 409, "booking_draft_conflict")

	sellerDraft := save(seller, 0, 1, `{"title":"对方的新标题"}`)
	v2 := publish(seller, b.Version, sellerDraft.Revision)
	d = read(buyer)
	if !d.Stale || d.BaseVersionNo != 1 || len(d.Changes) != 3 || v2.Contract.CurrentVersionNo != 2 || v2.Contract.Versions[1].Terms.Title != "对方的新标题" || len(v2.Contract.Versions[1].Terms.Attachments) > 0 {
		t.Fatal(d, v2)
	}
	stale := fmt.Sprintf(`{"expected_revision":%d,"expected_draft_revision":%d}`, v2.Revision, d.Revision)
	expectAuthError(t, chatRequest(h, "POST", path+"/send", stale, buyer), 409, "booking_version_conflict")
	d = save(buyer, d.Revision, 2, `{"details":"保留的要求"}`)
	v3 := publish(buyer, v2.Revision, d.Revision)
	last := v3.Contract.Versions[2]
	if v3.Contract.CurrentVersionNo != 3 || last.AcceptedAt.Buyer == nil || last.AcceptedAt.Seller != nil || last.Terms.Title != "对方的新标题" || last.Terms.Details != "保留的要求" || len(last.Terms.Attachments) != 0 || len(read(buyer).Changes) > 0 {
		t.Fatal(v3)
	}
	expectAuthError(t, chatRequest(h, "POST", path+"/send", fmt.Sprintf(`{"expected_revision":%d,"expected_draft_revision":%d}`, v2.Revision, d.Revision), buyer), 409, "booking_version_conflict")
}
