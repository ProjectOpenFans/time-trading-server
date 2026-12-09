package booking

import (
	"errors"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func (f *bookingFixture) propose(t *testing.T, b Booking, actor int64, terms Terms) Booking {
	t.Helper()
	got, err := f.AddOffer(t.Context(), actor, b.ID, b.Version, terms)
	if err != nil {
		t.Fatal(err)
	}
	used := b.OffersUsed
	author, recipient := Buyer, Seller
	ordinal := used.Buyer + 1
	if actor == b.SellerID {
		author, recipient = Seller, Buyer
		used.Seller++
		ordinal = used.Seller
	} else {
		used.Buyer++
	}
	want := Offer{OfferNo: len(offerHistory(b)) + 1, ProposerRole: author, ProposerNo: ordinal, Terms: terms, CreatedAt: f.clock.UTC().Truncate(time.Microsecond)}
	if got.ID != b.ID || got.BuyerID != b.BuyerID || got.SellerID != b.SellerID || got.Status != Negotiating ||
		got.Version != b.Version+1 || got.CreatedAt != b.CreatedAt || got.UpdatedAt != want.CreatedAt ||
		got.AwaitingRole == nil || *got.AwaitingRole != recipient || got.OffersUsed != used || got.LatestOffer != want ||
		!slices.Equal(offerHistory(got), append(slices.Clone(offerHistory(b)), want)) {
		t.Fatalf("offer from %d: got %+v, wanted %+v after %+v", actor, got, want, b)
	}
	return got
}

func (f *bookingFixture) assertStored(t *testing.T, want Booking) {
	t.Helper()
	got, err := f.Get(t.Context(), want.BuyerID, want.ID)
	if err != nil || !sameBookingFacts(got, want) {
		t.Fatalf("stored booking = %+v, %v; want %+v", got, err, want)
	}
	f.state(t, want, want.Status)
}

func TestBookingSixOffers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		actors   []int64
		decision Status
	}{
		{"consecutive offers then buyer accepts", []int64{1, 2, 2, 1, 2}, AwaitingPayment},
		{"seller ends after their third offer", []int64{2, 1, 2, 1, 2}, Cancelled},
		{"buyer ends after their third offer", []int64{2, 2, 2, 1, 1}, Cancelled},
		{"seller's three offers then seller accepts", []int64{2, 2, 2, 1, 1}, AwaitingPayment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newBookingFixture(t)
			f.open(t, 2, f.slot)
			b := f.create(t, 1, 2, f.slot)
			for _, actor := range append([]int64{1}, tc.actors...) {
				f.clock = f.clock.Add(time.Second)
				terms := b.LatestOffer.Terms
				terms.PriceCents += 100
				b = f.propose(t, b, actor, terms)
			}
			if b.OffersUsed != (OfferCounts{Buyer: 3, Seller: 3}) || len(offerHistory(b)) != 7 {
				t.Fatalf("exhausted booking = %+v", b)
			}
			for _, actor := range []int64{1, 2} {
				terms := b.LatestOffer.Terms
				terms.PriceCents += int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 100
				if _, err := f.AddOffer(ctx, actor, b.ID, b.Version, terms); !errors.Is(err, ErrOfferLimitReached) {
					t.Fatalf("seventh offer from %d: %v", actor, err)
				}
			}
			lastAuthor := tc.actors[len(tc.actors)-1]
			recipient := b.BuyerID
			if lastAuthor == recipient {
				recipient = b.SellerID
			}
			if _, err := f.Accept(ctx, lastAuthor, b.ID, b.Version); !errors.Is(err, ErrForbidden) {
				t.Fatalf("author accepted: %v", err)
			}
			f.assertStored(t, b)
			decide := f.Accept
			if tc.decision == Cancelled {
				decide = f.Cancel
				recipient = lastAuthor
			}
			done, err := decide(ctx, recipient, b.ID, b.Version)
			if err != nil || done.Status != tc.decision || done.Version != b.Version+1 || done.AwaitingRole != nil ||
				done.LatestOffer != b.LatestOffer || done.OffersUsed != b.OffersUsed || !slices.Equal(offerHistory(done), offerHistory(b)) {
				t.Fatalf("decision = %+v, %v", done, err)
			}
			if _, err := f.AddOffer(ctx, recipient, done.ID, done.Version, b.LatestOffer.Terms); !errors.Is(err, ErrInvalidBookingState) {
				t.Fatalf("offered after %s: %v", done.Status, err)
			}
			f.assertStored(t, done)
		})
	}
}

