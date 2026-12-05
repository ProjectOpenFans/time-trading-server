package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestWeeklyCalendarHTTPManagement(t *testing.T) {
	router, _ := authRouter(t, false)
	owner, ownerID := profileAccount(t, router, "weekly@example.com")
	other, _ := profileAccount(t, router, "other-weekly@example.com")
	enableTestCalendar(t, router, owner)
	enableTestCalendar(t, router, other)
	const week = 7 * 24 * time.Hour
	start := time.Now().UTC().Truncate(24 * time.Hour).Add(72*time.Hour + 10*time.Hour + 3*time.Minute)
	first := calendar.Slot{StartAt: start, EndAt: start.Add(5 * time.Minute)}
	beijing := time.FixedZone("北京时间", 8*60*60)
	body := func(slot calendar.Slot, repeat string) string {
		t.Helper()
		input := calendar.AvailabilityInput{
			Slot: calendar.Slot{StartAt: slot.StartAt.In(beijing), EndAt: slot.EndAt.In(beijing)}, Repeat: repeat,
		}
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	save := func(method, path string, slot calendar.Slot, status int) calendar.Availability {
		t.Helper()
		resp := profileRequest(router, method, path, body(slot, "weekly"), owner, "")
		var result struct{ Availability calendar.Availability }
		if err := json.Unmarshal(resp.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		rule := result.Availability
		if rule.ID < 1 || rule.CreatedAt.IsZero() || rule.UpdatedAt.IsZero() {
			t.Fatalf("missing rule: %d %s", resp.Code, resp.Body.String())
		}
		expectCalendarJSON(t, resp, status, map[string]any{"availability": map[string]any{
			"id": rule.ID, "repeat": "weekly", "start_at": slot.StartAt, "end_at": slot.EndAt,
			"first_slot": slot, "created_at": rule.CreatedAt, "updated_at": rule.UpdatedAt,
		}})
		return rule
	}
	expectAuthError(t, profileRequest(router, "POST", availabilityPath, body(first, "daily"), owner, ""), 400, "invalid_request")
	expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(first), owner, ""), 201, first)
	rule := save("POST", availabilityPath, first, 201)
	path := fmt.Sprintf("%s/%d", availabilityPath, rule.ID)
	expectAuthError(t, profileRequest(router, "PUT", path, availabilityBody(first), owner, ""), 409, "availability_conflict")
	next := calendar.Slot{StartAt: start.Add(week), EndAt: first.EndAt.Add(week)}
	occurrence := rule
	occurrence.Slot = next
	own := profileRequest(router, "GET", ownCalendarPath+calendarQuery(next.StartAt, next.EndAt), "", owner, "")
	expectCalendarJSON(t, own, 200, map[string]any{"calendar": map[string]any{
		"from": next.StartAt, "to": next.EndAt, "availabilities": []calendar.Availability{occurrence}, "date_overrides": []any{},
		"available_slots": []calendar.Slot{next}, "available_minutes": 5, "events": []any{},
	}})
	expectPublicSlots(t, router, ownerID, next, next)
	for _, method := range []string{"PUT", "DELETE"} {
		expectAuthError(t, profileRequest(router, method, path, body(first, "weekly"), other, ""), 404, "availability_not_found")
	}

	moved := calendar.Slot{StartAt: start.Add(time.Hour), EndAt: first.EndAt.Add(time.Hour)}
	updated := save("PUT", path, moved, 200)
	if updated.ID != rule.ID {
		t.Fatalf("rule id changed from %d to %d", rule.ID, updated.ID)
	}
	movedNext := calendar.Slot{StartAt: moved.StartAt.Add(week), EndAt: moved.EndAt.Add(week)}
	expectPublicSlots(t, router, ownerID, next)
	expectPublicSlots(t, router, ownerID, moved, moved)
	expectPublicSlots(t, router, ownerID, movedNext, movedNext)
	if resp := profileRequest(router, "DELETE", path, "", owner, ""); resp.Code != http.StatusNoContent {
		t.Fatalf("delete rule: %d %s", resp.Code, resp.Body.String())
	}
	expectPublicSlots(t, router, ownerID, moved)
	expectPublicSlots(t, router, ownerID, movedNext)
	expectPublicSlots(t, router, ownerID, first, first)
}
