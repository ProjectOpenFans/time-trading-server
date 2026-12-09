package inspiration

import (
	"fmt"
	"slices"
	"time"

	"time-trading-server/internal/calendar"
)

func timeSuggestions(schedule calendar.Schedule, now time.Time, seen map[string]bool) []string {
	var blocked []calendar.Slot
	for _, a := range schedule.Availabilities {
		blocked = append(blocked, a.Slot)
	}
	for _, d := range schedule.DateOverrides {
		blocked = append(blocked, d.Slot)
	}
	for _, e := range schedule.Events {
		blocked = append(blocked, e.Slot)
	}
	var additions, closures []string
	start := now.In(beijing)
	today := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, beijing)
	hours := []int{10, 14, 19, 12, 16, 20, 9, 18, 11, 15, 13, 17, 8, 21}

	for day := 0; day < 7; day++ {
		date := today.AddDate(0, 0, day)
		var newTime, closeTime string
		for _, hour := range suggestionHours(schedule.AvailableSlots, date, hours, day) {
			from := date.Add(time.Duration(hour) * time.Hour)
			to := from.Add(time.Hour)
			if from.Before(start) || to.After(schedule.To) {
				continue
			}
			span := fmt.Sprintf("%s%d点到%d点", date.Format("1月2日"), hour, hour+1)
			if closeTime == "" && slices.ContainsFunc(schedule.AvailableSlots, func(s calendar.Slot) bool {
				return !from.Before(s.StartAt) && !to.After(s.EndAt)
			}) {
				line := span + "先不接单了"
				if !seen[textKey(line)] {
					closeTime = line
				}
			}
			if newTime == "" && !slices.ContainsFunc(blocked, func(s calendar.Slot) bool {
				return from.Before(s.EndAt) && to.After(s.StartAt)
			}) {
				line := span + "我可以接单"
				if !seen[textKey(line)] {
					newTime = line
				}
			}
			if newTime != "" && closeTime != "" {
				break
			}
		}
		if newTime != "" {
			additions = append(additions, newTime)
		}
		if closeTime != "" {
			closures = append(closures, closeTime)
		}
	}
	closeCount := min(2, len(closures))
	addCount := min(5-closeCount, len(additions))
	return append(append([]string{}, additions[:addCount]...), closures[:closeCount]...)
}

func suggestionHours(open []calendar.Slot, date time.Time, usual []int, rotation int) []int {
	var hours []int
	tomorrow := date.AddDate(0, 0, 1)
	for _, slot := range open {
		if !slot.StartAt.Before(tomorrow) || !slot.EndAt.After(date) {
			continue
		}
		from, to := slot.StartAt.In(beijing), slot.EndAt.In(beijing)
		if !from.Before(date) {
			if from.Hour() > 0 {
				hours = append(hours, from.Hour()-1)
			}
			hours = append(hours, from.Hour())
		}
		if to.Before(tomorrow) {
			hours = append(hours, to.Hour())
		}
	}
	return append(append(hours, usual[rotation:]...), usual[:rotation]...)
}
