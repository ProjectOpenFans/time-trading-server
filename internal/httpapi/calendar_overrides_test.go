package httpapi

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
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
		"date_overrides": []calendar.DateOverride{change}, "available_slots": []calendar.Slot{rest}, "events": []any{},
	}})
	resp := profileRequest(router, "PUT", path, strings.Replace(body, "unavailable", "inherit", 1), owner, "")
	if resp.Code != 204 {
		t.Fatal(resp.Code, resp.Body.String())
	}
	expectPublicSlots(t, router, ownerID, next, next)
}
