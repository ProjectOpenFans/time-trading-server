package calendar

import (
	"testing"
	"time"
)

func TestWeeklyAvailabilityAcrossBeijingMidnight(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	beijing := time.FixedZone("北京时间", 8*60*60)
	start := time.Date(2030, 1, 4, 23, 57, 0, 0, beijing).UTC()
	const duration = 23 * time.Minute
	const week = 7 * 24 * time.Hour
	first := Slot{start, start.Add(duration)}
	rule, err := s.Create(ctx, 1, AvailabilityInput{Slot: first, Repeat: Weekly})
	if err != nil {
		t.Fatal(err)
	}
	next := start.Add(week)
	distant := time.Unix(start.Unix()+20_000*7*86400, 0).UTC()
	for _, tc := range []struct {
		name   string
		window Window
		starts []time.Time
	}{
		{"before first Friday", Window{start.Add(-week), start}, nil},
		{"both Fridays", Window{first.EndAt.Add(-time.Nanosecond), next.Add(time.Nanosecond)}, []time.Time{start, next}},
		{"Saturday morning", Window{next.Add(5 * time.Minute), next.Add(10 * time.Minute)}, []time.Time{next}},
		{"touches both ends", Window{first.EndAt, next}, nil},
		{"many weeks from first Friday", Window{distant, distant.Add(duration)}, []time.Time{distant}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			own, err := s.OwnerCalendar(ctx, 1, tc.window)
			if err != nil || len(own.Availabilities) != len(tc.starts) {
				t.Fatalf("owner calendar = %+v, error = %v", own, err)
			}
			for i, a := range own.Availabilities {
				want := Slot{tc.starts[i], tc.starts[i].Add(duration)}
				if a.Slot != want || a.ID != rule.ID || a.Repeat != Weekly || a.FirstSlot == nil || *a.FirstSlot != first {
					t.Errorf("occurrence = %+v, want slot %v of rule %d", a, want, rule.ID)
				}
			}
		})
	}
}

func TestWeeklyOccurrenceAtRFC3339UpperBound(t *testing.T) {
	s := newCalendarService(t)
	last := time.Date(9999, 12, 31, 23, 59, 0, 0, time.UTC)
	start := last.Add(-5 * time.Minute)
	first := start.AddDate(0, 0, -7)
	_, err := s.Create(t.Context(), 1, AvailabilityInput{Slot: Slot{first, first.Add(time.Hour)}, Repeat: Weekly})
	if err != nil {
		t.Fatal(err)
	}
	window := Window{start, last.Add(time.Second)}
	own, err := s.OwnerCalendar(t.Context(), 1, window)
	want := Slot{start, last}
	if err != nil || len(own.Availabilities) != 1 || own.Availabilities[0].Slot != want {
		t.Fatalf("occurrence at last representable minute = %+v, %v", own, err)
	}
}
