package calendar

import (
	"slices"
	"testing"
	"time"
)

func TestAvailabilityAndWindowBounds(t *testing.T) {
	start := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		start, end time.Time
		valid      bool
	}{
		{"minimum", start, start.Add(15 * time.Minute), true},
		{"maximum", start, start.Add(31 * 24 * time.Hour), true},
		{"over maximum", start, start.Add(31*24*time.Hour + 15*time.Minute), false},
		{"equal", start, start, false},
		{"reversed", start, start.Add(-time.Hour), false},
		{"fractional start", start.Add(time.Nanosecond), start.Add(time.Hour), false},
		{"off-grid end", start, start.Add(15*time.Minute + time.Second), false},
		{"aligned instant with odd offset", start.In(time.FixedZone("offset", 60)), start.Add(time.Hour), true},
		{"off-grid UTC instant", time.Date(2026, 11, 25, 10, 0, 0, 0, time.FixedZone("offset", 60)), start.Add(time.Hour), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := (Slot{tc.start, tc.end}).valid(); got != tc.valid {
				t.Fatalf("valid = %v, want %v", got, tc.valid)
			}
		})
	}
	for _, tc := range []struct {
		span  time.Duration
		valid bool
	}{{time.Nanosecond, true}, {62 * 24 * time.Hour, true}, {62*24*time.Hour + time.Nanosecond, false}, {0, false}, {-time.Second, false}} {
		if got := (Window{start, start.Add(tc.span)}).valid(); got != tc.valid {
			t.Errorf("window span %v: valid = %v, want %v", tc.span, got, tc.valid)
		}
	}
}

func TestQuarterHourCutoff(t *testing.T) {
	base := time.Unix(-900, 0).UTC()
	for _, tc := range []struct{ at, want time.Duration }{
		{0, 0}, {time.Nanosecond, 15 * time.Minute}, {3 * time.Minute, 15 * time.Minute},
		{15*time.Minute - time.Nanosecond, 15 * time.Minute}, {15 * time.Minute, 15 * time.Minute},
	} {
		if got := ceilToQuarterHour(base.Add(tc.at)); got != base.Add(tc.want) {
			t.Errorf("cutoff at %s = %s, want %s", base.Add(tc.at), got, base.Add(tc.want))
		}
	}
}

func TestAvailableSlotsMergeBeforeClipping(t *testing.T) {
	base := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	ordered := []Slot{{at(0), at(15)}, {at(15), at(30)}, {at(45), at(60)}}
	from := at(7).Add(time.Nanosecond)
	for _, tc := range []struct {
		window Window
		want   []Slot
	}{
		{Window{from, at(22).Add(time.Nanosecond)}, []Slot{{from, at(22).Add(time.Nanosecond)}}},
		{Window{from, at(22)}, []Slot{}},
		{Window{at(7), at(14)}, []Slot{}},
		{Window{at(7), at(60)}, []Slot{{at(7), at(30)}, {at(45), at(60)}}},
	} {
		got := tc.window.availableSlots(ordered)
		if got == nil || !slices.Equal(got, tc.want) {
			t.Errorf("window %v: slots = %v, want %v", tc.window, got, tc.want)
		}
	}
}
