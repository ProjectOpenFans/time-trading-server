package httpapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/profile"
)

const usersPath = "/api/users"

func TestUserListVisibilityAndFields(t *testing.T) {
	router, db := authRouter(t, false)
	checkList := func(cookie *http.Cookie, items []any) {
		t.Helper()
		before := time.Now()
		resp := profileRequest(router, "GET", usersPath, "", cookie, "")
		if got := resp.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("discovery cache control = %q", got)
		}
		var got map[string]any
		if err := json.Unmarshal(resp.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		summary, _ := got["summary"].(map[string]any)
		timestamp, _ := summary["as_of"].(string)
		asOf, err := time.Parse(time.RFC3339Nano, timestamp)
		if err != nil || asOf.Before(before) || asOf.After(time.Now()) {
			t.Fatalf("unexpected summary time %q", timestamp)
		}
		want := map[string]any{"items": items, "next_cursor": nil, "summary": map[string]any{
			"listed_user_count": float64(len(items)), "total_available_minutes_7d": float64(0), "as_of": timestamp,
		}}
		if resp.Code != 200 || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %d %s, want 200 %v", resp.Code, resp.Body.String(), want)
		}
	}
	empty := []any{}
	checkList(nil, empty)
	cookie, id := profileAccountWithHandle(t, router, "listed@example.com", "MING")
	other, otherID := profileAccountWithHandle(t, router, "other@example.com", "OTHER")
	checkList(nil, empty)
	checkList(cookie, empty)
	input := sampleListingRequest()
	input.Availabilities[0].StartAt = input.Availabilities[0].StartAt.AddDate(0, 0, 7)
	input.Availabilities[0].EndAt = input.Availabilities[0].EndAt.AddDate(0, 0, 7)
	input.Bio = "周末写 Go"
	input.Tags = []string{"摄影", "Go"}
	createTestListing(t, router, cookie, input)
	items := []any{map[string]any{
		"user_id": float64(id), "handle": "MING", "nickname": "小明", "bio": input.Bio, "city": "上海",
		"gender": "male", "avatar": "https://example.com/a.png", "tags": []any{"摄影", "Go"}, "attachment_urls": []any{},
		"has_listed": true, "expected_hourly_rate_cents": float64(*input.ExpectedHourlyRateCents), "available_minutes_7d": float64(0),
	}}
	checkList(other, items)
	if _, err := db.ExecContext(t.Context(), "UPDATE sessions SET expires_at = 0 WHERE user_id = ?", otherID); err != nil {
		t.Fatal(err)
	}
	for _, session := range []*http.Cookie{nil, cookie, other} {
		checkList(session, items)
	}
}

