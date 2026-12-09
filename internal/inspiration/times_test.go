package inspiration

import (
	"slices"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestCalendarIdeasRespectBeijingWeekBookingsAndRecent(t *testing.T) {
	begin := time.Date(2026, 12, 9, 23, 30, 0, 0, beijing)
	tomorrow := time.Date(2026, 12, 10, 0, 0, 0, 0, beijing)
	slot := func(from, to int) calendar.Slot {
		return calendar.Slot{StartAt: tomorrow.Add(time.Duration(from) * time.Hour), EndAt: tomorrow.Add(time.Duration(to) * time.Hour)}
	}
	week := calendar.Schedule{
		Window: calendar.NextSevenDays(begin),
		Rules: calendar.Rules{Availabilities: []calendar.Availability{{AvailabilityInput: calendar.AvailabilityInput{Slot: slot(10, 13)}}},
			DateOverrides: []calendar.DateOverride{{Slot: slot(9, 10), State: calendar.Unavailable}}},
		AvailableSlots: []calendar.Slot{slot(10, 12)},
		Events:         []calendar.Event{{Slot: slot(12, 14)}},
	}
	got := timeSuggestions(week, begin.UTC(), map[string]bool{textKey("12月10日14点到15点我可以接单"): true})
	if len(got) != 5 || !slices.Contains(got, "12月10日10点到11点先不接单了") {
		t.Fatal(got)
	}
	for _, text := range got {
		if strings.HasPrefix(text, "12月9日") || strings.HasPrefix(text, "12月16日") ||
			strings.HasPrefix(text, "12月10日9点") || strings.Contains(text, "12月10日14点到15点") ||
			strings.HasPrefix(text, "12月10日12点") || strings.HasPrefix(text, "12月10日13点") ||
			text == "12月10日10点到11点我可以接单" {
			t.Fatal("past, blocked, outside week or repeated", text)
		}
	}
	full := calendar.Slot{StartAt: begin, EndAt: week.To}
	week.Events = []calendar.Event{{Slot: full}}
	week.AvailableSlots = nil
	if got := timeSuggestions(week, begin, nil); len(got) != 0 {
		t.Fatal("entire week occupied", got)
	}
}
