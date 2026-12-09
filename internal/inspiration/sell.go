package inspiration

import (
	"context"
	"fmt"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
)

func (s *Service) sell(ctx context.Context, viewer profile.Profile, recent []string, seen map[string]bool) ([]Item, error) {
	now := s.now().In(beijing)
	input := agent.SellInspirationInput{
		HasListed: viewer.HasListed, City: viewer.City, Now: now.Format(time.RFC3339),
		Tags: []string{}, Preferences: []string{}, TimeSuggestions: []string{}, Recent: recent,
	}
	counts := &input.Counts
	counts.Skills, counts.Times, counts.Preferences, counts.ValuationOrTags = 6, 5, 5, 4
	if viewer.HasListed {
		listing, err := s.profiles.GetListing(ctx, viewer.UserID)
		if err != nil {
			return nil, err
		}
		week := calendar.NextSevenDays(now)
		schedule, err := s.calendars.OwnerCalendar(ctx, viewer.UserID, week)
		if err != nil {
			return nil, err
		}
		input.Tags, input.HourlyRateCents = listing.Tags, listing.ExpectedHourlyRateCents
		input.Preferences = append([]string{}, listing.TradingPreferences...)
		input.TimeSuggestions = timeSuggestions(schedule, now, seen)
		missing := int64(5 - len(input.TimeSuggestions))
		counts.Skills, counts.Times = 5+(missing+2)/3, 0
		counts.Preferences, counts.ValuationOrTags = 5+(missing+1)/3, 5+missing/3
	}
	out, err := s.client.SellInspiration(ctx, input)
	if err != nil {
		return nil, err
	}
	groups := [][]string{out.Skills, out.Times, out.Preferences, out.ValuationOrTags}
	want := []int64{counts.Skills, counts.Times, counts.Preferences, counts.ValuationOrTags}
	rows := len(input.TimeSuggestions)
	for i, group := range groups {
		rows = max(rows, len(group))
		if int64(len(group)) != want[i] {
			return nil, fmt.Errorf("%w: sell inspiration group %d has %d items, expected %d", agent.ErrInvalidOutput, i, len(group), want[i])
		}
	}
	if viewer.HasListed {
		groups[1] = input.TimeSuggestions
	}
	items := make([]Item, 0, 20)
	for row := range rows {
		for _, group := range groups {
			if row < len(group) {
				items = append(items, Item{Text: group[row]})
			}
		}
	}
	return items, nil
}
