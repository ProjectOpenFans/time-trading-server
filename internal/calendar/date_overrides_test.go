package calendar

import (
	"slices"
	"testing"
	"time"
)

func TestDateOverrideFollowsPersonAcrossOverlappingRules(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	friday := time.Date(2030, 1, 4, 18, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return friday.Add(-time.Hour) }
	slot := func(week, from, to int) Slot {
		at := friday.AddDate(0, 0, week*7)
		return Slot{at.Add(time.Duration(from) * time.Minute), at.Add(time.Duration(to) * time.Minute)}
	}
	for _, user := range []int64{1, 2} {
		if _, err := s.Create(ctx, user, AvailabilityInput{slot(0, 0, 120), Weekly}); err != nil {
			t.Fatal(err)
		}
	}
	change := DateOverride{slot(1, 30, 90), Unavailable}
	if err := s.SetDateOverride(ctx, 1, change); err != nil {
		t.Fatal(err)
	}
	for _, input := range []AvailabilityInput{{slot(0, 45, 105), Weekly}, {slot(1, 60, 150), ""}} {
		if _, err := s.Create(ctx, 1, input); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		user int64
		week int
		want []Slot
	}{
		{1, 0, []Slot{slot(0, 0, 120)}},
		{1, 1, []Slot{slot(1, 0, 30), slot(1, 90, 150)}},
		{1, 2, []Slot{slot(2, 0, 120)}},
		{2, 1, []Slot{slot(1, 0, 120)}},
	} {
		span := slot(tc.week, 0, 180)
		window := Window{span.StartAt, span.EndAt}
		free, err := s.AvailableSlots(ctx, tc.user, window)
		if err != nil || !slices.Equal(free, tc.want) {
			t.Fatalf("user %d week %d: got %v, want %v, err %v", tc.user, tc.week, free, tc.want, err)
		}
		own, err := s.OwnerCalendar(ctx, tc.user, window)
		if err != nil || !slices.Equal(own.AvailableSlots, free) {
			t.Fatal(own, err)
		}
		if tc.user == 1 && tc.week == 1 && (!slices.Equal(own.DateOverrides, []DateOverride{change}) || len(own.Availabilities) != 3) {
			t.Fatal("owner rules", own.Rules)
		}
	}
	if covers, err := s.CoversAvailability(ctx, s.db, 1, slot(1, 15, 45)); err != nil || covers {
		t.Fatal("partly closed slot", covers, err)
	}
	span := slot(1, 0, 150)
	for _, minutes := range []int64{60, 61} {
		ok, err := s.HasAvailableMinutes(ctx, s.db, 1, Window{span.StartAt, span.EndAt}, minutes)
		if err != nil || ok != (minutes == 60) {
			t.Fatal("continuous minutes", minutes, ok, err)
		}
	}
}

func TestWholeDayOverrideSplitMergeAndRestore(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	midnight := time.Date(2030, 1, 5, 0, 0, 0, 0, time.FixedZone("北京时间", 8*3600)).UTC()
	s.now = func() time.Time { return midnight.Add(-24 * time.Hour) }
	slot := func(from, to int) Slot {
		return Slot{midnight.Add(time.Duration(from) * time.Minute), midnight.Add(time.Duration(to) * time.Minute)}
	}
	rule := slot(-30, 30)
	if _, err := s.Create(ctx, 1, AvailabilityInput{rule, Weekly}); err != nil {
		t.Fatal(err)
	}
	window := Window{rule.StartAt, slot(0, 1440).EndAt}
	for _, tc := range []struct {
		change DateOverride
		want   []DateOverride
		free   []Slot
	}{
		{DateOverride{slot(0, 1440), Unavailable}, []DateOverride{{slot(0, 1440), Unavailable}}, []Slot{slot(-30, 0)}},
		{DateOverride{slot(600, 660), Available}, []DateOverride{{slot(0, 600), Unavailable}, {slot(600, 660), Available}, {slot(660, 1440), Unavailable}}, []Slot{slot(-30, 0), slot(600, 660)}},
		{DateOverride{slot(601, 659), Inherit}, []DateOverride{{slot(0, 600), Unavailable}, {slot(600, 601), Available}, {slot(659, 660), Available}, {slot(660, 1440), Unavailable}}, []Slot{slot(-30, 0)}},
		{DateOverride{slot(600, 601), Inherit}, []DateOverride{{slot(0, 600), Unavailable}, {slot(659, 660), Available}, {slot(660, 1440), Unavailable}}, []Slot{slot(-30, 0)}},
		{DateOverride{slot(600, 660), Unavailable}, []DateOverride{{slot(0, 1440), Unavailable}}, []Slot{slot(-30, 0)}},
		{DateOverride{slot(0, 1440), Inherit}, nil, []Slot{rule}},
	} {
		for range 2 {
			if err := s.SetDateOverride(ctx, 1, tc.change); err != nil {
				t.Fatal(err)
			}
			own, err := s.OwnerCalendar(ctx, 1, window)
			if err != nil || !slices.Equal(own.DateOverrides, tc.want) || !slices.Equal(own.AvailableSlots, tc.free) {
				t.Fatalf("apply %v: got %v, %v, err %v", tc.change, own.DateOverrides, own.AvailableSlots, err)
			}
		}
	}
}

func TestFutureAvailabilityBeyondFullyClosedWindow(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	start := time.Date(2030, 1, 4, 18, 0, 0, 0, time.UTC)
	if _, err := s.Create(ctx, 1, AvailabilityInput{Slot{start, start.Add(time.Hour)}, Weekly}); err != nil {
		t.Fatal(err)
	}
	for _, day := range []int{0, 31} {
		closed := Slot{start.AddDate(0, 0, day), start.AddDate(0, 0, day+31)}
		if err := s.SetDateOverride(ctx, 1, DateOverride{closed, Unavailable}); err != nil {
			t.Fatal(err)
		}
	}
	distant := start.AddDate(1, 0, 0)
	if err := s.SetDateOverride(ctx, 2, DateOverride{Slot{distant, distant.Add(time.Hour)}, Available}); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, id := range []int64{1, 2} {
		if ok, err := s.HasAvailableMinutes(ctx, tx, id, Window{start, start.AddDate(0, 0, 62)}, 5); err != nil || ok {
			t.Fatal("covered window", id, ok, err)
		}
		if ok, err := HasFutureAvailability(ctx, tx, id, start); err != nil || !ok {
			t.Fatal("later opening", id, ok, err)
		}
	}
}

func TestConcurrentDateOverridesPreserveAdjacentEdits(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	start := time.Date(2030, 1, 4, 18, 0, 0, 0, time.UTC)
	middle, end := start.Add(time.Hour), start.Add(2*time.Hour)
	begin := make(chan struct{})
	done := make(chan error, 2)
	for _, slot := range []Slot{{start, middle}, {middle, end}} {
		go func() {
			<-begin
			done <- s.SetDateOverride(ctx, 1, DateOverride{slot, Unavailable})
		}()
	}
	close(begin)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	own, err := s.OwnerCalendar(ctx, 1, Window{start, end})
	if err != nil || !slices.Equal(own.DateOverrides, []DateOverride{{Slot{start, end}, Unavailable}}) {
		t.Fatal(own, err)
	}
}
