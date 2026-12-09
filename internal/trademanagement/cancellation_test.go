package trademanagement

import (
	"errors"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/booking"
)

func (f *trades) pay(t *testing.T, b booking.Booking) booking.Booking {
	t.Helper()
	for _, who := range []int64{b.SellerID, b.BuyerID} {
		var err error
		b, err = f.bookings.Sign(t.Context(), who, b.ID, b.Version, b.LatestOffer.OfferNo)
		if err != nil {
			t.Fatal(err)
		}
	}
	b, err := f.bookings.ConfirmPayment(t.Context(), b.BuyerID, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRequestAfterItsOnlyPaidBookingIsCancelled(t *testing.T) {
	for _, tc := range []struct{ kind, group, status, reason string }{
		{"open", "matching", "matching", ""},
		{"stopped", "ended", "no_deal", "no_deal"},
		{"directed", "ended", "cancelled", "seller_cancelled"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			f := newTrades(t)
			var target *int64
			if tc.kind == "directed" {
				target = new(int64(2))
			}
			id := f.publish(t, target, f.slot)
			b := f.pay(t, f.create(t, id, 2, nil))
			before := f.detail(t, id)
			if tc.kind == "stopped" {
				var err error
				before, err = f.management.UpdateMatching(t.Context(), 1, id, before.BuyRequest.Revision, true, []int64{})
				if err != nil {
					t.Fatal(err)
				}
			}
			if tc.kind != "open" && (before.BuyRequest.Status != "booked" || len(before.Actions.CancelableBookingIDs) != 0) {
				t.Fatal(before)
			}
			f.now = f.now.Add(time.Minute)
			if _, err := f.bookings.Cancel(t.Context(), 2, b.ID, b.Version); err != nil {
				t.Fatal(err)
			}
			d := f.detail(t, id)
			if d.BuyRequest.Status != tc.status || d.BuyRequest.Group != tc.group || d.Matching.SlotsUsed != 0 ||
				d.Progress.FirstPaidAt == nil || d.Bookings[0].Status != "cancelled" || d.BuyRequest.Revision <= before.BuyRequest.Revision {
				t.Fatal(d)
			}
			if tc.reason == "" {
				if d.Outcome != nil || !d.Matching.Open || d.Progress.Stage != "matching" {
					t.Fatal(d)
				}
			} else if d.Outcome == nil || d.Outcome.Reason != tc.reason || !d.Actions.CanReissue {
				t.Fatal(d)
			}
			p, err := f.management.BuyRequests(t.Context(), 1, Filter{Group: tc.group, Limit: 10})
			if err != nil || len(p.Items) != 1 || p.Items[0].Status != tc.status {
				t.Fatal(p, err)
			}
		})
	}
}

func TestCancelRequestKeepsProtectedPaymentAndRollsBackInvalidSelection(t *testing.T) {
	f := newTrades(t)
	id := f.publish(t, nil, f.slot)
	a := f.create(t, id, 2, nil)
	b := f.create(t, id, 3, nil)
	f.pay(t, a)
	f.now = f.slot.StartAt.Add(-24 * time.Hour)
	d := f.detail(t, id)
	if !slices.Equal(d.Actions.CancelableBookingIDs, []int64{b.ID}) {
		t.Fatal(d.Actions)
	}
	if _, err := f.management.CancelRequest(t.Context(), 1, id, d.BuyRequest.Revision, []int64{b.ID, a.ID}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal(err)
	}
	if unchanged := f.detail(t, id); unchanged.BuyRequest.Revision != d.BuyRequest.Revision || unchanged.Matching.SlotsUsed != 2 || !unchanged.Matching.Open {
		t.Fatal(unchanged)
	}
	kept, err := f.management.CancelRequest(t.Context(), 1, id, d.BuyRequest.Revision, []int64{b.ID})
	if err != nil || kept.BuyRequest.Status != "booked" || kept.Matching.SlotsUsed != 1 || kept.Matching.Open ||
		kept.Matching.CloseReason == nil || *kept.Matching.CloseReason != "stopped" || kept.Bookings[0].Status != "scheduled" {
		t.Fatal(kept, err)
	}
}

func TestDirectedRequestCancellationIncludesItsContract(t *testing.T) {
	f := newTrades(t)
	id := f.publish(t, new(int64(2)), f.slot)
	b := f.create(t, id, 2, nil)
	d := f.detail(t, id)
	if d.Actions.CanStopMatching {
		t.Fatal(d.Actions)
	}
	if _, err := f.management.CancelRequest(t.Context(), 1, id, d.BuyRequest.Revision, []int64{}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatal(err)
	}
	d, err := f.management.CancelRequest(t.Context(), 1, id, d.BuyRequest.Revision, []int64{b.ID})
	if err != nil || d.Matching.Open || d.BuyRequest.Status != "cancelled" || d.Outcome == nil ||
		d.Outcome.Reason != "buyer_cancelled" || d.Actions.CanReissue || d.Bookings[0].Status != "cancelled" {
		t.Fatal(d, err)
	}
}