func TestBookingNormalizedAndRepeatedTerms(t *testing.T) {
	f := newBookingFixture(t)
	f.open(t, 2, f.slot)
	b := f.create(t, 1, 2, f.slot)
	first := b.LatestOffer.Terms
	same := first
	zone := time.FixedZone("+8", 8*60*60)
	same.StartAt, same.EndAt = same.StartAt.In(zone), same.EndAt.In(zone)
	same.Title = "　" + same.Title + "  "
	for _, actor := range []int64{1, 2} {
		if _, err := f.AddOffer(t.Context(), actor, b.ID, b.Version, same); !errors.Is(err, ErrOfferUnchanged) {
			t.Fatalf("equivalent terms from %d: %v", actor, err)
		}
	}
	invalid := first
	invalid.EndAt = invalid.EndAt.Add(time.Nanosecond)
	if _, err := f.AddOffer(t.Context(), 2, b.ID, b.Version, invalid); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("off-grid end: %v", err)
	}
	f.assertStored(t, b)
	revision := first
	revision.Title = "更改标题"
	b = f.propose(t, b, 1, revision)
	b = f.propose(t, b, 1, first)
	b = f.propose(t, b, 1, revision)
	if _, err := f.AddOffer(t.Context(), 1, b.ID, b.Version, revision); !errors.Is(err, ErrOfferLimitReached) {
		t.Fatalf("buyer quota: %v", err)
	}
	if _, err := f.Cancel(t.Context(), 2, b.ID, b.Version-1); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale rejection: %v", err)
	}
	f.assertStored(t, b)
}

func TestBookingOnlyLatestPendingSlot(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	later := calendar.Slot{StartAt: f.slot.StartAt.Add(24 * time.Hour), EndAt: f.slot.EndAt.Add(24 * time.Hour)}
	f.open(t, 2, f.slot)
	f.open(t, 2, later)
	b := f.create(t, 1, 2, f.slot)
	terms := b.LatestOffer.Terms
	terms.Slot = later
	b = f.propose(t, b, 2, terms)
	sameSlot := f.create(t, 1, 2, later)
	rebooked := f.create(t, 1, 2, f.slot)
	b = f.propose(t, b, 1, offerHistory(b)[0].Terms)
	b = f.propose(t, b, 2, terms)
	f.assertStored(t, sameSlot)
	f.assertStored(t, b)
	other, err := f.Accept(ctx, 2, rebooked.ID, rebooked.Version)
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := f.Accept(ctx, 1, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	other = f.pay(t, other)
	paid := f.pay(t, accepted)
	f.clock = later.StartAt.Add(-24 * time.Hour)
	if _, err := f.Cancel(ctx, 2, b.ID, b.Version); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale cancellation: %v", err)
	}
	cancelled, err := f.Cancel(ctx, 2, b.ID, paid.Version)
	if err != nil || cancelled.Status != Cancelled || cancelled.Version != paid.Version+1 || cancelled.AwaitingRole != nil ||
		cancelled.LatestOffer != b.LatestOffer || !slices.Equal(offerHistory(cancelled), offerHistory(b)) {
		t.Fatalf("cancel at negotiated cutoff = %+v, %v", cancelled, err)
	}
	if _, err := f.AddOffer(ctx, 1, b.ID, cancelled.Version, offerHistory(b)[0].Terms); !errors.Is(err, ErrInvalidBookingState) {
		t.Fatalf("offer after cancellation: %v", err)
	}
	f.assertStored(t, cancelled)
	f.assertStored(t, other)
}

