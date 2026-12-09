package profile

import (
	"fmt"
	"testing"
	"time"
	"time-trading-server/internal/testfixture"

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

	page := expectListPage(t, s, ListQuery{Limit: 1}, 1)
	if page.NextCursor != nil {
		t.Fatalf("unexpected cursor after the only listed seller: %v", page.NextCursor)
	}
	if page.Summary.ListedUserCount != 1 || page.Summary.TotalAvailableMinutes7D != 0 || !page.Summary.AsOf.Equal(s.now()) || page.Items[0].AvailableMinutes7D != 0 {
		t.Fatalf("listed seller with no time: %+v", page)
	}
	matches, err := s.Search(ctx, "@user")
	if err != nil || len(matches) != 1 || matches[0].UserID != 1 {
		t.Fatalf("search returned %+v, error = %v", matches, err)
	}
}

func TestDiscoverySortsAllMatchesBeforePaging(t *testing.T) {
	s := newProfileService(t)
	ctx := t.Context()
	addListUsers(t, s, 2, 3, 4)
	now := time.Date(2030, 6, 2, 12, 0, 0, 0, time.FixedZone("北京时间", 8*60*60))
	slot := func(days int) calendar.AvailabilityInput {
		start := now.AddDate(0, 0, days).Add(time.Hour)
		return calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}}
	}
	for _, seller := range []struct {
		id, created, listed, rate int64
		city, gender              string
		open                      []calendar.AvailabilityInput
	}{
		{1, 1, 4, 20000, "香港", "female", []calendar.AvailabilityInput{slot(0)}},
		{2, 3, 2, 10000, "上海", "male", []calendar.AvailabilityInput{slot(1)}},
		{3, 3, 1, 20000, "上海", "female", []calendar.AvailabilityInput{slot(0), slot(1)}},
		{4, 2, 3, 30000, "香港", "female", []calendar.AvailabilityInput{slot(8)}},
	} {
		s.now = func() time.Time { return now.AddDate(0, 0, -2).Add(time.Duration(seller.created) * time.Second) }
		identity := sampleIdentity()
		identity.Handle = fmt.Sprintf("USER%d", seller.id)
		identity.City, identity.Gender = seller.city, seller.gender
		if err := createTestProfile(ctx, s, seller.id, identity); err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return now.AddDate(0, 0, -1).Add(time.Duration(seller.listed) * time.Microsecond) }
		listing := sampleListing(s.now(), "摄影")
		listing.ExpectedHourlyRateCents = &seller.rate
		listing.Availabilities = seller.open
		if _, err := s.CreateListing(ctx, seller.id, listing); err != nil {
			t.Fatal(err)
		}
	}
	s.now = func() time.Time { return now }
	if _, err := s.UpdateListing(ctx, 3, ListingPatch{Bio: new("公开资料已更新")}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		order ListSort
		ids   []int64
	}{
		{SortDefault, []int64{3, 1, 2, 4}},
		{SortAvailableToday, []int64{3, 1, 2, 4}},
		{SortNewlyListed, []int64{1, 4, 2, 3}},
		{SortMostMinutes, []int64{3, 1, 2, 4}},
		{SortHourlyRateAsc, []int64{2, 3, 1, 4}},
		{SortHourlyRateDesc, []int64{4, 3, 1, 2}},
	} {
		t.Run(string(tc.order), func(t *testing.T) {
			query := ListQuery{ListCriteria: ListCriteria{Sort: tc.order}, Limit: 1}
			for i, id := range tc.ids {
				page := expectListPage(t, s, query, id)
				if page.Summary.ListedUserCount != 4 || page.Summary.TotalAvailableMinutes7D != 240 ||
					(page.NextCursor != nil) != (i+1 < len(tc.ids)) {
					t.Fatalf("page %d: %+v", i+1, page)
				}
				if page.NextCursor != nil {
					query.Cursor = *page.NextCursor
				}
			}
		})
	}

	query := ListQuery{ListCriteria: ListCriteria{City: "香港", Sort: SortAvailableToday}, Limit: 5}
	expectListPage(t, s, query, 1, 4)
	due := now.Add(20 * time.Minute)
	id, err := testfixture.Booking(ctx, s.db, 1, 3, nil, slot(0).StartAt, slot(0).EndAt, now, "咨询")
	if err != nil {
		t.Fatal(err)
	}
	if err := testfixture.AcceptBoth(ctx, s.db, id, now); err != nil {
		t.Fatal(err)
	}
	_, err = s.db.ExecContext(ctx, "UPDATE bookings SET final_version_no=1,state='awaiting_payment',revision=3,next_deadline_at=? WHERE id=?", due.UnixMicro(), id)
	if err != nil {
		t.Fatal(err)
	}
	calendars := calendar.NewServiceWithClock(s.db, s.now)
	if err := calendars.CreateBookingEvents(ctx, s.db, id, 1, 3, "咨询", slot(0).Slot, now); err != nil {
		t.Fatal(err)
	}
	held := expectListPage(t, s, query, 1, 4)
	if held.Summary.ListedUserCount != 4 || held.Summary.TotalAvailableMinutes7D != 120 || held.Items[0].AvailableMinutes7D != 0 {
		t.Fatal("filtered page during hold", held.Summary)
	}
	s.now = func() time.Time { return due }
	released := expectListPage(t, s, query, 1, 4)
	if released.Summary.TotalAvailableMinutes7D != 240 {
		t.Fatal("filtered page at expiry", released.Summary)
	}
}
