package booking

import (
	"errors"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestCloseTimeListsOnlyOverlappingLatestOffers(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	minutes := func(from, to int) calendar.Slot {
		return calendar.Slot{StartAt: f.slot.StartAt.Add(time.Duration(from) * time.Minute), EndAt: f.slot.StartAt.Add(time.Duration(to) * time.Minute)}
	}
	closeTime := func(slot calendar.Slot) error {
		return f.calendars.SetDateOverride(ctx, 2, calendar.DateOverride{Slot: slot, State: calendar.Unavailable})
	}
	f.open(t, 2, minutes(0, 80))
	f.open(t, 4, f.slot)
	f.create(t, 1, 4, f.slot)
	second := f.create(t, 3, 2, minutes(59, 74))
	first := f.create(t, 1, 2, f.slot)
	terms := first.LatestOffer.Terms
	terms.Title = "摄影改价"
	terms.PriceCents++
	first = f.propose(t, first, 2, terms)

	expectBoundBookings(t, closeTime(minutes(59, 60)), first, second)
	if err := closeTime(minutes(74, 80)); err != nil {
		t.Fatal("adjacent closure", err)
	}
	assertSellerSlots(t, f, minutes(0, 80), minutes(0, 74))
	terms.Slot = minutes(90, 120)
	if _, err := f.AddOffer(ctx, 2, first.ID, first.Version-1, terms); !errors.Is(err, ErrVersionConflict) {
		t.Fatal("stale reschedule", err)
	}
	if _, err := f.AddOffer(ctx, 1, first.ID, first.Version, terms); !errors.Is(err, ErrSlotUnavailable) {
		t.Fatal("unavailable reschedule", err)
	}
	expectBoundBookings(t, closeTime(minutes(59, 60)), first, second)
	assertSellerSlots(t, f, terms.Slot)
	first = f.propose(t, first, 2, terms)
	expectBoundBookings(t, closeTime(f.slot), second)
	expectBoundBookings(t, closeTime(terms.Slot), first)
	if _, err := f.Reject(ctx, second.BuyerID, second.ID, second.Version); err != nil {
		t.Fatal(err)
	}
	if err := closeTime(f.slot); err != nil {
		t.Fatal("old slot after both negotiations moved or ended", err)
	}
	assertSellerSlots(t, f, f.slot)
	expectBoundBookings(t, closeTime(terms.Slot), first)
}

func TestBookingBoundToTimeAcrossCalendarRules(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	rule := weeklyListing(t, f, f.slot)
	far := calendar.Slot{StartAt: f.slot.StartAt.AddDate(0, 0, 140), EndAt: f.slot.EndAt.AddDate(0, 0, 140)}
	once := f.open(t, 2, far)
	b := f.create(t, 1, 2, far)
	if err := f.calendars.Delete(ctx, 2, once.ID); err != nil {
		t.Fatal("weekly rule still covers the negotiation", err)
	}
	_, err := f.calendars.Update(ctx, 2, rule.ID, calendar.AvailabilityInput{Slot: f.slot})
	expectBoundBookings(t, err, b)
	expectBoundBookings(t, f.calendars.Delete(ctx, 2, rule.ID), b)
	change := calendar.DateOverride{Slot: far, State: calendar.Available}
	if err := f.calendars.SetDateOverride(ctx, 2, change); err != nil {
		t.Fatal(err)
	}
	if err := f.calendars.Delete(ctx, 2, rule.ID); err != nil {
		t.Fatal("date override still covers the negotiation", err)
	}
	change.State = calendar.Inherit
	expectBoundBookings(t, f.calendars.SetDateOverride(ctx, 2, change), b)
	assertSellerSlots(t, f, far, far)
	assertSellerSlots(t, f, f.slot)
}

func TestStartedOfferStaysBoundUntilNegotiationEnds(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	rule := f.open(t, 2, f.slot)
	b := f.create(t, 1, 2, f.slot)
	f.clock = f.slot.StartAt.Add(time.Minute)
	if _, err := f.Accept(ctx, b.SellerID, b.ID, b.Version); !errors.Is(err, ErrBookingExpired) {
		t.Fatal(err)
	}
	expectBoundBookings(t, f.calendars.Delete(ctx, 2, rule.ID), b)
	if _, err := f.Reject(ctx, b.BuyerID, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	if err := f.calendars.Delete(ctx, 2, rule.ID); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentBookingAndDateClosure(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	f.open(t, 2, f.slot)
	var b Booking
	input := f.offer(t, 1, 2, f.slot)
	results := concurrentWrites(
		func() (Booking, error) {
			var err error
			b, err = f.Create(ctx, 1, input)
			return b, err
		},
		func() (Booking, error) {
			return Booking{}, f.calendars.SetDateOverride(ctx, 2, calendar.DateOverride{Slot: f.slot, State: calendar.Unavailable})
		},
	)
	if results[0] == nil {
		expectBoundBookings(t, results[1], b)
		f.assertStored(t, b)
		assertSellerSlots(t, f, f.slot, f.slot)
		return
	}
	if !errors.Is(results[0], ErrSlotUnavailable) || results[1] != nil {
		t.Fatalf("create = %v, close = %v", results[0], results[1])
	}
	assertSellerSlots(t, f, f.slot)
}
