package calendar

import (
	"testing"
	"time"
)

func TestProfileWeeklyCutAndSingleDayException(t *testing.T) {
	start := time.Date(2027, 2, 6, 4, 0, 0, 0, time.UTC)
	rules := Rules{}
	change := func(s Slot, weekly, open bool) {
		t.Helper()
		if changed, err := rules.SetOpening(s, weekly, open); err != nil || !changed {
			t.Fatal(s, err, changed)
		}
	}
	day := func(hours, duration int) Slot {
		a := start.Add(time.Duration(hours) * time.Hour)
		return Slot{a, a.Add(time.Duration(duration) * time.Hour)}
	}
	change(day(0, 6), true, true)
	change(day(2, 2), true, false)
	if len(rules.Availabilities) != 2 {
		t.Fatal(rules)
	}
	week := 7 * 24
	open := func(s Slot) time.Duration { return time.Duration(TotalMinutes(rules.coverage(s))) * time.Minute }
	if got := open(day(week, 6)); got != 4*time.Hour {
		t.Fatal("weekly cut", got)
	}
	change(day(week, 6), false, false)
	if got := open(day(week, 6)); got != 0 {
		t.Fatal("one day off", got)
	}
	if got := open(day(2*week, 6)); got != 4*time.Hour {
		t.Fatal("next week changed", got)
	}
	change(day(week+1, 1), false, true)
	if got := open(day(week, 6)); got != time.Hour {
		t.Fatal("specific hours reopened", got)
	}
	if changed, err := rules.SetOpening(day(2*week, 2), true, true); err != nil || changed {
		t.Fatal("already open", err, changed)
	}
}
