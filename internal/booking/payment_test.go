package booking

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func holdBooking(t *testing.T, f *bookingFixture, slot calendar.Slot) Booking {
	t.Helper()
	f.open(t, 1, slot)
	f.open(t, 2, slot)
	b := f.create(t, 1, 2, slot)
	held, err := f.Accept(t.Context(), b.SellerID, b.ID, b.Version)
	if err != nil || held.Status != AwaitingPayment || held.PaymentDueAt == nil || held.Version != b.Version+1 {
		t.Fatalf("hold = %+v, error = %v", held, err)
	}
	return held
}

func TestPaymentConfirmsExistingCalendarEventsOnce(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	held := holdBooking(t, f, f.slot)
	window := calendar.Window{From: f.slot.StartAt, To: f.slot.EndAt}
	readEvents := func(want Status) []calendar.Event {
		t.Helper()
		var events []calendar.Event
		for _, id := range []int64{held.BuyerID, held.SellerID} {
			own, err := f.calendars.OwnerCalendar(ctx, id, window)
			if err != nil || len(own.AvailableSlots) != 0 || len(own.Events) != 1 {
				t.Fatalf("calendar %d: %+v, %v", id, own, err)
			}
			event := own.Events[0]
			if event.BookingID != held.ID || event.BookingStatus != string(want) || event.Slot != f.slot {
				t.Fatalf("calendar %d: %+v", id, event)
			}
			events = append(events, event)
		}
		return events
	}
	before := readEvents(AwaitingPayment)
	if _, err := f.ConfirmPayment(ctx, held.SellerID, held.ID, held.Version); !errors.Is(err, ErrForbidden) {
		t.Fatalf("seller payment = %v", err)
	}
	if _, err := f.ConfirmPayment(ctx, 3, held.ID, held.Version); !errors.Is(err, ErrNotFound) {
		t.Fatalf("third-party payment = %v", err)
	}
	f.clock = held.PaymentDueAt.Add(-time.Microsecond)
	paid, err := f.ConfirmPayment(ctx, held.BuyerID, held.ID, held.Version)
	if err != nil || paid.Status != Accepted || paid.Version != held.Version+1 || paid.PaymentDueAt != nil {
		t.Fatalf("payment = %+v, %v", paid, err)
	}
	f.clock = *held.PaymentDueAt
	if err := ExpirePayments(ctx, f.db, f.clock); err != nil {
		t.Fatal(err)
	}
	retry, err := f.ConfirmPayment(ctx, held.BuyerID, held.ID, held.Version)
	if err != nil || !reflect.DeepEqual(retry, paid) {
		t.Fatalf("retried payment = %+v, %v", retry, err)
	}
	for i, event := range readEvents(Accepted) {
		if event.ID != before[i].ID || event.CreatedAt != before[i].CreatedAt {
			t.Fatalf("payment replaced event %+v with %+v", before[i], event)
		}
	}
}

