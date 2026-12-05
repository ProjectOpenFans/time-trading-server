package profile

import (
	"fmt"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestDiscoveryKeepsListedSellerWithNoUpcomingTime(t *testing.T) {
	s := newProfileService(t)
	ctx := t.Context()
	saveListProfile(t, s, 1, 100, "摄影")
	s.now = func() time.Time { return time.Unix(100, 0).Add(24 * time.Hour) }
	for id := int64(2); id <= 12; id++ {
		addListUsers(t, s, id)
		input := sampleIdentity()
		input.Handle = fmt.Sprintf("USER%d", id)
		if err := createTestProfile(ctx, s, id, input); err != nil {
			t.Fatal(err)
		}
	}
	calendars := calendar.NewServiceWithClock(s.db, s.now)
	start := calendar.CeilToMinute(s.now().Add(time.Hour))
	if _, err := calendars.Create(ctx, 2, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}}); err != nil {
		t.Fatal(err)
	}

	page := expectListPage(t, s, 1, nil, 1)
	if page.Next != nil {
		t.Fatalf("unexpected cursor after the only listed seller: %+v", page.Next)
	}
	if page.Summary.ListedUserCount != 1 || page.Summary.TotalAvailableMinutes7D != 0 || !page.Summary.AsOf.Equal(s.now()) || page.Items[0].AvailableMinutes7D != 0 {
		t.Fatalf("listed seller with no time: %+v", page)
	}
	matches, err := s.Search(ctx, "@user")
	if err != nil || len(matches) != 1 || matches[0].UserID != 1 {
		t.Fatalf("search returned %+v, error = %v", matches, err)
	}
}
