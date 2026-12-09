package booking

import (
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sqlitedriver "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"time-trading-server/internal/calendar"
)

type bookingWrite func() (Booking, error)

func concurrentWrites(writes ...bookingWrite) []error {
	start := make(chan struct{})
	results := make([]error, len(writes))
	var group sync.WaitGroup
	for i, write := range writes {
		group.Go(func() {
			<-start
			_, results[i] = write()
		})
	}
	close(start)
	group.Wait()
	return results
}

func TestBookingConcurrentCreates(t *testing.T) {
	f := newBookingFixture(t)
	f.open(t, 2, f.slot)
	input := f.offer(t, 1, 2, f.slot)
	writes := make([]bookingWrite, 8)
	for i := range writes {
		writes[i] = func() (Booking, error) { return f.Create(t.Context(), 1, input) }
	}
	accepted, full := 0, 0
	for _, err := range concurrentWrites(writes...) {
		if err == nil {
			accepted++
		} else if errors.Is(err, ErrSourceFull) {
			full++
		} else {
			t.Fatal(err)
		}
	}
	if accepted != 3 || full != 5 {
		t.Fatalf("admitted %d, full %d", accepted, full)
	}
	page, err := f.List(t.Context(), 2, ListFilter{Limit: 10})
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("parallel negotiations = %+v, err=%v", page, err)
	}
	detail, err := f.Get(t.Context(), 2, page.Items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	f.state(t, detail, Negotiating)
}

func TestBookingConcurrentSellerOffersPublishOnce(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	f.open(t, 2, f.slot)
	first := f.create(t, 1, 2, f.slot)
	second := f.create(t, 3, 2, f.slot)
	terms := first.LatestOffer.Terms
	terms.Slot = calendar.Slot{StartAt: f.slot.EndAt, EndAt: f.slot.EndAt.Add(time.Hour)}
	results := concurrentWrites(
		func() (Booking, error) { return f.AddOffer(ctx, 2, first.ID, first.Version, terms) },
		func() (Booking, error) { return f.AddOffer(ctx, 2, second.ID, second.Version, terms) },
	)
	for i, original := range []Booking{first, second} {
		if results[i] != nil {
			t.Fatal(results[i])
		}
		b, err := f.Get(ctx, original.BuyerID, original.ID)
		if err != nil || b.Version != original.Version+1 || b.Status != Negotiating || len(offerHistory(b)) != 2 || b.LatestOffer.Terms != terms ||
			b.OffersUsed != (OfferCounts{Buyer: 0, Seller: 1}) {
			t.Fatalf("booking %d = %+v, %v", original.ID, b, err)
		}
		f.state(t, b, Negotiating)
	}
	listed, err := f.calendars.List(ctx, 2, calendar.Window{From: terms.StartAt, To: terms.EndAt})
	if err != nil || len(listed) != 1 || listed[0].Slot != terms.Slot {
		t.Fatalf("shared listing = %+v, %v", listed, err)
	}
}

func TestBookingConcurrentAccept(t *testing.T) {
	for _, tc := range []struct {
		name          string
		buyer, seller int64
		conflict      error
	}{
		{"same seller", 3, 2, ErrSellerCalendarConflict},
		{"same buyer", 1, 3, ErrBuyerCalendarConflict},
		{"same booking", 1, 2, ErrVersionConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBookingFixture(t)
			f.open(t, 2, f.slot)
			first := f.create(t, 1, 2, f.slot)
			second := first
			if tc.seller != 2 {
				f.open(t, tc.seller, f.slot)
			}
			if tc.buyer != 1 || tc.seller != 2 {
				second = f.create(t, tc.buyer, tc.seller, f.slot)
			}
			results := concurrentWrites(
				func() (Booking, error) { return f.Accept(t.Context(), first.SellerID, first.ID, first.Version) },
				func() (Booking, error) { return f.Accept(t.Context(), second.SellerID, second.ID, second.Version) },
			)
			if results[0] != nil {
				first, second = second, first
				results[0], results[1] = results[1], results[0]
			}
			if results[0] != nil || !errors.Is(results[1], tc.conflict) {
				t.Fatalf("accepts = %v", results)
			}
			f.state(t, first, AwaitingPayment)
			if first.ID != second.ID {
				f.state(t, second, Negotiating)
			}
		})
	}
}

func TestBookingConcurrentAcceptAndOffer(t *testing.T) {
	f := newBookingFixture(t)
	f.open(t, 2, f.slot)
	b := f.create(t, 1, 2, f.slot)
	terms := b.LatestOffer.Terms
	terms.PriceCents = 25000
	b = f.propose(t, b, 2, terms)
	terms.PriceCents = 30000
	terms.Title = "补发"
	terms.EndAt = terms.EndAt.Add(-15 * time.Minute)
	results := concurrentWrites(
		func() (Booking, error) { return f.Accept(t.Context(), 1, b.ID, b.Version) },
		func() (Booking, error) { return f.AddOffer(t.Context(), 2, b.ID, b.Version, terms) },
	)
	got, err := f.Get(t.Context(), 1, b.ID)
	if err != nil || got.Version != b.Version+1 {
		t.Fatalf("booking = %+v, %v", got, err)
	}
	switch {
	case results[0] == nil && errors.Is(results[1], ErrVersionConflict):
		f.state(t, b, AwaitingPayment)
		if got.OffersUsed != b.OffersUsed || !slices.Equal(offerHistory(got), offerHistory(b)) || got.LatestOffer != b.LatestOffer || got.AwaitingRole != nil {
			t.Fatalf("accepted wrong offer: %+v", got)
		}
	case results[1] == nil && errors.Is(results[0], ErrVersionConflict):
		f.state(t, b, Negotiating)
		if got.OffersUsed != (OfferCounts{Buyer: 0, Seller: 2}) || len(offerHistory(got)) != 3 ||
			!slices.Equal(offerHistory(got)[:2], offerHistory(b)) || got.LatestOffer.Terms != terms || got.AwaitingRole == nil || *got.AwaitingRole != Buyer {
			t.Fatalf("new offer = %+v", got)
		}
	default:
		t.Fatalf("accept and offer = %v", results)
	}
}

