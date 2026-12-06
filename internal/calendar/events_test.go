package calendar

import (
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"
	"time-trading-server/internal/testfixture"
)

func TestBookingSlotCoverageAndSubtraction(t *testing.T) {
	base := time.Date(2030, 1, 4, 8, 0, 0, 0, time.UTC)
	slot := func(start, end int) Slot {
		return Slot{base.Add(time.Duration(start) * time.Minute), base.Add(time.Duration(end) * time.Minute)}
	}
	for _, tc := range []struct {
		name string
		open []Slot
		want bool
	}{
		{"single", []Slot{slot(0, 120)}, true},
		{"adjacent", []Slot{slot(0, 30), slot(30, 90)}, true},
		{"gap", []Slot{slot(0, 30), slot(45, 90)}, false},
		{"starts late", []Slot{slot(30, 90)}, false},
		{"ends early", []Slot{slot(0, 60)}, false},
	} {
		if got := coversSlot(tc.open, slot(15, 75)); got != tc.want {
			t.Errorf("%s: covered = %v, want %v", tc.name, got, tc.want)
		}
	}
	open := []Slot{slot(0, 60), slot(75, 120)}
	for _, tc := range []struct {
		name       string
		busy, want []Slot
	}{
		{"disjoint", []Slot{slot(-60, -15)}, open},
		{"touching", []Slot{slot(-15, 0), slot(60, 75), slot(120, 135)}, open},
		{"left", []Slot{slot(-15, 15)}, []Slot{slot(15, 60), slot(75, 120)}},
		{"right", []Slot{slot(45, 75)}, []Slot{slot(0, 45), slot(75, 120)}},
		{"inside", []Slot{slot(15, 30)}, []Slot{slot(0, 15), slot(30, 60), slot(75, 120)}},
		{"both segments", []Slot{slot(15, 90)}, []Slot{slot(0, 15), slot(90, 120)}},
		{"all", []Slot{slot(-15, 135)}, []Slot{}},
	} {
		if got := subtractSlots(open, tc.busy); !slices.Equal(got, tc.want) {
			t.Errorf("%s: free = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func seedCalendarBooking(ctx context.Context, tx *sql.Tx, id int64, slot Slot, now time.Time) error {
	_, err := testfixture.Booking(ctx, tx, 1, 2, &id, slot.StartAt, slot.EndAt, now, "meeting")
	if err != nil {
		return err
	}
	if err := testfixture.AcceptBoth(ctx, tx, id, now); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE bookings SET final_version_no=1,paid_at=?,state='paid',revision=4,next_deadline_at=? WHERE id=?", now.UnixMicro(), now.Add(7*24*time.Hour).UnixMicro(), id)
	return err
}

func TestBookingEventsInCalendarViews(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	start := time.Date(2030, 1, 4, 8, 0, 0, 0, time.UTC)
	now := start.Add(-48 * time.Hour)
	s.now = func() time.Time { return now }
	slot := Slot{start.Add(15 * time.Minute), start.Add(45 * time.Minute)}
	for _, open := range []Slot{{start, start.Add(30 * time.Minute)}, {start.Add(30 * time.Minute), start.Add(time.Hour)}} {
		if _, err := s.Create(ctx, 2, AvailabilityInput{Slot: open}); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := seedCalendarBooking(ctx, tx, 10, slot, now); err != nil {
		t.Fatal(err)
	}
	covered, err := s.CoversAvailability(ctx, tx, 2, slot)
	if err != nil || !covered {
		t.Fatalf("covered = %v, err = %v", covered, err)
	}
	if err := s.CreateBookingEvents(ctx, tx, 10, 1, 2, "meeting", slot, now); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	window := Window{slot.StartAt.Add(time.Nanosecond), slot.EndAt.Add(-time.Nanosecond)}
	for _, id := range []int64{1, 2} {
		own, err := s.OwnerCalendar(ctx, id, window)
		if err != nil || len(own.Events) != 1 {
			t.Fatalf("user %d: %+v, %v", id, own, err)
		}
		e := own.Events[0]
		if e.ID <= 0 || e.BookingID != 10 || e.Title != "meeting" || e.Slot != slot || e.CreatedAt != now {
			t.Fatalf("user %d: incomplete or clipped event %+v", id, e)
		}
	}
	window = Window{start, start.Add(time.Hour)}
	free, err := s.AvailableSlots(ctx, 2, window)
	want := []Slot{{start, slot.StartAt}, {slot.EndAt, window.To}}
	if err != nil || !slices.Equal(free, want) {
		t.Fatalf("available = %v, %v", free, err)
	}
	for _, id := range []int64{1, 2} {
		own, err := s.OwnerCalendar(ctx, id, Window{slot.EndAt, window.To})
		if err != nil || own.Events == nil || len(own.Events) != 0 {
			t.Fatalf("touching: %+v, %v", own, err)
		}
	}
}

func TestBookingCalendarSnapshotsDuringWrites(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	start := time.Date(2030, 1, 4, 8, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return start.Add(-48 * time.Hour) }
	first := Slot{start, start.Add(time.Hour)}
	second := Slot{first.EndAt, first.EndAt.Add(time.Hour)}
	window := Window{first.StartAt, second.EndAt}
	record, err := s.Create(ctx, 2, AvailabilityInput{Slot: first})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := seedCalendarBooking(ctx, tx, 1, first, s.now()); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateBookingEvents(ctx, tx, 1, 1, 2, "meeting", first, s.now()); err != nil {
		t.Fatal(err)
	}
	if err := seedCalendarBooking(ctx, tx, 2, second, s.now()); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	move := func(slot Slot) error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		start, end := slot.StartAt.Unix(), slot.EndAt.Unix()
		if _, err := tx.ExecContext(ctx, "UPDATE calendar_availabilities SET start_at=?,end_at=? WHERE id=?", start, end, record.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM calendar_events WHERE booking_id IN (1,2)"); err != nil {
			return err
		}
		bookingID := int64(1)
		if slot == second {
			bookingID = 2
		}
		if err := s.CreateBookingEvents(ctx, tx, bookingID, 1, 2, "meeting", slot, s.now()); err != nil {
			return err
		}
		return tx.Commit()
	}
	done := make(chan error, 1)
	go func() {
		for range 25 {
			if err := move(second); err != nil {
				done <- err
				return
			}
			if err := move(first); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	defer func() {
		if err := <-done; err != nil {
			t.Errorf("moving calendar: %v", err)
		}
	}()
	for range 50 {
		own, err := s.OwnerCalendar(ctx, 2, window)
		if err != nil || len(own.Availabilities) != 1 || len(own.Events) != 1 || own.Availabilities[0].Slot != own.Events[0].Slot {
			t.Fatalf("mixed owner calendar snapshot: %+v, %v", own, err)
		}
		free, err := s.AvailableSlots(ctx, 2, window)
		if err != nil || free == nil || len(free) != 0 {
			t.Fatalf("mixed public calendar snapshot: %v, %v", free, err)
		}
	}
}
