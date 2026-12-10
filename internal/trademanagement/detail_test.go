package trademanagement

import (
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
	"time-trading-server/internal/testfixture/brokerdeal"
)

type trades struct {
	db         *sql.DB
	management *Service
	bookings   *booking.Service
	requests   *buyrequest.Service
	now        time.Time
	slot       calendar.Slot
}

func newTrades(t *testing.T) *trades {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "trades.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.ExecContext(t.Context(), `INSERT INTO users(id,email,password_hash,created_at,updated_at) VALUES(1,'a','h',0,0),(2,'b','h',0,0),(3,'c','h',0,0),(4,'d','h',0,0);
 INSERT INTO profiles(user_id,handle,nickname,gender,city,created_at,updated_at) SELECT id,'USER'||id,email,'female','上海',0,0 FROM users;
 INSERT INTO seller_listings(user_id,first_listed_at,updated_at,expected_hourly_rate_cents) SELECT id,0,0,5000 FROM users WHERE id IN (2,3,4)`)
	if err != nil {
		t.Fatal(err)
	}
	f := &trades{db: db, now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return f.now }
	calendars := calendar.NewServiceWithClock(db, clock)
	f.requests = buyrequest.NewServiceWithClock(db, calendars, clock)
	f.bookings = booking.NewServiceWithClock(db, calendars, clock)
	f.management = &Service{db: db, now: clock}
	f.slot = calendar.Slot{StartAt: f.now.Add(72 * time.Hour), EndAt: f.now.Add(73 * time.Hour)}
	for _, id := range []int64{2, 3, 4} {
		if _, err := calendars.Create(t.Context(), id, calendar.AvailabilityInput{Slot: f.slot}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *trades) publish(t *testing.T, target *int64, w calendar.Slot, fileIDs ...string) int64 {
	t.Helper()
	owner := buyrequest.Owner{UserID: 1}
	r, _, err := f.requests.Create(t.Context(), owner, buyrequest.Patch{TargetUserID: buyrequest.Set(target), Title: buyrequest.Set("交流"), Details: buyrequest.Set("讨论摄影"), MeetingMode: buyrequest.Set("online"),
		AttachmentFileIDs: buyrequest.Set(fileIDs), DurationMinutes: buyrequest.Set(new(int64(60))), ExpectedTotalPriceCents: buyrequest.Set(new(int64(5000))), TimeWindows: buyrequest.Set([]calendar.Slot{w})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.requests.Publish(t.Context(), owner, r.ID); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func (f *trades) create(t *testing.T, id, seller int64, want error) booking.Booking {
	t.Helper()
	b, err := brokerdeal.Record(t.Context(), f.db, f.bookings, f.now, 1, seller, id, f.slot, "摄影", 6500)
	if !errors.Is(err, want) {
		t.Fatalf("create booking for %d: %v, want %v", id, err, want)
	}
	return b
}

func (f *trades) detail(t *testing.T, id int64) Detail {
	t.Helper()
	d, err := f.management.Detail(t.Context(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSlotReleaseAndStoppedMatchingWithPaidBooking(t *testing.T) {
	f := newTrades(t)
	ctx := t.Context()
	id := f.publish(t, nil, f.slot)
	a := f.create(t, id, 2, nil)
	b := f.create(t, id, 3, nil)
	c := f.create(t, id, 4, nil)
	f.create(t, id, 2, booking.ErrSourceFull)
	for _, who := range []int64{1, 2} {
		var err error
		a, err = f.bookings.Sign(ctx, who, a.ID, a.Version, a.LatestOffer.OfferNo)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.bookings.ConfirmPayment(ctx, 1, a.ID, a.Version); err != nil {
		t.Fatal(err)
	}
	f.create(t, id, 2, booking.ErrSourceFull)
	if _, err := f.bookings.Cancel(ctx, 3, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	f.create(t, id, 3, booking.ErrBuyerCalendarConflict)
	f.slot = calendar.Slot{StartAt: f.slot.EndAt, EndAt: f.slot.EndAt.Add(time.Hour)}
	if _, err := calendar.NewServiceWithClock(f.db, func() time.Time { return f.now }).Create(ctx, 3, calendar.AvailabilityInput{Slot: f.slot}); err != nil {
		t.Fatal(err)
	}
	replacement := f.create(t, id, 3, nil)
	d := f.detail(t, id)
	if d.Matching.SlotsUsed != 3 || !d.Matching.Open || d.Progress.Stage != "booked" || d.BuyRequest.Status != "in_progress" || !slices.Equal(d.Actions.CancelableBookingIDs, []int64{a.ID, c.ID, replacement.ID}) || len(d.Bookings) != 4 {
		t.Fatal(d)
	}
	if _, err := f.db.ExecContext(ctx, "UPDATE buy_request_publications SET matching_closed_at=?,matching_close_reason='stopped',updated_at=?,revision=revision+1 WHERE buy_request_id=?", f.now.Unix(), f.now.Unix(), id); err != nil {
		t.Fatal(err)
	}
	f.create(t, id, 3, booking.ErrSourceClosed)
	if d = f.detail(t, id); d.Matching.Open || d.BuyRequest.Status != "in_progress" || d.Actions.CanStopMatching {
		t.Fatal(d)
	}
	f.now = f.now.Add(time.Minute)
	for _, pending := range []booking.Booking{c, replacement} {
		if _, err := f.bookings.Cancel(ctx, 1, pending.ID, pending.Version); err != nil {
			t.Fatal(err)
		}
	}
	d = f.detail(t, id)
	if d.BuyRequest.Group != "ended" || d.BuyRequest.Status != "booked" || d.Bookings[0].Status != "scheduled" || d.Outcome == nil || d.Outcome.Reason != "booked" || !d.Outcome.EndedAt.Equal(f.now) || d.Actions.Primary != nil {
		t.Fatal(d)
	}
	f.now = a.LatestOffer.StartAt
	if c := f.detail(t, id).Bookings[0]; c.Status != "in_progress" {
		t.Fatal(c)
	}
	f.now = a.LatestOffer.EndAt
	if c := f.detail(t, id).Bookings[0]; c.Status != "awaiting_release" {
		t.Fatal(c)
	}
}

func TestMatchingDeadlineAndDirectedCancellation(t *testing.T) {
	f := newTrades(t)
	ctx := t.Context()
	directed := f.publish(t, new(int64(2)), f.slot)
	d := f.detail(t, directed)
	if d.BuyRequest.Target == nil || d.BuyRequest.Target.UserID != 2 || !d.Matching.Open || d.Matching.SlotsLimit != 1 || len(d.Bookings) != 0 {
		t.Fatal(d)
	}
	f.create(t, directed, 3, booking.ErrInvalidRequest)
	b := f.create(t, directed, 2, nil)
	f.create(t, directed, 2, booking.ErrSourceClosed)
	if _, err := f.bookings.Cancel(ctx, 2, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	d = f.detail(t, directed)
	if d.BuyRequest.Status != "cancelled" || d.Outcome == nil || d.Outcome.Reason != "seller_cancelled" || !d.Actions.CanReissue || d.Matching.CloseReason == nil || *d.Matching.CloseReason != "target_matched" {
		t.Fatal(d)
	}
	w := calendar.Slot{StartAt: f.now.Add(time.Hour), EndAt: f.now.Add(2 * time.Hour)}
	negotiating := f.publish(t, nil, w)
	empty := f.publish(t, nil, w)
	b = f.create(t, negotiating, 3, nil)
	f.now = w.EndAt.Add(-time.Nanosecond)
	if d = f.detail(t, negotiating); !d.Matching.Open {
		t.Fatal(d)
	}
	f.now = w.EndAt
	if _, err := f.db.ExecContext(ctx, "UPDATE buy_request_publications SET matching_closed_at=?,matching_close_reason='deadline' WHERE buy_request_id IN (?,?)", f.now.Unix(), negotiating, empty); err != nil {
		t.Fatal(err)
	}
	f.create(t, negotiating, 2, booking.ErrSourceClosed)
	d = f.detail(t, negotiating)
	if d.Matching.Open || !d.Matching.ClosedAt.Equal(w.EndAt) || *d.Matching.CloseReason != "deadline" || d.BuyRequest.Status != "in_progress" || d.Actions.CanStopMatching || d.Bookings[0].MyAction == nil {
		t.Fatal(d)
	}
	if _, err := f.bookings.Cancel(ctx, 1, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	if d = f.detail(t, negotiating); d.Outcome == nil || d.Outcome.Reason != "no_deal" || d.Progress.Stage != "negotiating" {
		t.Fatal(d)
	}
	if d = f.detail(t, empty); d.Outcome == nil || d.Outcome.Reason != "no_match" || d.Progress.Stage != "matching" || !d.Actions.CanReissue || d.Bookings == nil {
		t.Fatal(d)
	}
}

func TestActiveBudgetsAccumulateExactCents(t *testing.T) {
	f := newTrades(t)
	ctx := t.Context()
	owner := buyrequest.Owner{UserID: 1}
	for range 2 {
		r, _, err := f.requests.Create(ctx, owner, buyrequest.Patch{Title: buyrequest.Set("咨询"), Details: buyrequest.Set("讨论需求"), MeetingMode: buyrequest.Set("online"), ExpectedTotalPriceCents: buyrequest.Set(new(int64(math.MaxInt64))), TimeWindows: buyrequest.Set([]calendar.Slot{f.slot})})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.requests.Publish(ctx, owner, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	totals, err := f.management.Summary(ctx, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	active := totals.BuyRequests.Totals.Active
	if active.AmountCents.String() != "18446744073709551614" || active.UnknownDurationCount != 2 || active.Minutes != 0 {
		t.Fatal(active)
	}
}

func TestPaidContractsCountIndividuallyUnderOneRequest(t *testing.T) {
	f := newTrades(t)
	ctx := t.Context()
	id := f.publish(t, nil, calendar.Slot{StartAt: f.slot.StartAt, EndAt: f.slot.EndAt.Add(time.Hour)})
	for _, seller := range []int64{2, 3} {
		if seller == 3 {
			f.slot = calendar.Slot{StartAt: f.slot.EndAt, EndAt: f.slot.EndAt.Add(time.Hour)}
			calendars := calendar.NewServiceWithClock(f.db, func() time.Time { return f.now })
			if _, err := calendars.Create(ctx, seller, calendar.AvailabilityInput{Slot: f.slot}); err != nil {
				t.Fatal(err)
			}
		}
		b := f.create(t, id, seller, nil)
		for _, who := range []int64{seller, 1} {
			agreed, err := f.bookings.Sign(ctx, who, b.ID, b.Version, b.LatestOffer.OfferNo)
			if err != nil {
				t.Fatal(err)
			}
			b = agreed
		}
		if _, err := f.bookings.ConfirmPayment(ctx, 1, b.ID, b.Version); err != nil {
			t.Fatal(err)
		}
	}
	s, err := f.management.Summary(ctx, 1, "buyer")
	if err != nil {
		t.Fatal(err)
	}
	booked := Amount{Minutes: 120, AmountCents: 13000}
	if s.Bookings.Totals.Booked != booked || s.BuyRequests.Totals.Booked != booked || s.BuyRequests.Totals.Active.AmountCents.Int64() != 5000 || s.BuyRequests.Counts["in_progress"] != 1 {
		t.Fatal(s)
	}
}