func TestBookingConcurrentOffers(t *testing.T) {
	for _, tc := range []struct {
		name            string
		finalBuyerOffer bool
	}{
		{"both sides offer", false},
		{"duplicate submission for last buyer offer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			f := newBookingFixture(t)
			f.open(t, 2, f.slot)
			b := f.create(t, 1, 2, f.slot)
			actors := []int64{1, 2}
			buyerTerms := b.LatestOffer.Terms
			buyerTerms.PriceCents += int64(buyerTerms.EndAt.Sub(buyerTerms.StartAt)/time.Minute) * 100
			if tc.finalBuyerOffer {
				b = f.propose(t, b, 1, buyerTerms)
				buyerTerms.PriceCents += int64(buyerTerms.EndAt.Sub(buyerTerms.StartAt)/time.Minute) * 100
				b = f.propose(t, b, 1, buyerTerms)
				actors[1] = 1
			}
			buyerTerms.PriceCents += int64(buyerTerms.EndAt.Sub(buyerTerms.StartAt)/time.Minute) * 100
			secondTerms := buyerTerms
			if actors[1] == 2 {
				secondTerms.Title = "卖方出价"
			}
			terms := []Terms{buyerTerms, secondTerms}
			results := concurrentWrites(
				func() (Booking, error) { return f.AddOffer(ctx, actors[0], b.ID, b.Version, terms[0]) },
				func() (Booking, error) { return f.AddOffer(ctx, actors[1], b.ID, b.Version, terms[1]) },
			)
			winner := 0
			if results[1] == nil {
				winner = 1
			}
			if results[winner] != nil || !errors.Is(results[1-winner], ErrVersionConflict) {
				t.Fatalf("competing offers = %v", results)
			}
			got, err := f.Get(ctx, 1, b.ID)
			if err != nil {
				t.Fatal(err)
			}
			counts := b.OffersUsed
			author, awaiting := Buyer, Seller
			ordinal := counts.Buyer + 1
			if actors[winner] == 2 {
				author, awaiting = Seller, Buyer
				counts.Seller++
				ordinal = counts.Seller
			} else {
				counts.Buyer++
			}
			if got.Version != b.Version+1 || got.Status != Negotiating || got.OffersUsed != counts || got.AwaitingRole == nil || *got.AwaitingRole != awaiting ||
				len(offerHistory(got)) != len(offerHistory(b))+1 || !slices.Equal(offerHistory(got)[:len(offerHistory(b))], offerHistory(b)) ||
				got.LatestOffer.Terms != terms[winner] || got.LatestOffer.ProposerRole != author || got.LatestOffer.ProposerNo != ordinal ||
				got.LatestOffer.OfferNo != len(offerHistory(got)) || offerHistory(got)[len(offerHistory(b))] != got.LatestOffer {
				t.Fatalf("winner %d: %+v", winner, got)
			}
			if tc.finalBuyerOffer {
				if _, err := f.AddOffer(ctx, 1, b.ID, got.Version, b.LatestOffer.Terms); !errors.Is(err, ErrOfferLimitReached) {
					t.Fatalf("final slot used twice: %v", err)
				}
			}
			f.assertStored(t, got)
		})
	}
}

func TestBookingWriterTimeout(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	f.open(t, 2, f.slot)
	b := f.create(t, 1, 2, f.slot)
	f.db.SetMaxOpenConns(2)
	writer, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, "UPDATE users SET updated_at=1 WHERE id=4"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, "PRAGMA busy_timeout = 20"); err != nil {
		t.Fatal(err)
	}
	_, err = f.Accept(ctx, 2, b.ID, b.Version)
	var busy *sqlitedriver.Error
	if !errors.As(err, &busy) || busy.Code()&0xff != sqlite3.SQLITE_BUSY {
		t.Fatalf("waiting writer: %v", err)
	}
	f.state(t, b, Negotiating)
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Accept(ctx, 2, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	f.state(t, b, AwaitingPayment)
}

func TestBookingClockAfterWriteLock(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	f.open(t, 2, f.slot)
	b := f.create(t, 1, 2, f.slot)
	f.db.SetMaxOpenConns(2)
	writer, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, "UPDATE users SET updated_at=1 WHERE id=4"); err != nil {
		t.Fatal(err)
	}
	var past atomic.Bool
	var calls atomic.Int32
	f.Service.now = func() time.Time {
		calls.Add(1)
		if past.Load() {
			return b.LatestOffer.StartAt.Add(time.Nanosecond)
		}
		return b.LatestOffer.StartAt
	}
	done := make(chan error, 1)
	go func() { _, err := f.Accept(ctx, 2, b.ID, b.Version); done <- err }()
	deadline := time.Now().Add(3 * time.Second)
	for f.db.Stats().InUse != 2 {
		if time.Now().After(deadline) {
			t.Fatal("writer did not acquire its connection")
		}
		runtime.Gosched()
	}
	past.Store(true)
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrVersionConflict) || calls.Load() != 2 {
		t.Fatalf("accept = %v, clock calls = %d", err, calls.Load())
	}
	f.state(t, b, Cancelled)
}
