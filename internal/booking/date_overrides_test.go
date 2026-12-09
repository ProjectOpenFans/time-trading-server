package booking

import (
	"errors"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func expectBoundBookings(t *testing.T, err error, want ...Booking) {
	t.Helper()
	var bound *calendar.BoundBookingsError
	if !errors.As(err, &bound) || len(bound.Bookings) != len(want) {
		t.Fatalf("expected %d binding conflicts, got %+v (%v)", len(want), bound, err)
	}
	for i, b := range want {
		got := bound.Bookings[i]
		o := b.LatestOffer
		if got.BookingID != b.ID || got.BuyerID != b.BuyerID || got.Title != o.Title || !got.StartAt.Equal(o.StartAt) || !got.EndAt.Equal(o.EndAt) {
			t.Fatalf("conflict %d = %+v, want booking %d latest offer %+v", i, got, b.ID, o)
		}
	}
}

func TestSellerReopensOnlyNegotiatedInterval(t *testing.T) {
	for _, action := range []string{"seller accepts", "buyer accepts"} {
		t.Run(action, func(t *testing.T) {
			f := newBookingFixture(t)
			ctx := t.Context()
			weeklyListing(t, f, f.slot)
			deal := calendar.Slot{StartAt: f.slot.StartAt.Add(15 * time.Minute), EndAt: f.slot.EndAt.Add(-15 * time.Minute)}
			original := calendar.Slot{StartAt: f.slot.EndAt, EndAt: f.slot.EndAt.Add(time.Hour)}
			f.open(t, 2, original)
			b := f.create(t, 1, 2, original)
			if err := f.calendars.SetDateOverride(ctx, 2, calendar.DateOverride{Slot: f.slot, State: calendar.Unavailable}); err != nil {
				t.Fatal(err)
			}
			f.assertStored(t, b)
			assertSellerSlots(t, f, f.slot)
			if _, err := f.Create(ctx, 3, f.offer(t, 3, 2, deal)); !errors.Is(err, ErrSlotUnavailable) {
				t.Fatalf("new buyer offer in closed interval: %v", err)
			}
			terms := b.LatestOffer.Terms
			terms.Slot = deal
			b = f.propose(t, b, b.SellerID, terms)
			assertSellerSlots(t, f, f.slot, deal)
			acceptor := b.BuyerID
			if action == "seller accepts" {
				terms.PriceCents += int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 100
				b = f.propose(t, b, b.BuyerID, terms)
				acceptor = b.SellerID
			}
			expectBoundBookings(t, f.calendars.SetDateOverride(ctx, 2, calendar.DateOverride{Slot: deal, State: calendar.Unavailable}), b)
			accepted, err := f.Accept(ctx, acceptor, b.ID, b.Version)
			if err != nil {
				t.Fatal(err)
			}
			f.state(t, accepted, AwaitingPayment)
			assertSellerSlots(t, f, f.slot)
			own, err := f.calendars.OwnerCalendar(ctx, 2, calendar.Window{From: f.slot.StartAt, To: f.slot.EndAt})
			expected := []calendar.DateOverride{
				{Slot: calendar.Slot{StartAt: f.slot.StartAt, EndAt: deal.StartAt}, State: calendar.Unavailable},
				{Slot: deal, State: calendar.Available},
				{Slot: calendar.Slot{StartAt: deal.EndAt, EndAt: f.slot.EndAt}, State: calendar.Unavailable},
			}
			if err != nil || !slices.Equal(own.DateOverrides, expected) || len(own.Events) != 1 {
				t.Fatal("calendar on acceptance", own, err)
			}
			if _, err := f.Cancel(ctx, 1, b.ID, accepted.Version); err != nil {
				t.Fatal(err)
			}
			assertSellerSlots(t, f, f.slot, deal)
			next := calendar.Slot{StartAt: f.slot.StartAt.AddDate(0, 0, 7), EndAt: f.slot.EndAt.AddDate(0, 0, 7)}
			assertSellerSlots(t, f, next, next)
		})
	}
}

func TestAcceptanceConflictKeepsDateBoundAndOfferPending(t *testing.T) {
	for _, tc := range []struct {
		name          string
		buyer, seller int64
		want          error
	}{
		{"seller busy", 3, 2, ErrSellerCalendarConflict},
		{"buyer busy", 1, 4, ErrBuyerCalendarConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBookingFixture(t)
			ctx := t.Context()
			f.open(t, 2, f.slot)
			pending := f.create(t, 1, 2, f.slot)
			if tc.seller != 2 {
				f.open(t, tc.seller, f.slot)
			}
			other := f.create(t, tc.buyer, tc.seller, f.slot)
			booked, err := f.Accept(ctx, tc.seller, other.ID, other.Version)
			if err != nil {
				t.Fatal(err)
			}
			closeDate := calendar.DateOverride{Slot: f.slot, State: calendar.Unavailable}
			expectBoundBookings(t, f.calendars.SetDateOverride(ctx, 2, closeDate), pending)
			if _, err := f.Accept(ctx, 2, pending.ID, pending.Version); !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			f.assertStored(t, pending)
			f.assertStored(t, booked)
			expectBoundBookings(t, f.calendars.SetDateOverride(ctx, 2, closeDate), pending)
			if _, err := f.Cancel(ctx, tc.seller, booked.ID, booked.Version); err != nil {
				t.Fatal(err)
			}
			assertSellerSlots(t, f, f.slot, f.slot)
		})
	}
}
