package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/testfixture"
)

const listingPath = "/api/listing"

func sampleListingRequest() profile.ListingInput {
	start := time.Now().UTC().Truncate(time.Minute).Add(72 * time.Hour)
	return profile.ListingInput{
		ListingFields:  profile.ListingFields{Tags: []string{"摄影"}, ExpectedHourlyRateCents: new(int64(20000))},
		Availabilities: []calendar.AvailabilityInput{{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}}},
	}
}

func listingJSON(t *testing.T, input any) string {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func expectListing(t *testing.T, resp *httptest.ResponseRecorder, status int) profile.Listing {
	t.Helper()
	var body struct{ Listing profile.Listing }
	if resp.Code != status || json.Unmarshal(resp.Body.Bytes(), &body) != nil ||
		body.Listing.FirstListedAt.IsZero() || body.Listing.ExpectedHourlyRateCents == nil ||
		resp.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("listing response = %d %s, want %d", resp.Code, resp.Body.String(), status)
	}
	return body.Listing
}

func createTestListing(t *testing.T, router http.Handler, cookie *http.Cookie, input profile.ListingInput) profile.Listing {
	t.Helper()
	return expectListing(t, profileRequest(router, "POST", listingPath, listingJSON(t, input), cookie, ""), 201)
}

func enableTestCalendar(t *testing.T, router http.Handler, cookie *http.Cookie) {
	t.Helper()
	input := sampleListingRequest()
	createTestListing(t, router, cookie, input)
	slot := input.Availabilities[0]
	resp := profileRequest(router, "GET", ownCalendarPath+calendarQuery(slot.StartAt, slot.EndAt), "", cookie, "")
	var body struct{ Calendar calendar.Schedule }
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &body) != nil || len(body.Calendar.Availabilities) != 1 {
		t.Fatalf("bootstrap calendar = %d %s", resp.Code, resp.Body.String())
	}
	remove := profileRequest(router, "DELETE", fmt.Sprintf("%s/%d", availabilityPath, body.Calendar.Availabilities[0].ID), "", cookie, "")
	if remove.Code != 204 {
		t.Fatalf("bootstrap deletion = %d %s", remove.Code, remove.Body.String())
	}
}

func expectListingRows(t *testing.T, db *sql.DB, want [3]int) {
	t.Helper()
	var got [3]int
	err := db.QueryRow(`SELECT (SELECT count(*) FROM seller_listings), (SELECT count(*) FROM listing_tags),
		(SELECT count(*) FROM calendar_availabilities)`).Scan(&got[0], &got[1], &got[2])
	if err != nil || got != want {
		t.Fatalf("listing, tag and availability rows = %v, want %v, error = %v", got, want, err)
	}
}

func TestFirstListingRequiresTagsRateAndFutureAvailability(t *testing.T) {
	router, db := authRouter(t, false)
	owner, id := profileAccount(t, router, "first-listing@example.com")
	input := sampleListingRequest()
	publicPath := fmt.Sprintf("/api/users/%d/profile", id)
	if p := expectProfile(t, profileRequest(router, "GET", publicPath, "", nil, ""), 200); p.HasListed || p.ExpectedHourlyRateCents != nil {
		t.Fatalf("profile before listing = %+v", p)
	}
	expectAuthError(t, profileRequest(router, "GET", listingPath, "", nil, ""), 401, "unauthorized")
	expectAuthError(t, profileRequest(router, "GET", listingPath, "", owner, ""), 404, "listing_not_found")
	expectAuthError(t, profileRequest(router, "PATCH", listingPath, `{"bio":"自我介绍"}`, owner, ""), 409, "listing_required")
	expectAuthError(t, profileRequest(router, "POST", availabilityPath, availabilityBody(input.Availabilities[0].Slot), owner, ""), 409, "listing_required")
	expectAuthError(t, profileRequest(router, "POST", listingPath, listingJSON(t, input), nil, ""), 401, "unauthorized")
	for _, tc := range []struct {
		field string
		edit  func(*profile.ListingInput)
	}{
		{"tags", func(in *profile.ListingInput) { in.Tags = nil }},
		{"expected_hourly_rate_cents", func(in *profile.ListingInput) { in.ExpectedHourlyRateCents = nil }},
		{"availabilities", func(in *profile.ListingInput) { in.Availabilities = nil }},
		{"availabilities", func(in *profile.ListingInput) {
			start := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Hour)
			in.Availabilities[0].Slot = calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
		}},
	} {
		invalid := sampleListingRequest()
		tc.edit(&invalid)
		expectAuthError(t, profileRequest(router, "POST", listingPath, listingJSON(t, invalid), owner, ""), 400, "invalid_listing_"+tc.field)
		expectListingRows(t, db, [3]int{})
	}
	listing := createTestListing(t, router, owner, input)
	if len(listing.TradingPreferences) != 0 || len(listing.Attachments) != 0 || listing.Bio != "" {
		t.Fatalf("optional defaults = %+v", listing)
	}
	expectListingRows(t, db, [3]int{1, 1, 1})
	slot := input.Availabilities[0].Slot
	expectPublicSlots(t, router, id, slot, slot)
	if p := expectProfile(t, profileRequest(router, "GET", publicPath, "", nil, ""), 200); !p.HasListed || *p.ExpectedHourlyRateCents != 20000 {
		t.Fatalf("profile after listing = %+v", p)
	}
}

