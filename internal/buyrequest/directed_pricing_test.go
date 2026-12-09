package buyrequest

import (
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestStandaloneDirectedPublicationUsesSellerRateOrBuyerTerms(t *testing.T) {
	s, start := newRequestService(t)
	ctx := t.Context()
	owner := Owner{UserID: 1}
	window := calendar.Slot{StartAt: start, EndAt: start.Add(2 * time.Hour)}
	if _, err := s.calendars.Create(ctx, 2, calendar.AvailabilityInput{Slot: window}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                             string
		minutes                          Change[*int64]
		total                            Change[*int64]
		wantMinutes, wantRate, wantTotal int64
		source                           string
	}{
		{"budget", Change[*int64]{}, number(25100), 50, 30000, 25000, "seller"},
		{"duration", number(25), Change[*int64]{}, 25, 30000, 12500, "seller"},
		{"buyer terms", number(60), number(20000), 60, 20000, 20000, "calculated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := offerPatch(start)
			p.TargetUserID, p.DurationMinutes, p.ExpectedTotalPriceCents = number(2), tc.minutes, tc.total
			p.TimeWindows = Set([]calendar.Slot{window})
			draft, _, err := s.Create(ctx, owner, p)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Publish(ctx, owner, draft.ID)
			if err != nil {
				t.Fatal(err)
			}
			if *got.DurationMinutes != tc.wantMinutes || *got.HourlyRateCents != tc.wantRate ||
				*got.ExpectedTotalPriceCents != tc.wantTotal || got.PublishedTerms.RateSource != tc.source {
				t.Fatalf("published %d min at %d for %d, source %s", *got.DurationMinutes, *got.HourlyRateCents, *got.ExpectedTotalPriceCents, got.PublishedTerms.RateSource)
			}
		})
	}
}