func TestPaymentDeadlineReleasesBothCalendars(t *testing.T) {
	for _, tc := range []struct {
		name           string
		startIn, dueIn time.Duration
	}{
		{"24 hours after agreement", 72 * time.Hour, 24 * time.Hour},
		{"at the start of the appointment", 2 * time.Hour, 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBookingFixture(t)
			ctx := t.Context()
			start := f.clock.Add(tc.startIn)
			slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
			held := holdBooking(t, f, slot)
			if !held.PaymentDueAt.Equal(f.clock.Add(tc.dueIn)) {
				t.Fatalf("deadline = %v, want %v", held.PaymentDueAt, f.clock.Add(tc.dueIn))
			}
			f.clock = held.PaymentDueAt.Add(-time.Microsecond)
			assertSellerSlots(t, f, slot)
			f.clock = *held.PaymentDueAt
			if _, err := f.ConfirmPayment(ctx, held.BuyerID, held.ID, held.Version); !errors.Is(err, ErrInvalidBookingState) {
				t.Fatalf("payment at deadline = %v", err)
			}
			window := calendar.Window{From: slot.StartAt, To: slot.EndAt}
			for _, id := range []int64{held.BuyerID, held.SellerID} {
				free, err := f.calendars.AvailableSlots(ctx, id, window)
				if err != nil || !slices.Equal(free, []calendar.Slot{slot}) {
					t.Fatalf("expired public hold for %d: %v, %v", id, free, err)
				}
				own, err := f.calendars.OwnerCalendar(ctx, id, window)
				if err != nil || len(own.Events) != 0 || !slices.Equal(own.AvailableSlots, free) {
					t.Fatalf("expired owner hold for %d: %+v, %v", id, own, err)
				}
			}
			if f.clock.Before(start) {
				replacement := f.create(t, 3, 2, slot)
				if _, err := f.Accept(ctx, 2, replacement.ID, replacement.Version); err != nil {
					t.Fatalf("rebook before cleanup: %v", err)
				}
			}
			page, err := f.List(ctx, held.BuyerID, ListFilter{Limit: 10, Status: Cancelled})
			if err != nil || len(page.Items) != 1 || page.Items[0].ID != held.ID || page.Items[0].Version != held.Version+1 || page.Items[0].PaymentDueAt != nil {
				t.Fatalf("expired list = %+v, %v", page, err)
			}
			f.state(t, held, Cancelled)
			if _, err := f.ConfirmPayment(ctx, held.BuyerID, held.ID, page.Items[0].Version); !errors.Is(err, ErrInvalidBookingState) {
				t.Fatalf("late payment revived order: %v", err)
			}
		})
	}
}

func TestUnpaidCancellationAndPaymentCompete(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	start := f.clock.Add(time.Hour)
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	held := holdBooking(t, f, slot)
	cancelled, err := f.Cancel(ctx, held.SellerID, held.ID, held.Version)
	if err != nil || cancelled.Status != Cancelled || cancelled.PaymentDueAt != nil {
		t.Fatalf("cancel unpaid within 24 hours: %+v, %v", cancelled, err)
	}
	f.state(t, cancelled, Cancelled)
	b := f.create(t, 1, 2, slot)
	b, err = f.Accept(ctx, 2, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	results := concurrentWrites(
		func() (Booking, error) { return f.ConfirmPayment(ctx, 1, b.ID, b.Version) },
		func() (Booking, error) { return f.Cancel(ctx, 1, b.ID, b.Version) },
	)
	want := Accepted
	if results[0] != nil {
		want = Cancelled
		results[0], results[1] = results[1], results[0]
	}
	if results[0] != nil || !errors.Is(results[1], ErrVersionConflict) {
		t.Fatalf("competing payment/cancellation: %v", results)
	}
	f.state(t, b, want)
}

func TestPaymentRacingExpiryCannotReviveBooking(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	held := holdBooking(t, f, f.slot)
	f.clock = *held.PaymentDueAt
	results := concurrentWrites(
		func() (Booking, error) { return f.ConfirmPayment(ctx, held.BuyerID, held.ID, held.Version) },
		func() (Booking, error) { return Booking{}, ExpirePayments(ctx, f.db, f.clock) },
	)
	if results[1] != nil || !(errors.Is(results[0], ErrInvalidBookingState) || errors.Is(results[0], ErrVersionConflict)) {
		t.Fatalf("payment and timeout: %v", results)
	}
	f.state(t, held, Cancelled)
	b, err := f.Get(ctx, held.BuyerID, held.ID)
	if err != nil || b.Version != held.Version+1 {
		t.Fatalf("expiry applied more than once: %+v, %v", b, err)
	}
}

func TestPaymentExpiryReleasesMatchingSlotOnCreate(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	f.open(t, 2, f.slot)
	in := f.offer(t, 1, 2, f.slot)
	create := func() Booking {
		t.Helper()
		b, err := f.Create(ctx, 1, in)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	first := create()
	create()
	create()
	for _, who := range []int64{1, 2} {
		b, err := f.Accept(ctx, who, first.ID, first.Version)
		if err != nil {
			t.Fatal(err)
		}
		first = b
	}
	if _, err := f.Create(ctx, 1, in); !errors.Is(err, ErrSourceFull) {
		t.Fatal(err)
	}
	f.clock = *first.PaymentDueAt
	create()
	f.state(t, first, Cancelled)
}
