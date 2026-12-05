package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

const ownCalendarPath = "/api/calendar"
const availabilityPath = ownCalendarPath + "/availabilities"

func calendarQuery(from, to time.Time) string {
	return "?" + url.Values{
		"from": {from.Format(time.RFC3339Nano)},
		"to":   {to.Format(time.RFC3339Nano)},
	}.Encode()
}

func availabilityBody(slot calendar.Slot) string {
	return fmt.Sprintf(`{"start_at":%q,"end_at":%q}`, slot.StartAt.Format(time.RFC3339Nano), slot.EndAt.Format(time.RFC3339Nano))
}

func expectCalendarJSON(t *testing.T, resp *httptest.ResponseRecorder, status int, body any) {
	t.Helper()
	if resp.Code != status {
		t.Fatalf("status = %d, want %d, body = %s", resp.Code, status, resp.Body.String())
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(resp.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("response = %s, want %s", resp.Body.String(), data)
	}
}

func expectAvailability(t *testing.T, resp *httptest.ResponseRecorder, status int, slot calendar.Slot) calendar.Availability {
	t.Helper()
	var body struct {
		Availability calendar.Availability `json:"availability"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	record := body.Availability
	if record.ID <= 0 || record.CreatedAt.IsZero() || record.UpdatedAt.IsZero() {
		t.Fatalf("incomplete record: %d %s", resp.Code, resp.Body.String())
	}
	expectCalendarJSON(t, resp, status, map[string]any{"availability": map[string]any{
		"id": record.ID, "start_at": slot.StartAt.UTC(), "end_at": slot.EndAt.UTC(),
		"created_at": record.CreatedAt.UTC().Truncate(time.Second), "updated_at": record.UpdatedAt.UTC().Truncate(time.Second),
	}})
	return record
}

func TestCalendarHTTPFlow(t *testing.T) {
	router, _ := authRouter(t, false)
	cookie, userID := profileAccount(t, router, "calendar@example.com")
	enableTestCalendar(t, router, cookie)
	public := fmt.Sprintf("/api/users/%d/calendar", userID)
	morning := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 2).Add(10 * time.Hour)
	at := func(minutes int) time.Time { return morning.Add(time.Duration(minutes) * time.Minute) }
	slot := func(start, end int) calendar.Slot { return calendar.Slot{StartAt: at(start), EndAt: at(end)} }
	checkViews := func(from, to time.Time, records []calendar.Availability, slots []calendar.Slot) {
		t.Helper()
		query := calendarQuery(from, to)
		visible := make([]map[string]time.Time, 0, len(slots))
		for _, s := range slots {
			visible = append(visible, map[string]time.Time{"start_at": s.StartAt, "end_at": s.EndAt})
		}
		own := profileRequest(router, "GET", ownCalendarPath+query, "", cookie, "")
		expectCalendarJSON(t, own, 200, map[string]any{"calendar": map[string]any{
			"from": from, "to": to, "availabilities": records, "date_overrides": []any{},
			"available_slots": visible, "available_minutes": calendar.TotalMinutes(slots), "events": []any{},
		}})
		guest := profileRequest(router, "GET", public+query, "", nil, "")
		expectCalendarJSON(t, guest, 200, map[string]any{"calendar": map[string]any{
			"user_id": userID, "from": from, "to": to, "available_slots": visible, "available_minutes": calendar.TotalMinutes(slots),
		}})
	}
	create := func(s calendar.Slot) calendar.Availability {
		t.Helper()
		return expectAvailability(t, profileRequest(router, "POST", availabilityPath, availabilityBody(s), cookie, ""), 201, s)
	}
	second := create(slot(15, 30))
	first := create(slot(0, 15))
	records := []calendar.Availability{first, second}
	checkViews(at(0), at(60), records, []calendar.Slot{slot(0, 30)})
	checkViews(at(7), at(22), records, []calendar.Slot{slot(7, 22)})
	checkViews(at(7), at(14), []calendar.Availability{first}, []calendar.Slot{slot(7, 14)})
	checkViews(at(7), at(11), []calendar.Availability{first}, nil)

	target := fmt.Sprintf("%s/%d", availabilityPath, second.ID)
	overlap := profileRequest(router, "PUT", target, availabilityBody(first.Slot), cookie, "")
	expectAuthError(t, overlap, 409, "availability_conflict")
	checkViews(at(0), at(60), records, []calendar.Slot{slot(0, 30)})
	move := slot(30, 45)
	updated := expectAvailability(t, profileRequest(router, "PUT", target, availabilityBody(move), cookie, ""), 200, move)
	if updated.ID != second.ID || updated.CreatedAt != second.CreatedAt {
		t.Fatalf("update changed record identity: %+v -> %+v", second, updated)
	}
	checkViews(at(0), at(60), []calendar.Availability{first, updated}, []calendar.Slot{first.Slot, move})
	for _, record := range []calendar.Availability{first, updated} {
		path := fmt.Sprintf("%s/%d", availabilityPath, record.ID)
		resp := profileRequest(router, "DELETE", path, "", cookie, "")
		if resp.Code != 204 || resp.Body.Len() != 0 {
			t.Fatalf("delete = %d %s", resp.Code, resp.Body.String())
		}
		if record.ID == first.ID {
			checkViews(at(0), at(60), []calendar.Availability{updated}, []calendar.Slot{move})
		}
	}
	checkViews(at(0), at(60), []calendar.Availability{}, nil)
}

func TestCalendarHTTPAccessAndPrivacy(t *testing.T) {
	router, db := authRouter(t, false)
	from := time.Now().UTC().Truncate(time.Hour).Add(48 * time.Hour)
	to := from.Add(time.Hour)
	query := calendarQuery(from, to)
	public := "/api/users/1/calendar" + query
	unknown := profileRequest(router, "GET", public, "", nil, "")
	expectCalendarJSON(t, unknown, 200, map[string]any{"calendar": map[string]any{
		"user_id": 1, "from": from, "to": to, "available_slots": []any{}, "available_minutes": 0,
	}})
	owner, id := profileAccount(t, router, "owner@example.com")
	other, otherID := profileAccount(t, router, "other@example.com")
	empty := profileRequest(router, "GET", public, "", owner, "")
	if id != 1 || empty.Code != 200 || empty.Body.String() != unknown.Body.String() {
		t.Fatalf("empty calendar changed after registration: %d %s", empty.Code, empty.Body.String())
	}
	enableTestCalendar(t, router, owner)
	enableTestCalendar(t, router, other)

	slot := calendar.Slot{StartAt: from, EndAt: to}
	body := availabilityBody(slot)
	record := expectAvailability(t, profileRequest(router, "POST", availabilityPath, body, owner, ""), 201, slot)
	expectAuthError(t, profileRequest(router, "POST", availabilityPath, body, owner, ""), 409, "availability_conflict")
	target := fmt.Sprintf("%s/%d", availabilityPath, record.ID)
	for _, method := range []string{"PUT", "DELETE"} {
		denied := profileRequest(router, method, target, body, other, "")
		missing := profileRequest(router, method, availabilityPath+"/999", body, other, "")
		expectAuthError(t, denied, 404, "availability_not_found")
		expectAuthError(t, missing, 404, "availability_not_found")
		if denied.Body.String() != missing.Body.String() {
			t.Fatalf("%s reveals ownership", method)
		}
	}
	writes := []struct{ method, path string }{{"POST", availabilityPath}, {"PUT", target}, {"DELETE", target}}
	for _, write := range writes {
		for _, cookie := range []*http.Cookie{nil, owner} {
			resp := profileRequest(router, write.method, write.path, body, cookie, "https://other.example")
			expectAuthError(t, resp, 403, "cross_origin_denied")
		}
	}

	visible := profileRequest(router, "GET", public, "", owner, "")
	expectCalendarJSON(t, visible, 200, map[string]any{"calendar": map[string]any{
		"user_id": id, "from": from, "to": to, "available_slots": []map[string]time.Time{{"start_at": from, "end_at": to}}, "available_minutes": 60,
	}})
	expectCookie(t, authRequest(router, "POST", "logout", "", owner, ""), 204, -1, false)
	if _, err := db.ExecContext(t.Context(), "UPDATE sessions SET expires_at = 0 WHERE user_id = ?", otherID); err != nil {
		t.Fatal(err)
	}
	for _, cookie := range []*http.Cookie{nil, owner, other} {
		expectAuthError(t, profileRequest(router, "GET", ownCalendarPath+query, "", cookie, ""), 401, "unauthorized")
		for _, write := range writes {
			expectAuthError(t, profileRequest(router, write.method, write.path, body, cookie, ""), 401, "unauthorized")
		}
		guest := profileRequest(router, "GET", public, "", cookie, "")
		if guest.Code != 200 || guest.Body.String() != visible.Body.String() || guest.Header().Get("Set-Cookie") != "" {
			t.Fatalf("public calendar depends on session: %d %s", guest.Code, guest.Body.String())
		}
	}
	for _, route := range []struct{ method, path string }{{"POST", ownCalendarPath}, {"PUT", public}, {"GET", availabilityPath}, {"GET", target}} {
		expectAuthError(t, profileRequest(router, route.method, route.path, "", nil, ""), 405, "method_not_allowed")
	}
}

func TestCalendarHTTPInputs(t *testing.T) {
	router, _ := authRouter(t, false)
	cookie, _ := profileAccount(t, router, "inputs@example.com")
	enableTestCalendar(t, router, cookie)
	const start = "2026-11-25T10:00:00Z"
	const end = "2026-11-25T10:15:00Z"
	const valid = `{"start_at":"` + start + `","end_at":"` + end + `"}`
	const query = "from=" + start + "&to=" + end
	for _, body := range []string{
		"", "null", "[]", "{}", `{"start_at":null,"end_at":"` + end + `"}`, `{"start_at":"` + start + `"}`,
		`{"end_at":"` + end + `"}`, `{"start_at":"` + start + `","end_at":true}`,
		valid[:len(valid)-1] + `,"end_at":null}`, valid[:len(valid)-1] + `,"user_id":2}`,
		valid[:len(valid)-1] + `,"repeat":null}`, valid[:len(valid)-1] + `,"repeat":""}`, valid[:len(valid)-1] + `,"repeat":true}`,
		valid + "{}", valid + "!", `{"start_at":"` + "\xff" + `",` + valid[1:],
	} {
		expectAuthError(t, profileRequest(router, "POST", availabilityPath, body, cookie, ""), 400, "invalid_request")
	}
	for _, invalid := range []string{
		"2026-11-25T10:11:00Z", "2026-11-25T10:10:01Z", "2026-11-25T10:00:01Z",
		"2026-11-25T10:00:00.000000001Z", "2026-11-25T10:00:00.0000000000Z",
		"2026-11-25T10:00:00+24:00", "2026-11-25T10:00:00+00:60", "2026-11-25T10:00:00,000Z",
		"2026-11-25T1:00:00Z", "2026-02-30T10:00:00Z", "2026-11-25T10:00:00",
		"2026-10-01T10:00:00Z", end,
	} {
		body := strings.Replace(valid, start, invalid, 1)
		expectAuthError(t, profileRequest(router, "POST", availabilityPath, body, cookie, ""), 400, "invalid_request")
	}
	for _, invalid := range []string{
		"", "from=" + start, "from=&to=" + end, query + "&extra=1", query + "&from=" + start, query + "&to=" + end,
		"from=%ZZ&to=" + end, "from=" + start + ";to=" + end, "from=" + end + "&to=" + start,
		"from=" + start + "&to=2027-01-26T10:00:00.000000001Z", "from=" + start + "&to=2026-11-25T11:00:00.0000000000Z",
		"from=" + start + "&to=2026-11-25T18:15:00+08:00",
	} {
		for _, path := range []string{ownCalendarPath, "/api/users/1/calendar"} {
			expectAuthError(t, profileRequest(router, "GET", path+"?"+invalid, "", cookie, ""), 400, "invalid_request")
		}
	}
	for _, id := range []string{"abc", "+1", "-1", "0", "1.0", "9223372036854775808"} {
		expectAuthError(t, profileRequest(router, "GET", "/api/users/"+id+"/calendar?"+query, "", nil, ""), 400, "invalid_request")
		for _, method := range []string{"PUT", "DELETE"} {
			expectAuthError(t, profileRequest(router, method, availabilityPath+"/"+id, valid, cookie, ""), 400, "invalid_request")
		}
	}

	normalized := time.Date(2000, 11, 25, 10, 0, 0, 0, time.UTC)
	slot := calendar.Slot{StartAt: normalized, EndAt: normalized.Add(15 * time.Minute)}
	body := `{"start_at":"2000-11-25T09:45:00Z","START_AT":"2000-11-25T10:01:00+00:01","end_at":"2000-11-25T15:45:00.000000000+05:30"}`
	record := expectAvailability(t, profileRequest(router, "POST", availabilityPath, body, cookie, ""), 201, slot)
	path := ownCalendarPath + "?from=2000-11-25T18:00:00.000000001%2B08:00&to=2000-11-25T18:15:00%2B08:00"
	expectCalendarJSON(t, profileRequest(router, "GET", path, "", cookie, ""), 200, map[string]any{"calendar": map[string]any{
		"from": normalized.Add(time.Nanosecond), "to": slot.EndAt, "availabilities": []calendar.Availability{record}, "date_overrides": []any{},
		"available_slots": []any{}, "available_minutes": 0, "events": []any{},
	}})
}

func TestCalendarHTTPDatabaseFailures(t *testing.T) {
	router, db := authRouter(t, false)
	cookie, _ := profileAccount(t, router, "failure@example.com")
	enableTestCalendar(t, router, cookie)
	from := time.Now().UTC().Truncate(time.Hour).Add(48 * time.Hour)
	slot := calendar.Slot{StartAt: from, EndAt: from.Add(time.Hour)}
	body := availabilityBody(slot)
	record := expectAvailability(t, profileRequest(router, "POST", availabilityPath, body, cookie, ""), 201, slot)
	db.SetMaxOpenConns(2)
	lock, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(t.Context(), "DELETE FROM calendar_availabilities WHERE id = ?", record.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "PRAGMA busy_timeout = 20"); err != nil {
		t.Fatal(err)
	}
	failed := profileRequest(router, "POST", availabilityPath, body, cookie, "")
	expectAuthError(t, failed, 500, "internal_error")
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	expectAuthError(t, profileRequest(router, "POST", availabilityPath, body, cookie, ""), 409, "availability_conflict")

	if _, err := db.ExecContext(t.Context(), "DROP TABLE calendar_availabilities"); err != nil {
		t.Fatal(err)
	}
	query := calendarQuery(slot.StartAt, slot.EndAt)
	for _, path := range []string{ownCalendarPath + query, "/api/users/1/calendar" + query} {
		resp := profileRequest(router, "GET", path, "", cookie, "")
		expectAuthError(t, resp, 500, "internal_error")
		if strings.Contains(resp.Body.String(), "calendar_availabilities") {
			t.Fatalf("database detail in response: %s", resp.Body.String())
		}
	}
}