func TestBookingExpiredOfferCannotBeReplaced(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	later := calendar.Slot{StartAt: f.slot.EndAt, EndAt: f.slot.EndAt.Add(time.Hour)}
	f.open(t, 2, calendar.Slot{StartAt: f.slot.StartAt, EndAt: later.EndAt})
	b := f.create(t, 1, 2, f.slot)
	terms := b.LatestOffer.Terms
	terms.PriceCents += int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 100
	b = f.propose(t, b, 2, terms)
	f.clock = f.slot.StartAt.Add(time.Nanosecond)
	if _, err := f.Accept(ctx, 1, b.ID, b.Version); !errors.Is(err, ErrVersionConflict) {
		t.Fatal(err)
	}
	terms.Slot = later
	expired, err := f.Get(ctx, 1, b.ID)
	if err != nil || expired.Status != Cancelled || expired.cancellation.Reason != "negotiation_expired" {
		t.Fatal(expired, err)
	}
	if _, err := f.AddOffer(ctx, 2, b.ID, expired.Version, terms); !errors.Is(err, ErrInvalidBookingState) {
		t.Fatal(err)
	}
	f.state(t, b, Cancelled)
}

func TestBookingChecksOccupancyOnDecision(t *testing.T) {
	for _, tc := range []struct {
		name                string
		otherBuyer          int64
		otherSeller         int64
		buyerErr, sellerErr error
	}{
		{"withdrawal blocked by pending offer", 0, 0, nil, nil},
		{"seller hired elsewhere", 3, 2, ErrSlotUnavailable, ErrSellerCalendarConflict},
		{"buyer hired as a seller", 3, 1, ErrBuyerCalendarConflict, ErrBuyerCalendarConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBookingFixture(t)
			ctx := t.Context()
			open := f.open(t, 2, f.slot)
			b := f.create(t, 1, 2, f.slot)
			terms := b.LatestOffer.Terms
			terms.PriceCents += int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 100
			b = f.propose(t, b, 2, terms)
			if tc.otherBuyer == 0 {
				expectBoundBookings(t, f.calendars.Delete(ctx, 2, open.ID), b)
			} else {
				if tc.otherSeller != 2 {
					f.open(t, tc.otherSeller, f.slot)
				}
				other := f.create(t, tc.otherBuyer, tc.otherSeller, f.slot)
				accepted, err := f.Accept(ctx, other.SellerID, other.ID, other.Version)
				if err != nil {
					t.Fatal(err)
				}
				f.assertStored(t, accepted)
			}
			terms.PriceCents += int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 100
			b = f.propose(t, b, 1, terms)
			if tc.sellerErr != nil {
				if _, err := f.Accept(ctx, 2, b.ID, b.Version); !errors.Is(err, tc.sellerErr) {
					t.Fatalf("seller accept: %v", err)
				}
				f.assertStored(t, b)
			}
			terms.PriceCents += int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 100
			b = f.propose(t, b, 2, terms)
			accepted, err := f.Accept(ctx, 1, b.ID, b.Version)
			if !errors.Is(err, tc.buyerErr) {
				t.Fatalf("buyer accept: %v", err)
			}
			if tc.buyerErr == nil {
				if accepted.Status != AwaitingPayment {
					t.Fatalf("expected acceptance: %+v", accepted)
				}
				f.assertStored(t, accepted)
				return
			}
			f.assertStored(t, b)
			rejected, err := f.Cancel(ctx, 1, b.ID, b.Version)
			if err != nil || rejected.Status != Cancelled || !slices.Equal(offerHistory(rejected), offerHistory(b)) {
				t.Fatalf("reject unavailable time = %+v, %v", rejected, err)
			}
		})
	}
}

