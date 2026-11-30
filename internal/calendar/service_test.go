package calendar

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/sqlite"
)

func newCalendarService(t *testing.T) *Service {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "calendar.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.ExecContext(t.Context(), `
		INSERT INTO users (id, email, password_hash, created_at, updated_at)
		VALUES (1, 'first@example.com', 'hash', 0, 0), (2, 'second@example.com', 'hash', 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	return NewService(db)
}

func TestAvailabilityWritesAndOwnership(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	start := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	now := start.Add(48*time.Hour + 123*time.Millisecond)
	s.now = func() time.Time { return now }
	first, err := s.Create(ctx, 1, AvailabilityInput{Slot: Slot{start, start.Add(30 * time.Minute)}})
	if err != nil || first.ID <= 0 || first.CreatedAt != now.Truncate(time.Second) || first.UpdatedAt != first.CreatedAt {
		t.Fatalf("create = %+v, error = %v", first, err)
	}
	second, err := s.Create(ctx, 1, AvailabilityInput{Slot: Slot{first.EndAt, start.Add(time.Hour)}})
	if err != nil || second.ID == first.ID {
		t.Fatalf("adjacent record = %+v, error = %v", second, err)
	}
	other, err := s.Create(ctx, 2, first.AvailabilityInput)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, 1, first.AvailabilityInput); !errors.Is(err, ErrAvailabilityConflict) {
		t.Fatalf("duplicate create: %v", err)
	}

	changed := AvailabilityInput{Slot: Slot{start.Add(15 * time.Minute), first.EndAt}}
	updated, err := s.Update(ctx, 1, first.ID, changed)
	if err != nil || updated.AvailabilityInput != changed || updated.CreatedAt != first.CreatedAt || updated.UpdatedAt != first.UpdatedAt {
		t.Fatalf("same-second update = %+v, error = %v", updated, err)
	}
	now = now.Add(time.Second)
	repeated, err := s.Update(ctx, 1, first.ID, changed)
	if err != nil || repeated.CreatedAt != first.CreatedAt || repeated.UpdatedAt != now.Truncate(time.Second) {
		t.Fatalf("resubmission = %+v, error = %v", repeated, err)
	}
	now = now.Add(time.Minute)
	if _, err := s.Update(ctx, 1, first.ID, AvailabilityInput{Slot: Slot{start, second.EndAt}}); !errors.Is(err, ErrAvailabilityConflict) {
		t.Fatalf("overlapping update: %v", err)
	}
	for _, target := range []struct{ userID, recordID int64 }{{2, first.ID}, {1, 999}} {
		if _, err := s.Update(ctx, target.userID, target.recordID, other.AvailabilityInput); !errors.Is(err, ErrAvailabilityNotFound) {
			t.Fatalf("update %+v: %v", target, err)
		}
		if err := s.Delete(ctx, target.userID, target.recordID); !errors.Is(err, ErrAvailabilityNotFound) {
			t.Fatalf("delete %+v: %v", target, err)
		}
	}
	window := Window{start, start.Add(time.Hour)}
	got, err := s.List(ctx, 1, window)
	if err != nil || !slices.Equal(got, []Availability{repeated, second}) {
		t.Fatalf("after rejected writes: records = %+v, error = %v", got, err)
	}
	if err := s.Delete(ctx, 1, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, 1, second.ID); !errors.Is(err, ErrAvailabilityNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, "DELETE FROM users WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	got, err = s.List(ctx, 1, window)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("after cascade: records = %+v, error = %v", got, err)
	}
	got, err = s.List(ctx, 2, window)
	if err != nil || !slices.Equal(got, []Availability{other}) {
		t.Fatalf("other user: records = %+v, error = %v", got, err)
	}
}

func TestCalendarWindowIntersectionsAndCutoff(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	start := time.Unix(-900, 0).UTC()
	after, err := s.Create(ctx, 1, AvailabilityInput{Slot: Slot{start, start.Add(30 * time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.Create(ctx, 1, AvailabilityInput{Slot: Slot{start.Add(-15 * time.Minute), start}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		window Window
		want   []Availability
	}{
		{Window{start.Add(-time.Nanosecond), start.Add(time.Nanosecond)}, []Availability{before, after}},
		{Window{start.Add(-time.Nanosecond), start}, []Availability{before}},
		{Window{start, start.Add(time.Nanosecond)}, []Availability{after}},
	} {
		got, err := s.List(ctx, 1, tc.window)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("window %v: records = %+v, error = %v", tc.window, got, err)
		}
	}

	window := Window{before.StartAt, after.EndAt}
	for _, tc := range []struct {
		now  time.Time
		want []Slot
	}{
		{start, []Slot{{start, after.EndAt}}},
		{start.Add(time.Nanosecond), []Slot{{start.Add(time.Minute), after.EndAt}}},
		{after.EndAt, []Slot{}},
	} {
		calls := 0
		s.now = func() time.Time {
			calls++
			return tc.now
		}
		got, err := s.AvailableSlots(ctx, 1, window)
		if err != nil || calls != 1 || got == nil || !slices.Equal(got, tc.want) {
			t.Errorf("now %v: slots = %v, clock calls = %d, error = %v", tc.now, got, calls, err)
		}
	}
}

func TestConcurrentAvailabilityCreation(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	start := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	slot := Slot{start, start.Add(time.Hour)}
	const writers = 8
	begin := make(chan struct{})
	results := make(chan error, writers)
	for range writers {
		go func() {
			<-begin
			_, err := s.Create(ctx, 1, AvailabilityInput{Slot: slot})
			results <- err
		}()
	}
	close(begin)
	var successes, conflicts int
	for range writers {
		err := <-results
		switch {
		case err == nil:
			successes++
		case errors.Is(err, ErrAvailabilityConflict):
			conflicts++
		default:
			t.Errorf("unexpected write error: %v", err)
		}
	}
	records, err := s.List(ctx, 1, Window{slot.StartAt, slot.EndAt})
	if err != nil || successes != 1 || conflicts != writers-1 || len(records) != 1 || records[0].Slot != slot {
		t.Fatalf("successes = %d, conflicts = %d, records = %v, error = %v", successes, conflicts, records, err)
	}
}

func TestAvailabilityTableChecks(t *testing.T) {
	s := newCalendarService(t)
	const insert = "INSERT INTO calendar_availabilities (user_id, start_at, end_at, created_at, updated_at) VALUES (1, ?, ?, 0, 0)"
	for _, bounds := range [][2]any{{1, 900}, {0, 901}, {0.5, 900}, {900, 900}, {900, 0}, {60, 300}, {0, 299}, {0, 31*86400 + 60}} {
		if _, err := s.db.ExecContext(t.Context(), insert, bounds[0], bounds[1]); err == nil {
			t.Errorf("stored invalid bounds %v", bounds)
		}
	}
	if _, err := s.db.ExecContext(t.Context(), insert, 180, 480); err != nil {
		t.Fatalf("5-minute record: %v", err)
	}
	if _, err := s.db.ExecContext(t.Context(), insert, 0, 31*86400); err != nil {
		t.Fatalf("31-day record: %v", err)
	}
}
