package profile

import (
	"errors"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestDiscoverySystemScores(t *testing.T) {
	now := time.Date(2030, 12, 9, 10, 0, 0, 0, beijing)
	anna := listedSeller{UserID: 9, FirstListedAt: now.Add(-40 * 24 * time.Hour).UnixMicro(), City: "上海", Look: 28, Clear: 17, Fit: 3,
		HasAvatar: true, TagCount: 7, HourlyRateCents: 120000, GuideCents: 110000,
		Week: calendar.WeekAvailability{Minutes: 1740, Earliest: now.Add(5 * time.Hour)}}
	for _, tc := range []struct {
		viewer int64
		city   string
		want   int64
	}{{0, "", 57}, {1, "上海", 68}, {1, "北京", 60}, {9, "上海", 57}} {
		if got := anna.points(now, tc.viewer, tc.city, 0); got != tc.want {
			t.Fatalf("Anna for %d in %s = %d, want %d", tc.viewer, tc.city, got, tc.want)
		}
	}
	base := listedSeller{UserID: 1, Look: 20, TagCount: 3, HasAvatar: true, FirstListedAt: now.Add(-8 * 24 * time.Hour).UnixMicro()}
	for _, tc := range []struct{ minutes, want int64 }{{0, 0}, {1, 4}, {179, 4}, {180, 8}, {599, 8}, {600, 10}} {
		s := base
		s.Week.Minutes = tc.minutes
		if got := s.points(now, 0, "", 0); got != 20+tc.want {
			t.Fatalf("%d minutes = %d", tc.minutes, got)
		}
		s.Week.Earliest = now.Add(48 * time.Hour)
		want := 20 + tc.want
		if tc.minutes > 0 {
			want += 2
		}
		if got := s.points(now, 0, "", 0); got != want {
			t.Fatalf("%d minutes, exactly 48h = %d", tc.minutes, got)
		}
		s.Week.Earliest = s.Week.Earliest.Add(time.Nanosecond)
		if got := s.points(now, 0, "", 0); got != 20+tc.want {
			t.Fatalf("outside 48h = %d", got)
		}
	}
	for _, tc := range []struct{ price, guide, want int64 }{{150, 100, 20}, {151, 100, 15}, {250, 100, 15}, {251, 100, 10}, {500, 0, 20}, {9_223_372_036_854_775_800, 10_000, 10}} {
		s := base
		s.HourlyRateCents, s.GuideCents = tc.price, tc.guide
		if got := s.points(now, 0, "", 0); got != tc.want {
			t.Fatalf("price %d/%d = %d", tc.price, tc.guide, got)
		}
	}
	for _, tc := range []struct{ tags, want int64 }{{0, 5}, {1, 11}, {2, 11}, {3, 15}} {
		s := base
		s.TagCount, s.HasAvatar = tc.tags, false
		if got := s.points(now, 0, "", 0); got != tc.want {
			t.Fatalf("default avatar, %d tags = %d", tc.tags, got)
		}
	}
	base.FirstListedAt = now.Add(-7 * 24 * time.Hour).UnixMicro()
	if base.points(now, 0, "", 0) != 25 || base.points(now.Add(time.Microsecond), 0, "", 0) != 20 {
		t.Fatal("first listing bonus boundary")
	}
	base.Look = 0
	base.HasAvatar = false
	base.TagCount = 0
	if base.points(now, 0, "", -2) != 0 {
		t.Fatal("lower score limit")
	}
	anna.Look, anna.Clear, anna.Fit = 30, 18, 32
	anna.FirstListedAt = now.UnixMicro()
	if anna.points(now, 1, "上海", 2) != 100 {
		t.Fatal("upper score limit")
	}
}

func TestDiscoveryDiversityAndSecondarySorts(t *testing.T) {
	now := time.Date(2030, 12, 9, 10, 0, 0, 0, beijing)
	lanes := []string{"其他", "科技", "科技", "科技", "科技", "科技", "科技", "艺术", "体育", "金融", "学术", "科技", "科技"}
	sellers := make([]listedSeller, 0, len(lanes)+1)
	for i, lane := range lanes {
		sellers = append(sellers, listedSeller{UserID: int64(i + 1), Look: int64(30 - i), Lane: lane, TagCount: 3, HasAvatar: true,
			FirstListedAt: now.UnixMicro(), HourlyRateCents: 100, Week: calendar.WeekAvailability{Minutes: 60, AvailableToday: true}})
	}
	for _, viewer := range []int64{0, 99} {
		ids, _ := (ListCriteria{Sort: SortDefault}).rankedIDs(sellers, now, viewer, "", false)
		if viewer == 0 && !slices.Equal(ids[:5], []int64{2, 8, 9, 10, 11}) {
			t.Fatal("lane leaders", ids)
		}
		if viewer != 0 && !slices.Equal(ids[:4], []int64{1, 2, 3, 8}) {
			t.Fatal("personalized leaders", ids)
		}
		seen := map[string]bool{}
		for _, id := range ids[:10] {
			seen[lanes[id-1]] = true
		}
		if len(seen) < 5 || !seen["学术"] || !seen["金融"] {
			t.Fatal("missing head lanes", ids)
		}
		for _, order := range []ListSort{SortAvailableToday, SortNewlyListed, SortMostMinutes, SortHourlyRateAsc, SortHourlyRateDesc} {
			actual, _ := (ListCriteria{Sort: order}).rankedIDs(sellers, now, viewer, "", false)
			if !slices.Equal(actual, ids) {
				t.Fatalf("%s tie order %v vs %v", order, actual, ids)
			}
		}
	}
	sunk := sellers[0]
	sunk.UserID = 100
	sunk.Week = calendar.WeekAvailability{}
	sunk.Lane = "体育"
	sunk.HourlyRateCents = 1
	sellers = append(sellers[1:7:7], sunk)
	ids, _ := (ListCriteria{Sort: SortDefault}).rankedIDs(sellers, now, 0, "", false)
	if !slices.Equal(ids, []int64{2, 3, 4, 5, 6, 7, 100}) {
		t.Fatal("single available direction and sunk leader", ids)
	}
	ids, _ = (ListCriteria{Sort: SortHourlyRateAsc}).rankedIDs(sellers, now, 0, "", false)
	if ids[0] != 100 {
		t.Fatal("primary price order", ids)
	}
}

func TestDiscoveryRotationUsesBeijingDate(t *testing.T) {
	start := time.Date(2030, 12, 9, 0, 0, 0, 0, beijing)
	day := func(at time.Time) string { return at.In(beijing).Format("2006-1-2") }
	changed := false
	for id := int64(1); id <= 20; id++ {
		points := rotationPoints(id, day(start))
		if points < -2 || points > 2 || points != rotationPoints(id, day(start.UTC().Add(24*time.Hour-time.Nanosecond))) {
			t.Fatal(id, points)
		}
		if points != rotationPoints(id, day(start.Add(24*time.Hour))) {
			changed = true
		}
	}
	if !changed {
		t.Fatal("rotation did not change across dates")
	}
}

func TestDiscoverySnapshotBindsViewerAndIgnoresNewScores(t *testing.T) {
	s := newProfileService(t)
	ctx := t.Context()
	addListUsers(t, s, 2, 3, 4)
	for id := int64(1); id <= 4; id++ {
		saveListProfile(t, s, id, 100, "摄影", "选片", "拍摄")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE seller_listings SET look_score=CASE user_id WHEN 1 THEN 15 WHEN 2 THEN 22 WHEN 3 THEN 18 ELSE 0 END`); err != nil {
		t.Fatal(err)
	}
	q := ListQuery{Limit: 1, ViewerID: 1}
	if _, err := s.db.ExecContext(ctx, "UPDATE seller_listings SET expected_hourly_rate_cents=12000 WHERE user_id=3"); err != nil {
		t.Fatal(err)
	}
	expectListPage(t, s, ListQuery{Limit: 1, ViewerID: 1, ListCriteria: ListCriteria{MaxHourlyRateCents: new(int64(12000))}}, 3)
	var scoped int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM discovery_fits").Scan(&scoped); err != nil || scoped != 1 {
		t.Fatal("fit candidates after price filter", scoped, err)
	}
	first := expectListPage(t, s, q, 2)
	if first.NextCursor == nil {
		t.Fatal("no cursor")
	}
	expectListPage(t, s, q, 2)
	var fitJobs int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM discovery_jobs WHERE kind='fit' AND viewer_id=1`).Scan(&fitJobs); err != nil || fitJobs != 3 {
		t.Fatal(fitJobs, err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE discovery_fits SET fit=32,viewer_revision=1,seller_revision=1 WHERE viewer_id=1 AND seller_id=4`); err != nil {
		t.Fatal(err)
	}
	next := ListQuery{Limit: 5, ViewerID: 1, Cursor: *first.NextCursor}
	expectListPage(t, s, next, 3, 1, 4)
	expectListPage(t, s, q, 4)
	for _, bad := range []ListQuery{{Limit: 1, Cursor: next.Cursor}, {Limit: 1, ViewerID: 3, Cursor: next.Cursor}, {Limit: 1, ViewerID: 1, Cursor: next.Cursor, ListCriteria: ListCriteria{City: "上海"}}} {
		if _, err := s.List(ctx, bad); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("mismatched snapshot: %v", err)
		}
	}
	s.now = func() time.Time { return time.Unix(100, 0).Add(30 * time.Minute) }
	if _, err := s.List(ctx, next); !errors.Is(err, ErrInvalidRequest) {
		t.Fatal("expired snapshot", err)
	}
}