func TestBookingBuyerNegotiatesBoundSellerSlot(t *testing.T) {
	for _, tc := range []struct {
		name       string
		switchSlot bool
	}{
		{"keep the seller's time through consecutive offers", false},
		{"return to a historical time after switching", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBookingFixture(t)
			ctx := t.Context()
			f.open(t, 2, f.slot)
			b := f.create(t, 1, 2, f.slot)
			terms := b.LatestOffer.Terms
			terms.Slot = calendar.Slot{StartAt: f.slot.EndAt.Add(time.Hour), EndAt: f.slot.EndAt.Add(2 * time.Hour)}
			b = f.propose(t, b, 2, terms)
			window := calendar.Window{From: terms.StartAt, To: terms.EndAt}
			listed, err := f.calendars.List(ctx, 2, window)
			if err != nil || len(listed) != 1 || listed[0].Slot != terms.Slot {
				t.Fatalf("seller's listing = %+v, %v", listed, err)
			}
			expectBoundBookings(t, f.calendars.Delete(ctx, 2, listed[0].ID), b)
			if tc.switchSlot {
				b = f.propose(t, b, 1, offerHistory(b)[0].Terms)
				if err := f.calendars.Delete(ctx, 2, listed[0].ID); err != nil {
					t.Fatal(err)
				}
				if _, err := f.AddOffer(ctx, 1, b.ID, b.Version, terms); !errors.Is(err, ErrSlotUnavailable) {
					t.Fatalf("historical delisted time: %v", err)
				}
				f.assertStored(t, b)
				return
			}
			longer := terms
			longer.EndAt = longer.EndAt.Add(15 * time.Minute)
			if _, err := f.AddOffer(ctx, 1, b.ID, b.Version, longer); !errors.Is(err, ErrSlotUnavailable) {
				t.Fatalf("extended into unavailable time: %v", err)
			}
			expectBoundBookings(t, f.calendars.Delete(ctx, 2, listed[0].ID), b)
			terms.PriceCents += int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 100
			b = f.propose(t, b, 1, terms)
			terms.Title = "改标题"
			b = f.propose(t, b, 1, terms)
			accepted, err := f.Accept(ctx, 2, b.ID, b.Version)
			if err != nil || accepted.Status != AwaitingPayment || accepted.LatestOffer.Terms != terms {
				t.Fatalf("accept bound time = %+v, %v", accepted, err)
			}
			f.assertStored(t, accepted)
			listed, err = f.calendars.List(ctx, 2, window)
			if err != nil || len(listed) != 1 || listed[0].Slot != terms.Slot {
				t.Fatalf("seller schedule on acceptance = %+v, %v", listed, err)
			}
			assertSellerSlots(t, f, terms.Slot)
		})
	}
}

