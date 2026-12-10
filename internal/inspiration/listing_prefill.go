package inspiration

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/tradeprice"
)

type ListingPrefill struct {
	ExpectedHourlyRateCents *int64                       `json:"expected_hourly_rate_cents,omitempty"`
	TradingPreferences      []string                     `json:"trading_preferences,omitempty"`
	Weekly                  []calendar.AvailabilityInput `json:"weekly_availabilities,omitempty"`
	OneTime                 []calendar.AvailabilityInput `json:"one_time_availabilities,omitempty"`
}

func listingPrefill(out agent.ListingIntakeOutput, now time.Time) (*ListingPrefill, error) {
	p := ListingPrefill{ExpectedHourlyRateCents: out.ExpectedHourlyRateCents}
	if rate := p.ExpectedHourlyRateCents; rate != nil && !tradeprice.ValidRate(*rate) {
		return nil, fmt.Errorf("%w: invalid listing rate", agent.ErrInvalidOutput)
	}
	if out.TradingPreferences != nil {
		for _, item := range *out.TradingPreferences {
			item = strings.TrimSpace(item)
			if item == "" || strings.ContainsAny(item, "\r\n\x00") {
				return nil, fmt.Errorf("%w: invalid preference", agent.ErrInvalidOutput)
			}
			if !slices.Contains(p.TradingPreferences, item) {
				p.TradingPreferences = append(p.TradingPreferences, item)
			}
		}
	}
	if out.Availability != nil {
		local := now.In(beijing)
		today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, beijing)
		for _, w := range *out.Availability {
			if (w.Weekday == nil) == (w.Date == nil) || w.EndMinute <= w.StartMinute {
				return nil, fmt.Errorf("%w: invalid listing availability", agent.ErrInvalidOutput)
			}
			date := today
			repeat := ""
			if w.Weekday != nil {
				offset := (int(*w.Weekday) - int(today.Weekday()) + 7) % 7
				date = today.AddDate(0, 0, offset)
				repeat = calendar.Weekly
			} else {
				var err error
				date, err = time.ParseInLocation(time.DateOnly, *w.Date, beijing)
				if err != nil {
					return nil, fmt.Errorf("%w: invalid listing date", agent.ErrInvalidOutput)
				}
			}
			start := date.Add(time.Duration(w.StartMinute) * time.Minute)
			end := date.Add(time.Duration(w.EndMinute) * time.Minute)
			if repeat != "" && !end.After(now) {
				start = start.AddDate(0, 0, 7)
				end = end.AddDate(0, 0, 7)
			}
			if !end.After(now) {
				continue
			}
			slot := calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: end}, Repeat: repeat}
			if !slot.Valid() {
				return nil, fmt.Errorf("%w: invalid listing interval", agent.ErrInvalidOutput)
			}
			dest := &p.OneTime
			if repeat != "" {
				dest = &p.Weekly
			}
			if !slices.Contains(*dest, slot) {
				*dest = append(*dest, slot)
			}
		}
	}
	if p.ExpectedHourlyRateCents == nil && len(p.TradingPreferences)+len(p.Weekly)+len(p.OneTime) == 0 {
		return nil, nil
	}
	return &p, nil
}
