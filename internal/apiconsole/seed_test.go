package apiconsole

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/httpapi"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sqlite"
)

func requestSeedJSON(t *testing.T, h http.Handler, method, path string, cookie *http.Cookie, input, output any) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	if input != nil {
		if err := json.NewEncoder(&body).Encode(input); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &body)
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		t.Fatalf("%s %s: HTTP %d: %s", method, path, resp.Code, resp.Body.String())
	}
	if err := json.Unmarshal(resp.Body.Bytes(), output); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestSeededAccountsAndBookings(t *testing.T) {
	ctx := t.Context()
	var seed testSeed
	if err := json.Unmarshal([]byte(testSeedJSON), &seed); err != nil {
		t.Fatal(err)
	}
	err := sqlite.WithMemory(ctx, func(db *sql.DB) error {
		accounts := auth.NewService(db)
		profiles := profile.NewService(db)
		calendars := calendar.NewService(db)
		bookings := booking.NewService(db, calendars)
		requests := buyrequest.NewService(db, calendars)
		h := httpapi.NewRouter(db, accounts, profiles, calendars, bookings, requests, false)
		if err := Enable(ctx, db, h, accounts, profiles, calendars, bookings, requests, nil, nil); err != nil {
			return err
		}
		page := httptest.NewRecorder()
		h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/api-console", nil))
		if page.Code != http.StatusOK {
			t.Fatalf("API Console: HTTP %d", page.Code)
		}
		html := page.Body.String()
		cookies := make(map[string]*http.Cookie)
		var single, weekly, openDate, closedDate, withoutOverrides bool
		now := time.Now()
		month := calendar.Window{From: now, To: now.AddDate(0, 0, 30)}
		for _, account := range seed.Accounts {
			var login struct{ User auth.User }
			credentials := auth.Credentials{Email: account.Email, Password: seed.Password}
			resp := requestSeedJSON(t, h, http.MethodPost, "/api/auth/login", nil, credentials, &login)
			issued := resp.Result().Cookies()
			if len(issued) != 1 || login.User.Email != account.Email || !strings.Contains(html, `data-example-email="`+account.Email+`"`) {
				t.Fatalf("missing login or UI shortcut for %s", account.Email)
			}
			cookies[account.Key] = issued[0]
			own, err := calendars.OwnerCalendar(ctx, login.User.ID, month)
			if err != nil {
				return err
			}
			withoutOverrides = withoutOverrides || account.Listing != nil && len(own.DateOverrides) == 0
			for _, d := range own.DateOverrides {
				openDate = openDate || d.State == calendar.Available
				closedDate = closedDate || d.State == calendar.Unavailable
				ok, err := calendars.CoversAvailability(ctx, db, login.User.ID, d.Slot)
				if err != nil || ok != (d.State == calendar.Available) {
					t.Fatalf("seeded date %s: %v, %v", d.State, ok, err)
				}
			}
			open, err := calendars.List(ctx, login.User.ID, month)
			if err != nil {
				return err
			}
			for _, a := range open {
				if a.Repeat == "" {
					single = true
				}
				if a.Repeat == calendar.Weekly && a.FirstSlot != nil && a.StartAt.Equal(a.FirstSlot.StartAt.AddDate(0, 0, 7)) {
					weekly = true
				}
			}
		}
		if !single || !weekly || !openDate || !closedDate || !withoutOverrides {
			t.Fatal("expected one-off and weekly schedules, with open, closed and unset date overrides")
		}
		verifySeededTradeManagement(t, h, cookies)
		var rescheduled, overlapping, awaitingPayment, paid bool
		type sellerSlot struct {
			seller int64
			calendar.Slot
		}
		pending := map[sellerSlot]bool{}
		for _, sample := range seed.Bookings {
			var list struct{ Items []booking.Summary }
			requestSeedJSON(t, h, http.MethodGet, "/api/bookings", cookies[sample.Buyer], nil, &list)
			i := slices.IndexFunc(list.Items, func(b booking.Summary) bool { return b.LatestOffer.Title == sample.Title })
			if i < 0 {
				t.Fatalf("buyer cannot find %q", sample.Title)
			}
			id := list.Items[i].ID
			if !strings.Contains(html, fmt.Sprintf(`data-example-booking="%d"`, id)) {
				t.Fatalf("missing UI shortcut for booking %d", id)
			}
			var detail struct{ Booking booking.Detail }
			requestSeedJSON(t, h, http.MethodGet, fmt.Sprintf("/api/bookings/%d", id), cookies[sample.Seller], nil, &detail)
			b := list.Items[i]
			versions := detail.Booking.Contract.Versions
			if detail.Booking.ID != b.ID || detail.Booking.Revision != b.Version {
				t.Fatal(detail)
			}
			if len(versions) == 0 || !b.LatestOffer.StartAt.After(time.Now()) {
				t.Fatalf("missing future offer for %q", sample.Title)
			}
			if sample.Cancelled {
				if b.Status != booking.Cancelled || b.AwaitingRole != nil {
					t.Fatal(b)
				}
				continue
			}
			if !sample.Finalized {
				var recipient *booking.Role
				if sample.SellerOfferSlot != nil {
					recipient = new(booking.Buyer)
					oldOpen, err := calendars.CoversAvailability(ctx, db, b.SellerID, versions[0].Terms.Slot)
					if err != nil || len(versions) != 2 || versions[0].Terms.Slot == b.LatestOffer.Slot || oldOpen {
						t.Fatalf("expected a rescheduled offer with its original slot closed: %+v, %v", versions, err)
					}
					rescheduled = true
				}
				if b.Status != booking.Negotiating || !reflect.DeepEqual(b.AwaitingRole, recipient) || b.PaymentDueAt != nil {
					t.Fatalf("incorrect negotiation state for %q", sample.Title)
				}
				covered, err := calendars.CoversAvailability(ctx, db, b.SellerID, b.LatestOffer.Slot)
				if err != nil {
					return err
				}
				if !covered {
					t.Fatalf("latest offer in %q is outside the seller's schedule", sample.Title)
				}
				key := sellerSlot{b.SellerID, b.LatestOffer.Slot}
				overlapping = overlapping || pending[key]
				pending[key] = true
				continue
			}
			if sample.Paid {
				if b.Status != booking.Paid || b.PaymentDueAt != nil {
					t.Fatalf("paid sample %q: %+v", sample.Title, b)
				}
				paid = true
			} else {
				if b.Status != booking.AwaitingPayment || b.PaymentDueAt == nil || !b.PaymentDueAt.After(time.Now()) {
					t.Fatalf("unpaid sample %q: %+v", sample.Title, b)
				}
				awaitingPayment = true
			}
			window := url.Values{"from": {b.LatestOffer.StartAt.Format(time.RFC3339)}, "to": {b.LatestOffer.EndAt.Format(time.RFC3339)}}
			for _, key := range []string{sample.Buyer, sample.Seller} {
				var schedule struct{ Calendar calendar.Schedule }
				requestSeedJSON(t, h, http.MethodGet, "/api/calendar?"+window.Encode(), cookies[key], nil, &schedule)
				if !slices.ContainsFunc(schedule.Calendar.Events, func(e calendar.Event) bool {
					return e.BookingID == id && e.Slot == b.LatestOffer.Slot && e.BookingStatus == string(b.Status)
				}) {
					t.Fatalf("%s has no calendar event for %q", key, sample.Title)
				}
			}
		}
		if !rescheduled || !overlapping || !awaitingPayment || !paid {
			t.Fatal("expected overlapping negotiations, a rescheduled booking, an unpaid booking, and a paid booking")
		}
		var discovery profile.ListPage
		requestSeedJSON(t, h, http.MethodGet, "/api/users", nil, nil, &discovery)
		var total int64
		var hasZero bool
		for _, card := range discovery.Items {
			total += card.AvailableMinutes7D
			hasZero = hasZero || card.AvailableMinutes7D == 0
		}
		if !hasZero || total == 0 || discovery.Summary.ListedUserCount != len(discovery.Items) || discovery.Summary.TotalAvailableMinutes7D != total {
			t.Fatalf("unexpected seeded discovery cards and summary: %+v", discovery)
		}
		for _, tc := range []struct {
			query   url.Values
			handles []string
		}{
			{url.Values{"min_hourly_rate_cents": {"30000"}, "sort": {"hourly_rate_asc"}}, []string{"QIAOYI", "ZHOU"}},
			{url.Values{"max_hourly_rate_cents": {"18000"}}, []string{"XIAOLIN"}},
			{url.Values{"min_hourly_rate_cents": {"20000"}, "max_hourly_rate_cents": {"20000"}, "city": {"香港"}, "gender": {"female"}}, []string{"HARBOUR"}},
			{url.Values{"city": {"上海"}, "gender": {"male"}}, nil},
		} {
			var filtered profile.ListPage
			requestSeedJSON(t, h, http.MethodGet, "/api/users?"+tc.query.Encode(), nil, nil, &filtered)
			var handles []string
			for _, card := range filtered.Items {
				handles = append(handles, card.Handle)
			}
			if !slices.Equal(handles, tc.handles) || filtered.NextCursor != nil || filtered.Summary.ListedUserCount != discovery.Summary.ListedUserCount {
				t.Fatalf("seeded discovery %s: handles %v, page %+v", tc.query.Encode(), handles, filtered)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