func TestBookingOfferWriteRollback(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	f.open(t, 2, f.slot)
	exec := func(query string) {
		t.Helper()
		if _, err := f.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER stop_offer BEFORE INSERT ON booking_contract_versions BEGIN SELECT RAISE(ABORT, 'forced offer failure'); END`)
	if _, err := f.Create(ctx, 1, f.offer(t, 1, 2, f.slot)); err == nil {
		t.Fatal("created booking without first offer")
	}
	var bookings, offers int
	err := f.db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM bookings), (SELECT count(*) FROM booking_contract_versions)").Scan(&bookings, &offers)
	if err != nil || bookings != 0 || offers != 0 {
		t.Fatalf("after failed create: bookings=%d offers=%d err=%v", bookings, offers, err)
	}
	exec("DROP TRIGGER stop_offer")
	b := f.create(t, 1, 2, f.slot)
	f.clock = f.clock.Add(time.Hour)
	terms := b.LatestOffer.Terms
	terms.Slot = calendar.Slot{StartAt: f.slot.StartAt.Add(24 * time.Hour), EndAt: f.slot.EndAt.Add(24 * time.Hour)}
	middle := f.open(t, 2, calendar.Slot{StartAt: terms.StartAt.Add(15 * time.Minute), EndAt: terms.EndAt.Add(-15 * time.Minute)})
	window := calendar.Window{From: terms.StartAt, To: terms.EndAt}
	checkRollback := func() {
		t.Helper()
		f.assertStored(t, b)
		listed, err := f.calendars.List(ctx, 2, window)
		if err != nil || !slices.Equal(listed, []calendar.Availability{middle}) {
			t.Fatalf("failed offer changed seller's listings: %+v, %v", listed, err)
		}
	}
	if _, err := f.AddOffer(ctx, 2, b.ID, b.Version+1, terms); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("version conflict: %v", err)
	}
	checkRollback()
	exec(`CREATE TRIGGER stop_second_gap BEFORE INSERT ON calendar_availabilities
		WHEN EXISTS (SELECT 1 FROM calendar_availabilities WHERE user_id=NEW.user_id AND end_at=NEW.start_at)
		BEGIN SELECT RAISE(ABORT, 'second gap failed'); END`)
	if _, err := f.AddOffer(ctx, 2, b.ID, b.Version, terms); err == nil {
		t.Fatal("stored offer with partially published time")
	}
	checkRollback()
	exec("DROP TRIGGER stop_second_gap")
	exec(`CREATE TRIGGER skip_offer BEFORE INSERT ON booking_contract_versions BEGIN SELECT RAISE(IGNORE); END`)
	if _, err := f.AddOffer(ctx, 2, b.ID, b.Version, terms); err == nil {
		t.Fatal("advanced version without storing the quote")
	}
	checkRollback()
	exec("DROP TRIGGER skip_offer")
	exec(`CREATE TRIGGER stop_version BEFORE UPDATE ON bookings BEGIN SELECT RAISE(ABORT, 'forced version failure'); END`)
	if _, err := f.AddOffer(ctx, 2, b.ID, b.Version, terms); err == nil {
		t.Fatal("stored offer without advancing the version")
	}
	checkRollback()
	if _, err := f.Accept(ctx, 2, b.ID, b.Version); err == nil {
		t.Fatal("stored events without accepting the booking")
	}
	f.assertStored(t, b)
	exec("DROP TRIGGER stop_version")
	b = f.propose(t, b, 2, terms)
	f.assertStored(t, b)
	listed, err := f.calendars.List(ctx, 2, window)
	left := calendar.Slot{StartAt: terms.StartAt, EndAt: middle.StartAt}
	right := calendar.Slot{StartAt: middle.EndAt, EndAt: terms.EndAt}
	if err != nil || len(listed) != 3 || listed[0].Slot != left || listed[1] != middle || listed[2].Slot != right {
		t.Fatalf("expected only the gaps to be added: %+v, %v", listed, err)
	}
}

func TestBookingOfferStorageConstraints(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	f.open(t, 2, f.slot)
	b := f.create(t, 1, 2, f.slot)
	terms := b.LatestOffer.Terms
	terms.PriceCents += int64(terms.EndAt.Sub(terms.StartAt)/time.Minute) * 100
	b = f.propose(t, b, 2, terms)
	for _, tc := range []struct {
		number int
		role   Role
	}{{2, Buyer}, {0, Seller}, {4, Seller}, {3, Broker}, {3, Role("other")}} {
		_, err := f.db.ExecContext(ctx, `INSERT INTO booking_contract_versions(booking_id,version_no,proposed_by,start_at,end_at,total_price_cents,hourly_rate_cents,title,details,meeting_mode,created_at)
                VALUES(?,?,?,?,?,10000,10000,'报价','详情','online',?)`, b.ID, tc.number, tc.role, f.slot.StartAt.Unix(), f.slot.EndAt.Unix(), f.clock.Unix())
		if err == nil {
			t.Errorf("inserted version %d from %s", tc.number, tc.role)
		}
	}
	for _, query := range []string{
		"UPDATE booking_contract_versions SET title='changed' WHERE booking_id=? AND version_no=1",
		"DELETE FROM booking_contract_versions WHERE booking_id=? AND version_no=1",
	} {
		if _, err := f.db.ExecContext(ctx, query, b.ID); err == nil {
			t.Errorf("changed history with %s", query)
		}
	}
	f.assertStored(t, b)
}
