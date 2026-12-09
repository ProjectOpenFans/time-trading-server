package booking

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
	"time-trading-server/internal/testfixture"
)

type bookingFixture struct {
	*Service
	clock time.Time
	slot  calendar.Slot
}

func newBookingFixture(t *testing.T) *bookingFixture {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "booking.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.ExecContext(t.Context(), `INSERT INTO users (id,email,password_hash,created_at,updated_at) VALUES
		(1,'one','hash',0,0),(2,'two','hash',0,0),(3,'three','hash',0,0),(4,'four','hash',0,0)`)
	if err != nil {
		t.Fatal(err)
	}
	f := &bookingFixture{clock: time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)}
	now := func() time.Time { return f.clock }
	f.Service = NewService(db, calendar.NewServiceWithClock(db, now))
	f.Service.now = now
	start := f.clock.Add(72 * time.Hour)
	f.slot = calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	return f
}

func (f *bookingFixture) open(t *testing.T, seller int64, slot calendar.Slot) calendar.Availability {
	t.Helper()
	result, err := f.calendars.Create(t.Context(), seller, calendar.AvailabilityInput{Slot: slot})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (f *bookingFixture) offer(t *testing.T, buyer, seller int64, slot calendar.Slot) Agreement {
	t.Helper()
	id, err := testfixture.Publication(t.Context(), f.db, buyer, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	return Agreement{BuyRequestID: id, SellerID: seller, VersionInput: VersionInput{Slot: slot, Title: "  咨询  ", Details: "讨论约定主题", MeetingMode: "online", HourlyRateCents: 18000}}
}

func (f *bookingFixture) neutral(t *testing.T, buyer, seller int64, slot calendar.Slot) Booking {
	t.Helper()
	b, err := f.Create(t.Context(), buyer, f.offer(t, buyer, seller, slot))
	if err != nil {
		t.Fatal(err)
	}
	if b.LatestOffer.ProposerRole != Broker || b.BuyerAccepted || b.SellerAccepted || b.Status != Negotiating || b.ID <= 0 || b.LatestOffer.Title != "咨询" || b.Version != 1 || len(offerHistory(b)) != 1 || b.CreatedAt != f.clock.UTC().Truncate(time.Microsecond) || b.UpdatedAt != b.CreatedAt {
		t.Fatalf("created = %+v", b)
	}
	return b
}

func (f *bookingFixture) create(t *testing.T, buyer, seller int64, slot calendar.Slot) Booking {
	t.Helper()
	b := f.neutral(t, buyer, seller, slot)
	got, err := f.Accept(t.Context(), buyer, b.ID, b.Version)
	if err != nil || got.Status != Negotiating || !got.BuyerAccepted || got.SellerAccepted {
		t.Fatalf("buyer signature: %+v, %v", got, err)
	}
	return got
}

func (f *bookingFixture) state(t *testing.T, b Booking, want Status) {
	t.Helper()
	stored, err := f.Get(t.Context(), b.BuyerID, b.ID)
	if err != nil || stored.Status != want {
		t.Fatalf("booking %d = %+v, %v; want %s", b.ID, stored, err, want)
	}
	if (stored.PaymentDueAt != nil) != (want == AwaitingPayment) {
		t.Fatalf("booking %d: status %s, payment deadline %v", b.ID, want, stored.PaymentDueAt)
	}
	rows, err := f.db.QueryContext(t.Context(), "SELECT user_id FROM calendar_events WHERE booking_id = ? ORDER BY user_id", b.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var users []int64
	for rows.Next() {
		var user int64
		if err := rows.Scan(&user); err != nil {
			t.Fatal(err)
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var expected []int64
	if want == AwaitingPayment || want == Paid {
		expected = []int64{b.BuyerID, b.SellerID}
		slices.Sort(expected)
	}
	if !slices.Equal(users, expected) {
		t.Fatalf("booking %d: event owners = %v, want %v", b.ID, users, expected)
	}
}

func (f *bookingFixture) pay(t *testing.T, held Booking) Booking {
	t.Helper()
	paid, err := f.ConfirmPayment(t.Context(), held.BuyerID, held.ID, held.Version)
	if err != nil || paid.Status != Paid || paid.Version != held.Version+1 {
		t.Fatalf("confirm payment for booking %d: %+v, %v", held.ID, paid, err)
	}
	return paid
}

func TestBookingPendingExpiryAndRebooking(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	for _, seller := range []int64{2, 100} {
		if _, err := f.Create(ctx, 1, f.offer(t, 1, seller, f.slot)); !errors.Is(err, ErrSlotUnavailable) {
			t.Fatalf("seller %d: %v", seller, err)
		}
	}
	adjacent := calendar.Slot{StartAt: f.slot.EndAt, EndAt: f.slot.EndAt.Add(15 * time.Minute)}
	f.open(t, 2, calendar.Slot{StartAt: f.slot.StartAt, EndAt: adjacent.EndAt})
	old := f.create(t, 1, 2, f.slot)
	other := f.create(t, 3, 2, f.slot)
	f.create(t, 1, 2, adjacent)
	later := f.slot
	later.StartAt = later.StartAt.Add(15 * time.Minute)
	f.create(t, 1, 2, later)
	f.clock = f.slot.StartAt.Add(time.Nanosecond)
	if _, err := f.Create(ctx, 1, f.offer(t, 1, 2, f.slot)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatal(err)
	}
	if _, err := f.Accept(ctx, 2, old.ID, old.Version); !errors.Is(err, ErrVersionConflict) {
		t.Fatal(err)
	}
	rebooked := f.create(t, 1, 2, later)
	for _, expired := range []Booking{old, other} {
		f.state(t, expired, Cancelled)
		if _, err := f.Cancel(ctx, expired.BuyerID, expired.ID, expired.Version); !errors.Is(err, ErrVersionConflict) {
			t.Fatal(err)
		}
	}
	f.clock = later.StartAt.Add(-time.Nanosecond)
	f.create(t, 4, 2, later)
	if _, err := f.Accept(ctx, 2, rebooked.ID, rebooked.Version); err != nil {
		t.Fatal(err)
	}
	f.state(t, rebooked, AwaitingPayment)
}

func TestBookingAtNextWholeMinute(t *testing.T) {
	f := newBookingFixture(t)
	f.open(t, 2, f.slot)
	start := f.slot.StartAt.Add(3 * time.Minute)
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(5 * time.Minute)}
	f.clock = start.Add(-time.Second)
	b := f.create(t, 1, 2, slot)
	f.clock = start
	if _, err := f.Accept(t.Context(), 2, b.ID, b.Version); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("accept at start: %v", err)
	}
	f.state(t, b, Cancelled)
}

func TestBookingAndEventStorageMinuteBounds(t *testing.T) {
	f := newBookingFixture(t)
	f.open(t, 2, f.slot)
	b := f.create(t, 1, 2, f.slot)
	for _, table := range []struct{ name, insert string }{
		{"offer", `INSERT INTO booking_contract_versions (booking_id, version_no, proposed_by, start_at, end_at, total_price_cents,hourly_rate_cents,title,details,meeting_mode,created_at)
			VALUES (?, 2,'seller',?,?,100,1200,'meeting','details','online',0)`},
		{"event", `INSERT INTO calendar_events (booking_id, user_id, start_at, end_at, title, created_at)
			VALUES (?, 2, ?, ?, 'meeting', 0)`},
	} {
		t.Run(table.name, func(t *testing.T) {
			for _, bounds := range [][2]int64{{180, 420}, {181, 481}, {180, 481}, {180, 180 + 86400 + 60}} {
				if _, err := f.db.ExecContext(t.Context(), table.insert, b.ID, bounds[0], bounds[1]); err == nil {
					t.Fatalf("stored invalid bounds %v", bounds)
				}
			}
			if _, err := f.db.ExecContext(t.Context(), table.insert, b.ID, 180, 480); err != nil {
				t.Fatalf("5-minute interval: %v", err)
			}
		})
	}
}

func TestBookingUpgradeUsesExistingAvailability(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "existing.db")
	original, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	_, err = original.ExecContext(ctx, `
		DROP TABLE calendar_events;
		DROP TABLE booking_contract_acceptances;
		DROP TABLE booking_contract_versions;
		DROP TABLE bookings;
		INSERT INTO users (id,email,password_hash,created_at,updated_at)
		VALUES (1,'buyer','hash',0,0),(2,'seller','hash',0,0)`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 1, 1, 8, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	slot := calendar.Slot{StartAt: now.Add(72 * time.Hour), EndAt: now.Add(73 * time.Hour)}
	record, err := calendar.NewServiceWithClock(original, clock).Create(ctx, 2, calendar.AvailabilityInput{Slot: slot})
	if err != nil {
		t.Fatal(err)
	}
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	calendars := calendar.NewServiceWithClock(db, clock)
	service := NewService(db, calendars)
	service.now = clock
	f := &bookingFixture{Service: service, clock: now}
	b := f.create(t, 1, 2, slot)
	b, err = service.Sign(ctx, 2, b.ID, b.Version, b.LatestOffer.OfferNo)
	if err != nil {
		t.Fatal(err)
	}
	if err := calendars.Delete(ctx, 2, record.ID); err != nil {
		t.Fatal(err)
	}
	window := calendar.Window{From: slot.StartAt, To: slot.EndAt}
	own, err := calendars.OwnerCalendar(ctx, 2, window)
	if err != nil || len(own.Availabilities) != 0 || len(own.Events) != 1 || own.Events[0].BookingID != b.ID {
		t.Fatalf("deleted supply: %+v, %v", own, err)
	}
	if _, err := service.Cancel(ctx, 2, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	for _, user := range []int64{1, 2} {
		schedule, err := calendars.OwnerCalendar(ctx, user, window)
		if err != nil || len(schedule.Events) != 0 {
			t.Fatalf("user %d schedule: %+v, %v", user, schedule, err)
		}
	}
	free, err := calendars.AvailableSlots(ctx, 2, window)
	if err != nil || free == nil || len(free) != 0 {
		t.Fatalf("cancel restored deleted supply: %v, %v", free, err)
	}
}

func TestBookingChecksBothCalendarsAtAcceptance(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	mid := f.slot.StartAt.Add(30 * time.Minute)
	f.open(t, 2, calendar.Slot{StartAt: f.slot.StartAt, EndAt: mid})
	second := f.open(t, 2, calendar.Slot{StartAt: mid, EndAt: f.slot.EndAt})
	f.open(t, 4, f.slot)
	first := f.create(t, 1, 2, f.slot)
	sameSeller := f.create(t, 3, 2, f.slot)
	sameBuyer := f.create(t, 1, 4, f.slot)
	busyBuyer := f.neutral(t, 2, 4, f.slot)
	expectBoundBookings(t, f.calendars.Delete(ctx, 2, second.ID), first, sameSeller)
	accepted, err := f.Accept(ctx, 2, first.ID, first.Version)
	if err != nil {
		t.Fatal(err)
	}
	if covered, err := f.calendars.CoversAvailability(ctx, f.db, 2, second.Slot); err != nil || !covered {
		t.Fatalf("bound half still covered = %v, %v", covered, err)
	}
	if _, err := f.Accept(ctx, 2, sameSeller.ID, sameSeller.Version); !errors.Is(err, ErrSellerCalendarConflict) {
		t.Fatal(err)
	}
	if _, err := f.Accept(ctx, 4, sameBuyer.ID, sameBuyer.Version); !errors.Is(err, ErrBuyerCalendarConflict) {
		t.Fatal(err)
	}
	if _, err := f.Create(ctx, 4, f.offer(t, 4, 2, f.slot)); !errors.Is(err, ErrSlotUnavailable) {
		t.Fatal(err)
	}
	if _, err := f.Create(ctx, 2, f.offer(t, 2, 4, f.slot)); !errors.Is(err, ErrBuyerCalendarConflict) {
		t.Fatal(err)
	}
	if _, err := f.Accept(ctx, 4, busyBuyer.ID, busyBuyer.Version); !errors.Is(err, ErrBuyerCalendarConflict) {
		t.Fatal(err)
	}
	f.assertStored(t, busyBuyer)
	f.state(t, first, AwaitingPayment)
	f.state(t, sameBuyer, Negotiating)
	f.state(t, sameSeller, Negotiating)
	if _, err := f.Cancel(ctx, 1, first.ID, accepted.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Accept(ctx, 2, sameSeller.ID, sameSeller.Version); err != nil {
		t.Fatal(err)
	}
	f.state(t, sameSeller, AwaitingPayment)
}

func TestBookingCancellationDeadline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		actor int64
		late  time.Duration
		want  Status
	}{
		{"buyer just before deadline", 1, -time.Microsecond, Cancelled}, {"buyer at deadline", 1, 0, Paid}, {"seller at deadline", 2, 0, Cancelled},
		{"buyer one nanosecond late", 1, time.Nanosecond, Paid}, {"seller one nanosecond late", 2, time.Nanosecond, Cancelled},
		{"already ended", 1, 26 * time.Hour, Paid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBookingFixture(t)
			f.open(t, 2, f.slot)
			b := f.create(t, 1, 2, f.slot)
			held, err := f.Accept(t.Context(), 2, b.ID, b.Version)
			if err != nil {
				t.Fatal(err)
			}
			paid := f.pay(t, held)
			f.clock = f.slot.StartAt.Add(-24*time.Hour + tc.late)
			got, err := f.Cancel(t.Context(), tc.actor, b.ID, paid.Version)
			if tc.want == Cancelled {
				if err != nil || got.UpdatedAt != f.clock.Truncate(time.Microsecond) || got.Version != paid.Version+1 {
					t.Fatalf("cancel = %+v, %v", got, err)
				}
			} else if !errors.Is(err, ErrCancelDeadlinePassed) {
				t.Fatal(err)
			}
			f.state(t, b, tc.want)
		})
	}
}

func TestBookingEventFailureRollsBack(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	f.open(t, 2, f.slot)
	b := f.create(t, 1, 2, f.slot)
	expectBoundBookings(t, f.calendars.SetDateOverride(ctx, 2, calendar.DateOverride{Slot: f.slot, State: calendar.Unavailable}), b)
	f.clock = f.clock.Add(time.Hour)
	_, err := f.db.ExecContext(ctx, `CREATE TRIGGER stop_second BEFORE INSERT ON calendar_events
		WHEN NEW.user_id = 2 BEGIN SELECT RAISE(ABORT,'second event failed'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Accept(ctx, 2, b.ID, b.Version); err == nil {
		t.Fatal("accepted without both events")
	}
	f.state(t, b, Negotiating)
	assertSellerSlots(t, f, f.slot, f.slot)
	stored, err := f.Get(ctx, 1, b.ID)
	if err != nil || !sameBookingFacts(stored, b) {
		t.Fatalf("partially updated: %+v, %v", stored, err)
	}
	if _, err := f.db.ExecContext(ctx, "DROP TRIGGER stop_second"); err != nil {
		t.Fatal(err)
	}
	accepted, err := f.Accept(ctx, 2, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.db.ExecContext(ctx, `CREATE TRIGGER stop_delete BEFORE DELETE ON calendar_events
		WHEN OLD.user_id = 2 BEGIN SELECT RAISE(ABORT,'delete failed'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Cancel(ctx, 1, b.ID, accepted.Version); err == nil {
		t.Fatal("cancelled without removing both events")
	}
	f.state(t, b, AwaitingPayment)
	stored, err = f.Get(ctx, 2, b.ID)
	if err != nil || !sameBookingFacts(stored, accepted) {
		t.Fatalf("failed cancellation altered booking: %+v, %v", stored, err)
	}
}

func TestBookingWriteCleansUpConnection(t *testing.T) {
	f := newBookingFixture(t)
	f.db.SetMaxOpenConns(1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := WithCurrent(ctx, f.db, f.now, func(conn *sql.Conn, _ time.Time) error {
		if _, err := conn.ExecContext(ctx, "DELETE FROM users WHERE id=1"); err != nil {
			return err
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled write = %v", err)
	}
	var users int
	if err := f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM users").Scan(&users); err != nil || users != 4 {
		t.Fatalf("users = %d, %v", users, err)
	}
	_, err = f.db.ExecContext(t.Context(), "CREATE TEMP TABLE connection_marker (id INTEGER)")
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("forced rollback")
	err = WithCurrent(t.Context(), f.db, f.now, func(conn *sql.Conn, _ time.Time) error {
		if _, err := conn.ExecContext(t.Context(), "ROLLBACK"); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	var markers int
	if err := f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_temp_master WHERE name='connection_marker'").Scan(&markers); err != nil || markers != 0 {
		t.Fatalf("unclean connection reused: markers = %d, %v", markers, err)
	}
}

func TestBookingListAndParticipantRetention(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	for _, id := range []int64{1, 2, 4} {
		f.open(t, id, f.slot)
	}
	first := f.create(t, 1, 2, f.slot)
	second := f.create(t, 3, 1, f.slot)
	unrelated := f.create(t, 3, 4, f.slot)
	held, err := f.Accept(ctx, 2, first.ID, first.Version)
	if err != nil {
		t.Fatal(err)
	}
	f.pay(t, held)
	if _, err := f.Cancel(ctx, 1, second.ID, second.Version); err != nil {
		t.Fatal(err)
	}
	page, err := f.List(ctx, 1, ListFilter{Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != second.ID || page.Next == nil || page.Next.ID != second.ID {
		t.Fatalf("first page: %+v, %v", page, err)
	}
	page, err = f.List(ctx, 1, ListFilter{Limit: 1, After: page.Next})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != first.ID || page.Next != nil {
		t.Fatalf("second page: %+v, %v", page, err)
	}
	for _, tc := range []struct {
		role   string
		status Status
		id     int64
	}{
		{"buyer", Paid, first.ID}, {"buyer", AwaitingPayment, 0}, {"seller", Cancelled, second.ID}, {"", Cancelled, second.ID}, {"buyer", Cancelled, 0},
	} {
		page, err := f.List(ctx, 1, ListFilter{Limit: 20, Role: tc.role, Status: tc.status})
		if err != nil || page.Items == nil || page.Next != nil {
			t.Fatalf("%+v: %+v, %v", tc, page, err)
		}
		if tc.id == 0 && len(page.Items) != 0 || tc.id != 0 && (len(page.Items) != 1 || page.Items[0].ID != tc.id) {
			t.Fatalf("%+v: %+v", tc, page)
		}
	}
	if _, err := f.db.ExecContext(ctx, "DELETE FROM users WHERE id=1"); err == nil {
		t.Fatal("deleted a participant in a published trade")
	}
	f.state(t, first, Paid)
	f.state(t, second, Cancelled)
	f.state(t, unrelated, Negotiating)
}

func offerHistory(b Booking) []Offer {
	result := make([]Offer, 0, len(b.Versions))
	counts := map[Role]int{}
	for _, v := range b.Versions {
		if v.ProposedBy != Broker {
			counts[v.ProposedBy]++
		}
		t := v.Terms
		result = append(result, Offer{OfferNo: v.VersionNo, ProposerRole: v.ProposedBy, ProposerNo: counts[v.ProposedBy], CreatedAt: v.CreatedAt, Terms: Terms{t.Slot, t.TotalPriceCents, t.Title}})
	}
	return result
}

func (f *bookingFixture) Accept(ctx context.Context, actor, id, revision int64) (Booking, error) {
	var version int
	if err := f.db.QueryRowContext(ctx, "SELECT coalesce(max(version_no),0) FROM booking_contract_versions WHERE booking_id=?", id).Scan(&version); err != nil {
		return Booking{}, err
	}
	return f.Sign(ctx, actor, id, revision, version)
}

func (f *bookingFixture) AddOffer(ctx context.Context, actor, id, revision int64, terms Terms) (Booking, error) {
	var version int
	if err := f.db.QueryRowContext(ctx, "SELECT max(version_no) FROM booking_contract_versions WHERE booking_id=?", id).Scan(&version); err != nil {
		return Booking{}, err
	}
	minutes := int64(terms.EndAt.Sub(terms.StartAt) / time.Minute)
	var rate int64
	if minutes > 0 {
		rate = terms.PriceCents * 60 / minutes
	}
	return f.Propose(ctx, actor, id, revision, version, VersionInput{Slot: terms.Slot, Title: terms.Title, Details: "讨论约定主题", MeetingMode: "online", HourlyRateCents: rate, AttachmentFileIDs: []string{}})
}

func sameBookingFacts(a, b Booking) bool {
	a.asOf = b.asOf
	a.sellerBusy, a.buyerBusy = b.sellerBusy, b.buyerBusy
	return reflect.DeepEqual(a, b)
}

func (f *bookingFixture) Create(ctx context.Context, buyer int64, in Agreement) (Booking, error) {
	var b Booking
	err := WithCurrent(ctx, f.db, f.now, func(conn *sql.Conn, now time.Time) error {
		var err error
		b, err = f.CreateAgreement(ctx, conn, buyer, in, now)
		return err
	})
	return b, err
}
