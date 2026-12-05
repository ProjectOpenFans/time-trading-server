package calendar

import (
	"database/sql"
	"testing"
	"time"
)

func TestSevenDayMinutesMatchPublicSlotsAcrossBeijingMidnight(t *testing.T) {
	s := newCalendarService(t)
	ctx := t.Context()
	day := time.Date(2030, 12, 28, 0, 0, 0, 0, time.FixedZone("北京时间", 8*60*60))
	second := day.AddDate(0, 0, 2).Add(10 * time.Hour)
	end := day.AddDate(0, 0, 7)
	open := func(id int64, start, finish time.Time, repeat string) {
		t.Helper()
		if _, err := s.Create(ctx, id, AvailabilityInput{Slot: Slot{start, finish}, Repeat: repeat}); err != nil {
			t.Fatal(err)
		}
	}
	open(1, day.Add(23*time.Hour), day.AddDate(0, 0, 1), "")
	first := second.AddDate(0, 0, -7)
	open(1, first, first.Add(time.Hour), Weekly)
	open(1, second.Add(40*time.Minute), second.Add(45*time.Minute), "")
	open(1, end.Add(-10*time.Minute), end.Add(20*time.Minute), "")
	open(1, end.Add(time.Hour), end.Add(2*time.Hour), "")
	open(2, second, second.Add(20*time.Minute), "")
	for _, change := range []DateOverride{
		{Slot{second.Add(4 * time.Minute), second.Add(30 * time.Minute)}, Unavailable},
		{Slot{second.Add(time.Hour), second.Add(70 * time.Minute)}, Available},
	} {
		if err := s.SetDateOverride(ctx, 1, change); err != nil {
			t.Fatal(err)
		}
	}
	midnight := day.AddDate(0, 0, 1)
	for _, tc := range []struct {
		now, until time.Time
		minutes    int64
	}{
		{midnight.Add(-5*time.Minute - 30*time.Second), end, 55},
		{midnight.Add(-5*time.Minute + time.Second), end, 50},
		{midnight, end.AddDate(0, 0, 1), 130},
	} {
		t.Run(tc.now.Format("15-04-05"), func(t *testing.T) {
			now := tc.now.UTC()
			window := NextSevenDays(now)
			if !window.From.Equal(now) || !window.To.Equal(tc.until) {
				t.Fatalf("seven-day window = %+v, want %v to %v", window, now, tc.until)
			}
			tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			minutes, err := SevenDayMinutesByUser(ctx, tx, []int64{1, 2}, now)
			if err != nil {
				t.Fatal(err)
			}
			for id, want := range map[int64]int64{1: tc.minutes, 2: 20} {
				public, err := PublicSlots(ctx, tx, id, window, now)
				if err != nil || TotalMinutes(public) != want || minutes[id] != want {
					t.Fatalf("user %d: discovery %d, public slots %+v, error %v, want %d minutes", id, minutes[id], public, err, want)
				}
			}
		})
	}
}