func TestWeeklyListingStaysCompletedAfterClearingCalendar(t *testing.T) {
	router, db := authRouter(t, false)
	owner, id := profileAccount(t, router, "weekly-listing@example.com")
	input := sampleListingRequest()
	slot := input.Availabilities[0].Slot
	input.Availabilities[0] = calendar.AvailabilityInput{
		Slot:   calendar.Slot{StartAt: slot.StartAt.AddDate(0, 0, -14), EndAt: slot.EndAt.AddDate(0, 0, -14)},
		Repeat: calendar.Weekly,
	}
	listing := createTestListing(t, router, owner, input)
	expectPublicSlots(t, router, id, slot, slot)
	resp := profileRequest(router, "GET", ownCalendarPath+calendarQuery(slot.StartAt, slot.EndAt), "", owner, "")
	var body struct{ Calendar calendar.Schedule }
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &body) != nil || len(body.Calendar.Availabilities) != 1 ||
		body.Calendar.Availabilities[0].Repeat != calendar.Weekly {
		t.Fatalf("weekly schedule = %d %s", resp.Code, resp.Body.String())
	}
	path := fmt.Sprintf("%s/%d", availabilityPath, body.Calendar.Availabilities[0].ID)
	if removed := profileRequest(router, "DELETE", path, "", owner, ""); removed.Code != 204 {
		t.Fatalf("deleted weekly record = %d %s", removed.Code, removed.Body.String())
	}
	expectPublicSlots(t, router, id, slot)
	expectListingRows(t, db, [3]int{1, 1, 0})
	if p := expectProfile(t, profileRequest(router, "GET", ownProfilePath, "", owner, ""), 200); !p.HasListed {
		t.Fatalf("clearing availability reset listing status: %+v", p)
	}
	current := expectListing(t, profileRequest(router, "GET", listingPath, "", owner, ""), 200)
	if !current.FirstListedAt.Equal(listing.FirstListedAt) {
		t.Fatal(current.FirstListedAt)
	}
	expectAuthError(t, profileRequest(router, "POST", listingPath, listingJSON(t, input), owner, ""), 409, "already_listed")
}

