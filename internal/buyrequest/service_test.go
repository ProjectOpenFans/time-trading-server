package buyrequest

import (
	"errors"
	"math"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
	"time-trading-server/internal/testfixture"
	"time-trading-server/internal/testfixture/brokerdeal"
)

func number(n int64) Change[*int64] { return Set(&n) }

func newRequestService(t *testing.T) (*Service, time.Time) {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "requests.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.ExecContext(t.Context(), `INSERT INTO users (id,email,password_hash,created_at,updated_at)
		VALUES (1,'buyer','hash',0,0),(2,'seller','hash',0,0),(3,'other','hash',0,0);
		INSERT INTO profiles (user_id,handle,nickname,city,gender,created_at,updated_at)
		VALUES (2,'SELLER','seller','上海','female',0,0),(3,'OTHER','other','上海','male',0,0);
		INSERT INTO seller_listings (user_id,first_listed_at,updated_at,expected_hourly_rate_cents) VALUES (2,0,0,30000);
		INSERT INTO listing_tags (user_id,position,tag) VALUES (2,0,'摄影')`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	clock := func() time.Time { return now }
	s := NewService(db, calendar.NewServiceWithClock(db, clock))
	s.now = clock
	return s, now.Add(48 * time.Hour)
}

func offerPatch(start time.Time) Patch {
	return Patch{Title: Set("讨论职业选择"), Details: Set("交流职业方向"), DurationMinutes: number(120), ExpectedTotalPriceCents: number(50400),
		MeetingMode: Set("online"), TimeWindows: Set([]calendar.Slot{{StartAt: start, EndAt: start.Add(4 * time.Hour)}})}
}

func TestExpectedPriceAndDurationAreIndependent(t *testing.T) {
	var r BuyRequest
	if err := (Patch{ExpectedTotalPriceCents: number(49999)}).apply(&r); err != nil || r.DurationMinutes != nil {
		t.Fatal(r, err)
	}
	for _, patch := range []Patch{{DurationMinutes: number(120)}, {ExpectedTotalPriceCents: number(49999)}} {
		if err := patch.apply(&r); err != nil || *r.ExpectedTotalPriceCents != 49999 || *r.DurationMinutes != 120 {
			t.Fatal(r, err)
		}
	}
	if err := (Patch{ExpectedTotalPriceCents: Set((*int64)(nil))}).apply(&r); err != nil || r.ExpectedTotalPriceCents != nil || *r.DurationMinutes != 120 {
		t.Fatal(r, err)
	}
	if err := (Patch{ExpectedTotalPriceCents: number(math.MaxInt64), DurationMinutes: Set((*int64)(nil))}).apply(&r); err != nil || *r.ExpectedTotalPriceCents != math.MaxInt64 || r.DurationMinutes != nil {
		t.Fatal(r, err)
	}
}

func TestPublishWithOptionalPreferences(t *testing.T) {
	s, start := newRequestService(t)
	ctx := t.Context()
	owner := Owner{UserID: 1}
	future := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	past := calendar.Slot{StartAt: start.Add(-72 * time.Hour), EndAt: start.Add(-71 * time.Hour)}
	for _, tc := range []struct {
		name    string
		patch   Patch
		wantErr error
	}{
		{"blank title", Patch{Title: Set("  ")}, ErrTitle},
		{"missing details", Patch{Title: Set("交流")}, ErrDetails},
		{"missing meeting mode", Patch{Title: Set("交流"), Details: Set("需求")}, ErrMeetingMode},
		{"missing windows", Patch{Title: Set("交流"), Details: Set("需求"), MeetingMode: Set("online")}, ErrWindows},
		{"duration only", Patch{Title: Set("交流"), Details: Set("需求"), MeetingMode: Set("online"), TimeWindows: Set([]calendar.Slot{future}), DurationMinutes: number(30)}, ErrPricing},
		{"open budget only", Patch{Title: Set("交流"), Details: Set("需求"), MeetingMode: Set("online"), TimeWindows: Set([]calendar.Slot{future}), ExpectedTotalPriceCents: number(50000)}, nil},
		{"one expired window", Patch{Title: Set("交流"), Details: Set("需求"), MeetingMode: Set("online"), TimeWindows: Set([]calendar.Slot{past, future}), ExpectedTotalPriceCents: number(50000)}, ErrWindows},
		{"expired windows", Patch{Title: Set("交流"), Details: Set("需求"), MeetingMode: Set("online"), TimeWindows: Set([]calendar.Slot{past}), ExpectedTotalPriceCents: number(50000)}, ErrWindows},
		{"directed budget needs a longer window at the seller rate", Patch{Title: Set("交流"), Details: Set("需求"), MeetingMode: Set("online"), TimeWindows: Set([]calendar.Slot{future}), ExpectedTotalPriceCents: number(50000), TargetUserID: number(2)}, ErrWindows},
		{"directed multiple windows", Patch{Title: Set("交流"), Details: Set("需求"), MeetingMode: Set("online"), TimeWindows: Set([]calendar.Slot{past, future}), DurationMinutes: number(60), ExpectedTotalPriceCents: number(50000), TargetUserID: number(2)}, ErrWindows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft, _, err := s.Create(ctx, owner, tc.patch)
			if err != nil {
				t.Fatal(err)
			}
			published, err := s.Publish(ctx, owner, draft.ID)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("publish: got %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && (published.Status != Published ||
				!reflect.DeepEqual(published.ExpectedTotalPriceCents, tc.patch.ExpectedTotalPriceCents.Value) ||
				!reflect.DeepEqual(published.DurationMinutes, tc.patch.DurationMinutes.Value)) {
				t.Fatal(published)
			}
		})
	}
}

func TestOpenRequestRequiresDurationInEveryFutureWindow(t *testing.T) {
	s, start := newRequestService(t)
	ctx := t.Context()
	owner := Owner{UserID: 1}
	windows := []calendar.Slot{{StartAt: start, EndAt: start.Add(time.Hour)}, {StartAt: start.Add(24 * time.Hour), EndAt: start.Add(25 * time.Hour)}}
	patch := Patch{Title: Set("讨论开书店"), Details: Set("了解开店"), MeetingMode: Set("online"), DurationMinutes: number(120), ExpectedTotalPriceCents: number(50000), TimeWindows: Set(windows)}
	r, _, err := s.Create(ctx, owner, patch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrWindows) {
		t.Fatal(err)
	}
	draft, err := s.Get(ctx, owner, r.ID)
	if err != nil || draft.Status != Draft || !reflect.DeepEqual(draft.TimeWindows, windows) {
		t.Fatal(draft, err)
	}
	mixed := []calendar.Slot{windows[0], {StartAt: start.Add(24 * time.Hour), EndAt: start.Add(26 * time.Hour)}}
	if _, err := s.Update(ctx, owner, r.ID, Patch{TimeWindows: Set(mixed)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrWindows) {
		t.Fatal("one short window was accepted", err)
	}
	past := []calendar.Slot{{StartAt: start.Add(-72 * time.Hour), EndAt: start.Add(-49 * time.Hour)}}
	if _, err := s.Update(ctx, owner, r.ID, Patch{TimeWindows: Set(past)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrWindows) {
		t.Fatal(err)
	}
	windows[1] = calendar.Slot{StartAt: start.Add(time.Hour), EndAt: start.Add(2 * time.Hour)}
	windows = append(windows, calendar.Slot{StartAt: start.Add(30 * time.Minute), EndAt: start.Add(time.Hour)})
	if _, err := s.Update(ctx, owner, r.ID, Patch{TimeWindows: Set(windows)}); err != nil {
		t.Fatal(err)
	}
	published, err := s.Publish(ctx, owner, r.ID)
	if err != nil || published.Status != Published || len(published.TimeWindows) != 1 || *published.ExpectedTotalPriceCents != 50000 {
		t.Fatal(published, err)
	}
}

func TestTargetChangesKeepBuyerPrice(t *testing.T) {
	s, _ := newRequestService(t)
	ctx := t.Context()
	owner := Owner{UserID: 1}
	if _, _, err := s.Create(ctx, Owner{UserID: 2}, Patch{TargetUserID: number(2)}); !errors.Is(err, ErrTarget) {
		t.Fatal("selected own listing", err)
	}
	r, _, err := s.Create(ctx, owner, Patch{Title: Set("点评摄影作品"), TargetUserID: number(2), DurationMinutes: number(120)})
	if err != nil || r.ExpectedTotalPriceCents != nil {
		t.Fatal(r, err)
	}
	guestDraft, token, err := s.Create(ctx, Owner{}, Patch{TargetUserID: number(2)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, Owner{UserID: 2, GuestTokens: []string{token}}, guestDraft.ID); !errors.Is(err, ErrTarget) {
		t.Fatal("self-target after guest signs in", err)
	}
	for _, target := range []int64{3, 99} {
		if _, err := s.Update(ctx, owner, r.ID, Patch{TargetUserID: number(target)}); !errors.Is(err, ErrTarget) {
			t.Fatal(target, err)
		}
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO seller_listings(user_id,first_listed_at,updated_at,expected_hourly_rate_cents) VALUES(3,0,0,20000)"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, owner, r.ID, Patch{ExpectedTotalPriceCents: number(49999)}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []Change[*int64]{number(3), number(2), Set((*int64)(nil))} {
		r, err = s.Update(ctx, owner, r.ID, Patch{TargetUserID: target})
		if err != nil || !reflect.DeepEqual(r.TargetUserID, target.Value) || *r.ExpectedTotalPriceCents != 49999 || *r.DurationMinutes != 120 {
			t.Fatal(r, err)
		}
	}
}

func TestTargetRequiresEntireSelectedWindowToBeAvailable(t *testing.T) {
	s, start := newRequestService(t)
	ctx := t.Context()
	owner := Owner{UserID: 1}
	window := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	r, _, err := s.Create(ctx, owner, Patch{Title: Set("摄影交流"), Details: Set("构图交流"), MeetingMode: Set("online"), ExpectedTotalPriceCents: number(100), TargetUserID: number(2), TimeWindows: Set([]calendar.Slot{window})})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrPricing) {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, owner, r.ID, Patch{DurationMinutes: number(5)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrWindows) {
		t.Fatal(err)
	}
	_, err = s.calendars.Create(ctx, 2, calendar.AvailabilityInput{Slot: calendar.Slot{
		StartAt: window.EndAt.Add(-5 * time.Minute), EndAt: window.EndAt.Add(time.Hour),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrWindows) {
		t.Fatal("accepted a partially available selection", err)
	}
	window.StartAt = window.EndAt.Add(-5 * time.Minute)
	if _, err := s.Update(ctx, owner, r.ID, Patch{TimeWindows: Set([]calendar.Slot{window})}); err != nil {
		t.Fatal(err)
	}
	published, err := s.Publish(ctx, owner, r.ID)
	if err != nil || published.DurationMinutes == nil || *published.DurationMinutes != 5 || published.HourlyRateCents == nil || *published.HourlyRateCents != 1200 {
		t.Fatal(published, err)
	}
}

func TestTargetPublishUsesCurrentWeeklyCalendarWithoutReserving(t *testing.T) {
	s, first := newRequestService(t)
	ctx := t.Context()
	firstSlot := calendar.Slot{StartAt: first, EndAt: first.Add(4 * time.Hour)}
	_, err := s.calendars.Create(ctx, 2, calendar.AvailabilityInput{Slot: firstSlot, Repeat: calendar.Weekly})
	if err != nil {
		t.Fatal(err)
	}
	start := first.Add(7 * 24 * time.Hour)
	owner := Owner{UserID: 1}
	patch := offerPatch(start)
	patch.TargetUserID, patch.DurationMinutes = number(2), number(180)
	r, _, err := s.Create(ctx, owner, patch)
	if err != nil {
		t.Fatal(err)
	}
	bookings := booking.NewService(s.db, s.calendars)
	source, err := testfixture.Publication(ctx, s.db, 3, s.now())
	if err != nil {
		t.Fatal(err)
	}
	b, err := brokerdeal.Record(ctx, s.db, bookings, s.now(), 3, 2, source, calendar.Slot{StartAt: start.Add(time.Hour), EndAt: start.Add(2 * time.Hour)}, "已约", 100)
	if err != nil {
		t.Fatal(err)
	}
	b, err = bookings.Sign(ctx, 3, b.ID, b.Version, b.LatestOffer.OfferNo)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bookings.Sign(ctx, 2, b.ID, b.Version, b.LatestOffer.OfferNo); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrWindows) {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, owner, r.ID, Patch{DurationMinutes: number(120)}); err != nil {
		t.Fatal(err)
	}
	change := calendar.DateOverride{Slot: calendar.Slot{StartAt: start.Add(3 * time.Hour), EndAt: firstSlot.EndAt.AddDate(0, 0, 7)}, State: calendar.Unavailable}
	if err := s.calendars.SetDateOverride(ctx, 2, change); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrWindows) {
		t.Fatal("published across a date closure", err)
	}
	change.State = calendar.Inherit
	if err := s.calendars.SetDateOverride(ctx, 2, change); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrWindows) {
		t.Fatal("accepted a selection spanning another booking", err)
	}
	r, err = s.Update(ctx, owner, r.ID, Patch{TimeWindows: Set([]calendar.Slot{{StartAt: start.Add(2 * time.Hour), EndAt: start.Add(4 * time.Hour)}})})
	if err != nil {
		t.Fatal(err)
	}
	published, err := s.Publish(ctx, owner, r.ID)
	if err != nil || published.ID != r.ID || !reflect.DeepEqual(published.TimeWindows, r.TimeWindows) {
		t.Fatal(published, err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM calendar_events").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM bookings").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestConcurrentPublishClaimsOnlyOnce(t *testing.T) {
	s, start := newRequestService(t)
	ctx := t.Context()
	draft, guest, err := s.Create(ctx, Owner{}, offerPatch(start))
	if err != nil {
		t.Fatal(err)
	}
	var ticks atomic.Int64
	s.now = func() time.Time { return start.Add(-time.Hour).Add(time.Duration(ticks.Add(1)) * time.Second) }
	var wg sync.WaitGroup
	begin := make(chan struct{})
	type result struct {
		owner Owner
		r     BuyRequest
		err   error
	}
	results := make([]result, 10)
	for i := range results {
		results[i].owner = Owner{UserID: int64(i%2 + 1), GuestTokens: []string{guest}}
		wg.Go(func() { <-begin; results[i].r, results[i].err = s.Publish(ctx, results[i].owner, draft.ID) })
	}
	close(begin)
	wg.Wait()
	var first *BuyRequest
	for _, item := range results {
		if item.err == nil {
			first = &item.r
			break
		}
	}
	if first == nil || first.PublishedAt == nil || first.BuyerID == nil {
		t.Fatal(results)
	}
	for _, item := range results {
		if item.owner.UserID != *first.BuyerID {
			if !errors.Is(item.err, ErrNotFound) {
				t.Fatal(item)
			}
		} else if item.err != nil || !reflect.DeepEqual(item.r, *first) {
			t.Fatal(item)
		}
	}
	if _, err := s.Get(ctx, Owner{GuestTokens: []string{guest}}, draft.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestTargetWithWideWindowAndDistantAvailability(t *testing.T) {
	for _, days := range []int{62, 160} {
		s, start := newRequestService(t)
		ctx := t.Context()
		boundary := start.AddDate(0, 0, days)
		_, err := s.calendars.Create(ctx, 2, calendar.AvailabilityInput{Slot: calendar.Slot{
			StartAt: boundary.Add(-time.Hour), EndAt: boundary.Add(time.Hour),
		}})
		if err != nil {
			t.Fatal(err)
		}
		patch := offerPatch(start)
		patch.TargetUserID = number(2)
		patch.TimeWindows = Set([]calendar.Slot{{StartAt: start, EndAt: boundary.Add(24 * time.Hour)}})
		owner := Owner{UserID: 1}
		r, _, err := s.Create(ctx, owner, patch)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Publish(ctx, owner, r.ID); !errors.Is(err, ErrWindows) {
			t.Fatal("accepted a distant gap", err)
		}
		if _, err := s.Update(ctx, owner, r.ID, Patch{TimeWindows: Set([]calendar.Slot{{StartAt: boundary.Add(-time.Hour), EndAt: boundary.Add(time.Hour)}})}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Publish(ctx, owner, r.ID); err != nil {
			t.Fatalf("day %d: %v", days, err)
		}
	}
}
