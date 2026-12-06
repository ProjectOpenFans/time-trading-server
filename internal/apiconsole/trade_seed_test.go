package apiconsole

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"time-trading-server/internal/booking"
	tm "time-trading-server/internal/trademanagement"
)

func verifySeededTradeManagement(t *testing.T, h http.Handler, cookies map[string]*http.Cookie) {
	t.Helper()
	detail := func(owner, query string) tm.Detail {
		t.Helper()
		var p tm.Page[tm.RequestCard]
		requestSeedJSON(t, h, "GET", "/api/trade-management/buy-requests?q="+url.QueryEscape(query), cookies[owner], nil, &p)
		if p.TotalCount != 1 || len(p.Items) != 1 {
			t.Fatalf("seed lookup %s: %+v", query, p)
		}
		var d tm.Detail
		requestSeedJSON(t, h, "GET", fmt.Sprintf("/api/trade-management/buy-requests/%d", p.Items[0].ID), cookies[owner], nil, &d)
		return d
	}
	full := detail("buyer", "摄影与作品集交流")
	if full.BuyRequest.Status != "in_progress" || full.Progress.FirstPaidAt == nil || len(full.Bookings) != 4 || full.Matching.SlotsUsed != full.Matching.SlotsLimit || !full.Matching.Open || full.Bookings[0].Status != "cancelled" || full.Contract.DurationMinutes != nil {
		t.Fatal(full)
	}
	if len(full.Contract.TimeWindows) != 2 || !full.Matching.DeadlineAt.Equal(full.Contract.TimeWindows[1].EndAt) {
		t.Fatal(full.Matching)
	}
	for title, status := range map[string]string{"晨跑训练": "completed", "跑步计划": "settled"} {
		done := detail("guide", title)
		if done.Matching.SlotsUsed != 1 || done.BuyRequest.Status != "booked" || done.Bookings[0].Status != status {
			t.Fatal(done)
		}
	}
	for _, sample := range []struct {
		owner, title, status, basis string
		rounds                      int
		waiting                     booking.Role
	}{
		{"guide", "晨跑训练", "completed", "buyer_confirmed", 0, ""},
		{"guide", "跑步计划", "settled", "equal_split", 2, ""},
		{"runner", "旧城走读", "cancelled", "cancel_refund", 0, ""},
		{"guide", "跑姿练习", "disputed", "", 1, booking.Seller},
		{"designer", "等买家回应", "disputed", "", 2, booking.Buyer},
		{"photographer", "设计交流 · 待放款", "awaiting_release", "", 0, ""},
	} {
		card := detail(sample.owner, sample.title).Bookings[0]
		var response struct{ Booking booking.Detail }
		requestSeedJSON(t, h, "GET", fmt.Sprintf("/api/bookings/%d", card.ID), cookies[sample.owner], nil, &response)
		d := response.Booking
		if d.Status != booking.Status(sample.status) || string(d.Status) != card.Status || d.Contract.FinalVersionNo == nil || d.Payment == nil || d.Payment.PaidAt == nil {
			t.Fatal(d)
		}
		if sample.basis != "" && (d.Settlement == nil || d.Settlement.Basis != sample.basis || d.Settlement.BuyerRefundCents+d.Settlement.SellerPayoutCents != d.Payment.AmountCents) {
			t.Fatal(d)
		}
		if sample.rounds != 0 && (d.Dispute == nil || len(d.Dispute.Proposals) != sample.rounds) {
			t.Fatal(d)
		}
		if sample.waiting != "" && (len(d.WaitingFor) != 1 || d.WaitingFor[0] != sample.waiting) {
			t.Fatal(d)
		}
	}
	directed := detail("buyer", "一起练习街头摄影")
	if directed.BuyRequest.Kind != "directed" || directed.BuyRequest.Target == nil || directed.Matching.SlotsLimit != 1 || len(directed.Contract.Attachments) != 1 || directed.Contract.BrokerOnly.PrivateNotes == nil {
		t.Fatal(directed)
	}
	expired := detail("photographer", "截止后继续谈")
	if expired.BuyRequest.Status != "in_progress" || expired.Matching.Open || expired.Matching.CloseReason == nil || *expired.Matching.CloseReason != "deadline" || len(expired.Actions.CancelableBookingIDs) != 1 {
		t.Fatal(expired)
	}
	empty := detail("runner", "独立书店访谈")
	if empty.Outcome == nil || empty.Outcome.Reason != "no_match" || empty.Outcome.Blocker == nil || empty.Outcome.Suggestion == nil || !empty.Actions.CanReissue {
		t.Fatal(empty)
	}
	var total tm.Summary
	requestSeedJSON(t, h, "GET", "/api/trade-management/summary?role=seller", cookies["runner"], nil, &total)
	if total.Bookings.Totals.Booked.AmountCents != 190000 || total.Bookings.Counts["booked"] != 1 || total.Bookings.Counts["ended"] != 2 || total.BuyRequests.Totals.Booked.AmountCents != 80000 {
		t.Fatal(total)
	}
	var page tm.Page[tm.BookingCard]
	requestSeedJSON(t, h, "GET", "/api/trade-management/bookings?role=seller&group=booked", cookies["runner"], nil, &page)
	if len(page.Items) != 1 || page.Items[0].Status != "disputed" || page.Items[0].MyAction == nil || *page.Items[0].MyAction != "respond_to_dispute" {
		t.Fatal(page)
	}
}