func TestFirstListingUsesContinuousPublicFreeTime(t *testing.T) {
	for _, tc := range []struct {
		name     string
		gap      int
		accepted bool
	}{{"four minutes", 4, false}, {"exactly five minutes", 5, true}, {"six minutes", 6, true}} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := authRouter(t, false)
			buyer, buyerID := profileAccount(t, h, "listing-buyer@example.test")
			seller, sellerID := profileAccount(t, h, "listing-seller@example.test")
			input := sampleListingRequest()
			start := input.Availabilities[0].StartAt
			slot := func(from, to int) calendar.Slot {
				return calendar.Slot{StartAt: start.Add(time.Duration(from) * time.Minute), EndAt: start.Add(time.Duration(to) * time.Minute)}
			}
			input.Availabilities = []calendar.AvailabilityInput{{Slot: slot(-10, 20)}}
			createTestListing(t, h, seller, input)
			for _, busy := range []calendar.Slot{slot(-8, 2), slot(2+tc.gap, 18)} {
				order := expectHTTPBooking(t, profileRequest(h, "POST", bookingsPath, bookingBody(t, h, buyer, sellerID, busy), buyer, ""), 201, booking.Negotiating)
				order = signFirst(t, h, buyer, order)
				accept := fmt.Sprintf("%s/%d/contract-versions/1/accept", bookingsPath, order.ID)
				expectHTTPBooking(t, profileRequest(h, "POST", accept, versionBody(order.Version), seller, ""), 200, booking.AwaitingPayment)
			}
			input.Availabilities = []calendar.AvailabilityInput{{Slot: slot(5, 10)}, {Slot: slot(0, 5)}}
			res := profileRequest(h, "POST", listingPath, listingJSON(t, input), buyer, "")
			if !tc.accepted {
				expectAuthError(t, res, 400, "invalid_listing_availabilities")
				expectAuthError(t, profileRequest(h, "GET", listingPath, "", buyer, ""), 404, "listing_not_found")
				expectPublicSlots(t, h, buyerID, slot(0, 10))
				return
			}
			expectListing(t, res, 201)
			expectPublicSlots(t, h, buyerID, slot(0, 10), slot(2, 2+tc.gap))
		})
	}
}

func TestListingPatchNullClearsOnlyProvidedOptionalFields(t *testing.T) {
	h, db := authRouter(t, false)
	owner, id := profileAccount(t, h, "clear-listing@example.test")
	if err := testfixture.ReadyFile(t.Context(), db, id, "portfolio", "work"); err != nil {
		t.Fatal(err)
	}
	input := sampleListingRequest()
	input.Bio = "周末练摄影"
	input.AttachmentFileIDs = []string{"work"}
	input.TradingPreferences = []string{"周末"}
	createTestListing(t, h, owner, input)
	patch := func(body string) profile.Listing {
		return expectListing(t, profileRequest(h, "PATCH", listingPath, body, owner, ""), 200)
	}
	got := patch(`{"trading_preferences":null}`)
	if got.TradingPreferences == nil || len(got.TradingPreferences) != 0 || got.Bio != input.Bio || !reflect.DeepEqual(files.IDs(got.Attachments), input.AttachmentFileIDs) {
		t.Fatal(got)
	}
	got = patch(`{"bio":null,"attachment_file_ids":null}`)
	if got.Bio != "" || got.Attachments == nil || len(got.Attachments) != 0 || !reflect.DeepEqual(got.Tags, input.Tags) || *got.ExpectedHourlyRateCents != *input.ExpectedHourlyRateCents {
		t.Fatal(got)
	}
	for _, field := range []string{"tags", "expected_hourly_rate_cents"} {
		expectAuthError(t, profileRequest(h, "PATCH", listingPath, fmt.Sprintf(`{%q:null}`, field), owner, ""), 400, "invalid_listing_"+field)
	}
}

