package booking

import (
	"errors"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func weeklyListing(t *testing.T, f *bookingFixture, slot calendar.Slot) calendar.Availability {
	t.Helper()
	rule, err := f.calendars.Create(t.Context(), 2, calendar.AvailabilityInput{Slot: slot, Repeat: calendar.Weekly})
	if err != nil {
		t.Fatal(err)
	}
	return rule
}

func assertSellerSlots(t *testing.T, f *bookingFixture, window calendar.Slot, want ...calendar.Slot) {
	t.Helper()
	got, err := f.calendars.AvailableSlots(t.Context(), 2, calendar.Window{From: window.StartAt, To: window.EndAt})
	if err != nil || got == nil || !slices.Equal(got, want) {
		t.Fatalf("available in %v = %v, want %v, error = %v", window, got, want, err)
	}
}

func TestBookingAcrossWeeklyAndSingleAvailability(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	const week = 7 * 24 * time.Hour
	start := f.slot.StartAt.Add(3 * time.Minute)
	slot := func(weeks, from, to int) calendar.Slot {
		date := start.Add(time.Duration(weeks) * week)
		return calendar.Slot{StartAt: date.Add(time.Duration(from) * time.Minute), EndAt: date.Add(time.Duration(to) * time.Minute)}
	}
	weeklyListing(t, f, slot(0, 0, 20))
	weeklyListing(t, f, slot(0, 15, 25))
	f.open(t, 2, slot(1, 24, 33))
	requested := slot(1, 21, 28)
	if _, err := f.Create(ctx, 1, f.offer(t, 1, 2, slot(1, 30, 35))); !errors.Is(err, ErrSlotUnavailable) {
		t.Fatalf("partly covered booking: %v", err)
	}
	b := f.create(t, 1, 2, requested)
	assertSellerSlots(t, f, slot(1, 0, 35), slot(1, 0, 33))
	b, err := f.Accept(ctx, 2, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	assertSellerSlots(t, f, slot(1, 0, 35), slot(1, 0, 21), slot(1, 28, 33))
	assertSellerSlots(t, f, slot(2, 0, 35), slot(2, 0, 25))
	if _, err := f.Create(ctx, 3, f.offer(t, 3, 2, requested)); !errors.Is(err, ErrSlotUnavailable) {
		t.Fatalf("occupied booking: %v", err)
	}
	if _, err := f.Cancel(ctx, 1, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	assertSellerSlots(t, f, slot(1, 0, 35), slot(1, 0, 33))
}

func TestDelistingWeeklyRuleKeepsExistingBookings(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	rule := weeklyListing(t, f, f.slot)
	start := f.slot.StartAt.Add(7*24*time.Hour + 3*time.Minute)
	first := calendar.Slot{StartAt: start, EndAt: start.Add(5 * time.Minute)}
	second := calendar.Slot{StartAt: first.EndAt, EndAt: first.EndAt.Add(5 * time.Minute)}
	b := f.create(t, 1, 2, first)
	pending := f.create(t, 3, 2, second)
	b, err := f.Accept(ctx, 2, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	expectBoundBookings(t, f.calendars.Delete(ctx, 2, rule.ID), pending)
	pending, err = f.Accept(ctx, 2, pending.ID, pending.Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.calendars.Delete(ctx, 2, rule.ID); err != nil {
		t.Fatal(err)
	}
	f.state(t, b, AwaitingPayment)
	assertSellerSlots(t, f, second)
	if _, err := f.Create(ctx, 4, f.offer(t, 4, 2, second)); !errors.Is(err, ErrSlotUnavailable) {
		t.Fatalf("new booking after delisting: %v", err)
	}
	f.state(t, pending, AwaitingPayment)
	if _, err := f.Cancel(ctx, 2, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	assertSellerSlots(t, f, first)
}

func TestSellerOfferFillsOnlyMissingMinutesOfOneWeek(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	rule := weeklyListing(t, f, f.slot)
	start := rule.StartAt.Add(7 * 24 * time.Hour)
	first := calendar.Slot{StartAt: start, EndAt: start.Add(5 * time.Minute)}
	b := f.create(t, 1, 2, first)
	terms := b.LatestOffer.Terms
	terms.PriceCents += int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 100
	b = f.propose(t, b, 2, terms)
	window := calendar.Window{From: start.Add(-2 * time.Minute), To: first.EndAt}
	records, err := f.calendars.List(ctx, 2, window)
	if err != nil || len(records) != 1 || records[0].ID != rule.ID {
		t.Fatalf("quote already covered by weekly rule: %+v, %v", records, err)
	}
	terms.StartAt = window.From
	terms.PriceCents = int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 300
	b = f.propose(t, b, 2, terms)
	records, err = f.calendars.List(ctx, 2, window)
	gap := calendar.Slot{StartAt: window.From, EndAt: start}
	if err != nil || len(records) != 2 || records[0].Slot != gap || records[0].Repeat != "" || records[1].ID != rule.ID {
		t.Fatalf("date-specific supplement: %+v, %v", records, err)
	}
	assertSellerSlots(t, f, terms.Slot, terms.Slot)
	next := calendar.Slot{StartAt: terms.StartAt.Add(7 * 24 * time.Hour), EndAt: terms.EndAt.Add(7 * 24 * time.Hour)}
	assertSellerSlots(t, f, next, calendar.Slot{StartAt: next.StartAt.Add(2 * time.Minute), EndAt: next.EndAt})
	competing := f.create(t, 3, 2, terms.Slot)
	b, err = f.Accept(ctx, 1, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	expectBoundBookings(t, f.calendars.Delete(ctx, 2, rule.ID), competing)
	if _, err := f.Cancel(ctx, 3, competing.ID, competing.Version); err != nil {
		t.Fatal(err)
	}
	if err := f.calendars.Delete(ctx, 2, rule.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Cancel(ctx, 1, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	assertSellerSlots(t, f, terms.Slot)
}