func TestUserListPageSizesAndCursor(t *testing.T) {
	router, db := authRouter(t, false)
	const createdAt int64 = -2
	const sellerCount = 51
	for i := range sellerCount {
		_, err := db.ExecContext(t.Context(), `
			INSERT INTO users (email, password_hash, created_at, updated_at)
			VALUES (?, 'hash', 0, 0)`, fmt.Sprintf("u%d@example.com", i))
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := db.ExecContext(t.Context(), `
		INSERT INTO profiles (user_id, handle, nickname, city, gender, avatar, created_at, updated_at)
		SELECT id, 'USER' || id, 'name', '上海', 'male', 'https://example.com/a.png', ?, ? FROM users`, createdAt, createdAt)
	if err != nil {
		t.Fatal(err)
	}
	profiles := profile.NewService(db)
	listing := sampleListingRequest()
	for i := range sellerCount {
		if _, err := profiles.CreateListing(t.Context(), int64(i+1), listing); err != nil {
			t.Fatal(err)
		}
	}
	readPage := func(query string, firstID, count int) *string {
		t.Helper()
		resp := profileRequest(router, "GET", usersPath+query, "", nil, "")
		var page struct {
			Items      []profile.ListItem `json:"items"`
			NextCursor *string            `json:"next_cursor"`
			Summary    profile.DiscoverySummary
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if resp.Code != 200 || len(page.Items) != count {
			t.Fatalf("%s: status %d, items %d, want %d", query, resp.Code, len(page.Items), count)
		}
		if page.Summary.ListedUserCount != sellerCount || page.Summary.TotalAvailableMinutes7D != 60*sellerCount || page.Summary.AsOf.IsZero() {
			t.Fatalf("%s: global summary = %+v", query, page.Summary)
		}
		for i, item := range page.Items {
			if item.UserID != int64(firstID-i) || !item.HasListed || item.AvailableMinutes7D != 60 || !reflect.DeepEqual(item.Tags, listing.Tags) {
				t.Fatalf("%s: item %d = %+v", query, i, item)
			}
		}
		return page.NextCursor
	}
	for _, tc := range []struct {
		query string
		size  int
	}{{"", 20}, {"?limit=50", 50}, {"?limit=01", 1}} {
		cursor := readPage(tc.query, sellerCount, tc.size)
		if cursor == nil || *cursor == "" {
			t.Fatalf("%s: missing cursor", tc.query)
		}
		remaining := sellerCount - tc.size
		if next := readPage("?sort=default&limit=50&cursor="+*cursor, remaining, remaining); next != nil {
			t.Fatalf("%s: unexpected cursor on last page %q", tc.query, *next)
		}
	}
	if next := readPage("?limit=1&max_hourly_rate_cents=0", 0, 0); next != nil {
		t.Fatalf("unexpected cursor on empty page %q", *next)
	}
	criteria := url.Values{
		"sort": {"hourly_rate_asc"}, "city": {"上海"}, "gender": {"male"},
		"min_hourly_rate_cents": {"20000"}, "max_hourly_rate_cents": {"20000"}, "limit": {"1"},
	}
	cursor := readPage("?"+criteria.Encode(), sellerCount, 1)
	if cursor == nil {
		t.Fatal("missing filtered cursor")
	}
	criteria.Set("cursor", *cursor)
	criteria.Set("limit", "50")
	criteria.Set("min_hourly_rate_cents", "020000")
	if next := readPage("?"+criteria.Encode(), sellerCount-1, sellerCount-1); next != nil {
		t.Fatalf("unexpected cursor on last filtered page %q", *next)
	}
	for key, changed := range map[string]string{
		"sort": "hourly_rate_desc", "city": "香港", "gender": "female",
		"min_hourly_rate_cents": "19999", "max_hourly_rate_cents": "20001", "cursor": *cursor + "\n",
	} {
		t.Run("changed_"+key, func(t *testing.T) {
			original := criteria.Get(key)
			criteria.Set(key, changed)
			resp := profileRequest(router, "GET", usersPath+"?"+criteria.Encode(), "", nil, "")
			criteria.Set(key, original)
			expectAuthError(t, resp, 400, "invalid_request")
		})
	}
}

func TestDiscoveryMinutesFollowBookingOnBothCalendars(t *testing.T) {
	router, db := bookingConsoleRouter(t)
	buyer, _ := profileAccount(t, router, "discovery-buyer@example.com")
	seller, sellerID := profileAccount(t, router, "discovery-seller@example.com")
	listing := sampleListingRequest()
	createTestListing(t, router, buyer, listing)
	createTestListing(t, router, seller, listing)
	slot := listing.Availabilities[0].Slot
	slot.StartAt = slot.StartAt.Add(15 * time.Minute)
	slot.EndAt = slot.EndAt.Add(-15 * time.Minute)
	check := func(want int64) {
		t.Helper()
		resp := profileRequest(router, "GET", usersPath, "", nil, "")
		var page profile.ListPage
		if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil || resp.Code != 200 || len(page.Items) != 2 ||
			page.Summary.ListedUserCount != 2 || page.Summary.TotalAvailableMinutes7D != 2*want {
			t.Fatalf("discovery: %d %s, want two sellers with %d minutes each", resp.Code, resp.Body, want)
		}
		for _, item := range page.Items {
			if item.AvailableMinutes7D != want {
				t.Fatalf("user %d: got %d minutes, want %d", item.UserID, item.AvailableMinutes7D, want)
			}
		}
	}
	hold := func() httpBooking {
		t.Helper()
		b := expectHTTPBooking(t, profileRequest(router, "POST", bookingsPath, bookingBody(t, router, buyer, sellerID, slot), buyer, ""), 201, booking.Negotiating)
		check(60)
		b = signFirst(t, router, buyer, b)
		path := fmt.Sprintf("%s/%d/contract-versions/1/accept", bookingsPath, b.ID)
		held := expectHTTPBooking(t, profileRequest(router, "POST", path, versionBody(b.Version), seller, ""), 200, booking.AwaitingPayment)
		check(30)
		return held
	}
	cancel := func(b httpBooking) {
		t.Helper()
		path := fmt.Sprintf("%s/%d/cancel", bookingsPath, b.ID)
		expectHTTPCancellation(t, profileRequest(router, "POST", path, versionBody(b.Version), buyer, ""), b)
		check(60)
	}
	cancel(hold())
	paid := simulateBookingPayment(t, router, buyer, hold())
	check(30)
	cancel(paid)
	expiring := hold()
	if _, err := db.ExecContext(t.Context(), "UPDATE bookings SET next_deadline_at = ? WHERE id = ?", time.Now().UnixMicro(), expiring.ID); err != nil {
		t.Fatal(err)
	}
	check(60)
}

func TestUserListInvalidQuery(t *testing.T) {
	router, _ := authRouter(t, false)
	const cursor = "AAAAAAAAAGQAAAAAAAAACQ"
	for _, query := range []string{
		"limit", "limit=", "limit=0", "limit=51", "limit=-1", "limit=+1", "limit=%2B1",
		"limit=1%20", "limit=1.0", "limit=１", "limit=99999999999999999999999",
		"limit=1&limit=1", "limit=2&sort=recent", "limit=2&cursor=%ZZ", "limit=2;cursor=x",
		"cursor", "cursor=", "cursor=" + cursor, "cursor=" + cursor + "&cursor=" + cursor, "cursor=" + cursor + "%3D%3D",
		"cursor=" + cursor[:20], "cursor=" + cursor + "AA", "cursor=" + cursor + "%0A",
		"cursor=" + strings.Repeat("!", 22), "cursor=" + cursor[:21] + "R",
		"cursor=AAAAAAAAAAAAAAAAAAAAAA", "cursor=_____________________w",
		"sort=", "sort=default&sort=available_today", "city=", "city=广州", "city=上海&city=香港",
		"gender=", "gender=other", "gender=male&gender=female",
		"min_hourly_rate_cents=-1", "max_hourly_rate_cents=-1", "min_hourly_rate_cents=1.5", "max_hourly_rate_cents=",
		"min_hourly_rate_cents=2&max_hourly_rate_cents=1", "max_hourly_rate_cents=9223372036854775808",
	} {
		t.Run(query, func(t *testing.T) {
			resp := profileRequest(router, "GET", usersPath+"?"+query, "", nil, "")
			expectAuthError(t, resp, 400, "invalid_request")
		})
	}
}

func TestUserListMethodNotAllowed(t *testing.T) {
	router, _ := authRouter(t, false)
	post := profileRequest(router, "POST", usersPath, "", nil, "")
	expectAuthError(t, post, 405, "method_not_allowed")
	if got := post.Header().Get("Allow"); got != "GET" {
		t.Fatalf("POST Allow = %q", got)
	}
	server := httptest.NewServer(router)
	defer server.Close()
	head, err := server.Client().Head(server.URL + usersPath)
	if err != nil {
		t.Fatal(err)
	}
	defer head.Body.Close()
	body, err := io.ReadAll(head.Body)
	if err != nil {
		t.Fatal(err)
	}
	if head.StatusCode != 405 || head.Header.Get("Allow") != "GET" || len(body) != 0 {
		t.Fatalf("HEAD: status %d, Allow %q, body %q", head.StatusCode, head.Header.Get("Allow"), body)
	}
}

func TestUserListTagReadFailure(t *testing.T) {
	router, db := authRouter(t, false)
	cookie, id := profileAccountWithHandle(t, router, "test@example.com", "MING")
	createTestListing(t, router, cookie, sampleListingRequest())
	other, _ := profileAccountWithHandle(t, router, "other@example.com", "OTHER")
	createTestListing(t, router, other, sampleListingRequest())
	first := profileRequest(router, "GET", usersPath+"?limit=1", "", nil, "")
	var page profile.ListPage
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil || first.Code != 200 || page.NextCursor == nil {
		t.Fatalf("first page: %d %s", first.Code, first.Body)
	}
	if _, err := db.ExecContext(t.Context(), "DELETE FROM seller_listings WHERE user_id = ?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "DROP TABLE listing_tags"); err != nil {
		t.Fatal(err)
	}
	resp := profileRequest(router, "GET", usersPath, "", nil, "")
	expectAuthError(t, resp, 500, "internal_error")
	if strings.Contains(resp.Body.String(), "listing_tags") {
		t.Fatalf("database details in response: %s", resp.Body.String())
	}
	empty := profileRequest(router, "GET", usersPath+"?cursor="+*page.NextCursor, "", nil, "")
	if empty.Code != 200 {
		t.Fatalf("empty page should skip the tag query: %d %s", empty.Code, empty.Body.String())
	}
}