func TestListingPublicFieldsAndPrivatePreferences(t *testing.T) {
	router, db := authRouter(t, false)
	owner, id := profileAccountWithHandle(t, router, "private-listing@example.com", "MING")
	other, _ := profileAccount(t, router, "other-listing@example.com")
	input := sampleListingRequest()
	input.Bio = strings.Repeat("字", 20)
	input.TradingPreferences = []string{"仅我可见的接单偏好"}
	for i := range 10 {
		fileID := fmt.Sprintf("work-%d", i)
		if err := testfixture.ReadyFile(t.Context(), db, id, "portfolio", fileID); err != nil {
			t.Fatal(err)
		}
		input.AttachmentFileIDs = append(input.AttachmentFileIDs, fileID)
	}
	first := createTestListing(t, router, owner, input)
	if first.Bio != input.Bio || !reflect.DeepEqual(files.IDs(first.Attachments), input.AttachmentFileIDs) ||
		!reflect.DeepEqual(first.TradingPreferences, input.TradingPreferences) {
		t.Fatalf("created listing = %+v", first)
	}
	publicPath := fmt.Sprintf("/api/users/%d/profile", id)
	if p := expectProfile(t, profileRequest(router, "GET", publicPath, "", other, ""), 200); p.Bio != input.Bio ||
		!reflect.DeepEqual(files.IDs(p.Attachments), input.AttachmentFileIDs) {
		t.Fatalf("public fields = %+v", p)
	}
	for _, path := range []string{publicPath, "/api/users", "/api/users/search?query=MING", ownProfilePath} {
		visible := profileRequest(router, "GET", path, "", owner, "")
		if visible.Code != 200 || strings.Contains(visible.Body.String(), "trading_preferences") ||
			strings.Contains(visible.Body.String(), input.TradingPreferences[0]) {
			t.Fatalf("preferences escaped on %s: %d %s", path, visible.Code, visible.Body.String())
		}
	}
	expectAuthError(t, profileRequest(router, "GET", listingPath, "", other, ""), 404, "listing_not_found")
	expectAuthError(t, profileRequest(router, "GET", listingPath+fmt.Sprintf("?user_id=%d", id), "", other, ""), 400, "invalid_request")
	expectAuthError(t, profileRequest(router, "PATCH", listingPath, fmt.Sprintf(`{"user_id":%d,"trading_preferences":[]}`, id), other, ""), 400, "invalid_request")
	for _, tc := range []struct {
		code string
		body any
	}{
		{"bio", map[string]any{"bio": strings.Repeat("字", 21)}},
		{"bio", map[string]any{"bio": "一句\n两行"}},
		{"attachment_file_ids", map[string]any{"attachment_file_ids": append(input.AttachmentFileIDs, "https://example.test/11.pdf")}},
		{"attachment_file_ids", map[string]any{"attachment_file_ids": []string{"file:///tmp/private.pdf"}}},
		{"trading_preferences", map[string]any{"trading_preferences": []string{" "}}},
	} {
		expectAuthError(t, profileRequest(router, "PATCH", listingPath, listingJSON(t, tc.body), owner, ""), 400, "invalid_listing_"+tc.code)
	}
	if got := expectListing(t, profileRequest(router, "GET", listingPath, "", owner, ""), 200); !reflect.DeepEqual(got, first) {
		t.Fatalf("rejected patches changed listing: %+v", got)
	}
	cleared := expectListing(t, profileRequest(router, "PATCH", listingPath, `{"bio":"","attachment_file_ids":[],"trading_preferences":[]}`, owner, ""), 200)
	if cleared.Bio != "" || len(cleared.Attachments) != 0 || len(cleared.TradingPreferences) != 0 ||
		!reflect.DeepEqual(cleared.Tags, first.Tags) || *cleared.ExpectedHourlyRateCents != *first.ExpectedHourlyRateCents {
		t.Fatalf("cleared listing = %+v", cleared)
	}
}

func TestFirstListingRollsBackAndPublishesOnce(t *testing.T) {
	router, db := authRouter(t, false)
	owner, _ := profileAccount(t, router, "concurrent-listing@example.com")
	input := sampleListingRequest()
	start := input.Availabilities[0].EndAt.Add(time.Hour)
	input.Availabilities = append(input.Availabilities, calendar.AvailabilityInput{
		Slot: calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)},
	})
	trigger := fmt.Sprintf(`CREATE TRIGGER reject_slot BEFORE INSERT ON calendar_availabilities WHEN NEW.start_at=%d
		BEGIN SELECT RAISE(ABORT, 'reject listing slot'); END`, start.Unix())
	if _, err := db.Exec(trigger); err != nil {
		t.Fatal(err)
	}
	body := listingJSON(t, input)
	expectAuthError(t, profileRequest(router, "POST", listingPath, body, owner, ""), 500, "internal_error")
	expectListingRows(t, db, [3]int{})
	if _, err := db.Exec("DROP TRIGGER reject_slot"); err != nil {
		t.Fatal(err)
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	begin := make(chan struct{})
	for range 2 {
		go func() {
			<-begin
			responses <- profileRequest(router, "POST", listingPath, body, owner, "")
		}()
	}
	close(begin)
	accepted, rejected := <-responses, <-responses
	if accepted.Code == 409 {
		accepted, rejected = rejected, accepted
	}
	expectListing(t, accepted, 201)
	expectAuthError(t, rejected, 409, "already_listed")
	expectListingRows(t, db, [3]int{1, 1, 2})
}
