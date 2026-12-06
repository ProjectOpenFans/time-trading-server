package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/sellerprofile"
)

func TestDateOverrideHTTPAndConvertSelectionToWeekly(t *testing.T) {
	router, _ := authRouter(t, false)
	owner, ownerID := profileAccount(t, router, "overrides@example.com")
	const path = "/api/calendar/date-overrides"
	start := time.Now().UTC().Truncate(time.Hour).AddDate(0, 0, 3)
	first := calendar.Slot{StartAt: start, EndAt: start.Add(2 * time.Hour)}
	next := calendar.Slot{StartAt: first.StartAt.AddDate(0, 0, 7), EndAt: first.EndAt.AddDate(0, 0, 7)}
	change := calendar.DateOverride{Slot: calendar.Slot{StartAt: next.StartAt, EndAt: next.EndAt.Add(-time.Hour)}, State: calendar.Unavailable}
	raw, err := json.Marshal(change)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	expectAuthError(t, profileRequest(router, "PUT", path, body, nil, ""), 401, "unauthorized")
	expectAuthError(t, profileRequest(router, "PUT", path, body, owner, ""), 409, "listing_required")
	enableTestCalendar(t, router, owner)
	expectAuthError(t, profileRequest(router, "PUT", path, body, owner, "https://other.example"), 403, "cross_origin_denied")
	for _, invalid := range []string{
		availabilityBody(change.Slot), strings.Replace(body, "unavailable", "weekly", 1), strings.Replace(body, "Z", "", 1),
		strings.TrimSuffix(body, "}") + `,"user_id":1}`, strings.TrimSuffix(body, "}") + `,"repeat":"weekly"}`,
	} {
		expectAuthError(t, profileRequest(router, "PUT", path, invalid, owner, ""), 400, "invalid_request")
	}
	once := expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(first), owner, ""), 201, first)
	series := strings.TrimSuffix(availabilityBody(first), "}") + `,"repeat":"weekly"}`
	updated := profileRequest(router, "PUT", fmt.Sprintf("%s/%d", availabilityPath, once.ID), series, owner, "")
	var result struct{ Availability calendar.Availability }
	if updated.Code != 200 || json.Unmarshal(updated.Body.Bytes(), &result) != nil || result.Availability.ID != once.ID || result.Availability.Repeat != calendar.Weekly {
		t.Fatal("convert selection", updated.Code, updated.Body.String())
	}
	for range 2 {
		resp := profileRequest(router, "PUT", path, body, owner, "")
		if resp.Code != 204 || resp.Body.Len() != 0 {
			t.Fatal(resp.Code, resp.Body.String())
		}
	}
	rest := calendar.Slot{StartAt: change.EndAt, EndAt: next.EndAt}
	expectPublicSlots(t, router, ownerID, first, first)
	expectPublicSlots(t, router, ownerID, next, rest)
	own := profileRequest(router, "GET", ownCalendarPath+calendarQuery(next.StartAt, next.EndAt), "", owner, "")
	occurrence := result.Availability
	occurrence.Slot = next
	expectCalendarJSON(t, own, 200, map[string]any{"calendar": map[string]any{
		"from": next.StartAt, "to": next.EndAt, "availabilities": []calendar.Availability{occurrence},
		"date_overrides": []calendar.DateOverride{change}, "available_slots": []calendar.Slot{rest}, "available_minutes": 60, "events": []any{},
	}})
	resp := profileRequest(router, "PUT", path, strings.Replace(body, "unavailable", "inherit", 1), owner, "")
	if resp.Code != 204 {
		t.Fatal(resp.Code, resp.Body.String())
	}
	expectPublicSlots(t, router, ownerID, next, next)
}

func TestSellerSaveChecksLiveBookingsAgainstFinalCalendar(t *testing.T) {
	h, _, _ := conversationRouter(t)
	seller, sellerID := profileAccount(t, h, "editor-seller@example.test")
	buyer, _ := profileAccount(t, h, "editor-buyer@example.test")
	enableTestCalendar(t, h, seller)
	start := time.Now().UTC().Truncate(time.Minute).Add(72 * time.Hour)
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	once := expectAvailability(t, profileRequest(h, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
	_, path := createOwnedConversation(t, h, conversation.TimeListing, seller)
	action := func(id, name string, data any) *httptest.ResponseRecorder {
		t.Helper()
		body := listingJSON(t, map[string]any{"client_action_id": id, "action": name, "data": data})
		return chatRequest(h, "POST", path+"/actions", body, seller)
	}
	changes := sellerprofile.Changes{
		AvailabilityChanges: []sellerprofile.AvailabilityChange{{Op: "remove", ID: &once.ID}},
		TagChanges:          &sellerprofile.TagChanges{Add: []string{"人像"}},
	}
	chatJSON[conversation.ActionResult](t, action("remove", "edit_seller_preview", changes), 200)
	b := expectHTTPBooking(t, profileRequest(h, "POST", bookingsPath, bookingBody(t, h, buyer, sellerID, slot), buyer, ""), 201, booking.Negotiating)
	save := func() *httptest.ResponseRecorder { return action("save", "save_seller_profile", struct{}{}) }
	expectHTTPBoundBookings(t, save(), b)
	expectPublicSlots(t, h, sellerID, slot, slot)
	d := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", seller), 200)
	var editor sellerprofile.Editor
	if len(d.PinnedCards) != 1 || json.Unmarshal(d.PinnedCards[0].Data, &editor) != nil || editor.Pending == nil ||
		len(editor.Current.Availabilities) != 1 || editor.Current.Availabilities[0].ID != once.ID || len(editor.Preview.Availabilities) != 0 ||
		slices.Contains(editor.Current.Tags, "人像") || !slices.Contains(editor.Preview.Tags, "人像") {
		t.Fatal("saved values and staged edits after conflict", editor)
	}

	date := calendar.DateOverride{Slot: slot, State: calendar.Available}
	chatJSON[conversation.ActionResult](t, action("replace-with-date", "edit_seller_preview", sellerprofile.Changes{DateOverrides: []calendar.DateOverride{date}}), 200)
	chatJSON[conversation.ActionResult](t, save(), 200)
	own := profileRequest(h, "GET", ownCalendarPath+calendarQuery(slot.StartAt, slot.EndAt), "", seller, "")
	expectCalendarJSON(t, own, 200, map[string]any{"calendar": map[string]any{
		"from": slot.StartAt, "to": slot.EndAt, "availabilities": []any{}, "date_overrides": []calendar.DateOverride{date},
		"available_slots": []calendar.Slot{slot}, "available_minutes": 60, "events": []any{},
	}})
	if listing := expectListing(t, chatRequest(h, "GET", listingPath, "", seller), 200); !slices.Contains(listing.Tags, "人像") {
		t.Fatal("tag missing after successful save", listing.Tags)
	}
	date.State = calendar.Inherit
	restore := func() *httptest.ResponseRecorder {
		return profileRequest(h, "PUT", "/api/calendar/date-overrides", listingJSON(t, date), seller, "")
	}
	expectHTTPBoundBookings(t, restore(), b)
	expectHTTPBooking(t, profileRequest(h, "POST", fmt.Sprintf("%s/%d/cancel", bookingsPath, b.ID), versionBody(b.Version), buyer, ""), 200, booking.Cancelled)
	if r := restore(); r.Code != 204 {
		t.Fatal(r.Code, r.Body)
	}
	expectPublicSlots(t, h, sellerID, slot)
}
