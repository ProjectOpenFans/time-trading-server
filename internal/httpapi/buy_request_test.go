package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
)

const buyRequestsPath = "/api/buy-requests"

func callBuyRequest(h http.Handler, method, suffix, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, buyRequestsPath+suffix, strings.NewReader(body))
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	return resp
}

func readBuyRequest(t *testing.T, resp *httptest.ResponseRecorder, status int) buyrequest.BuyRequest {
	t.Helper()
	var result struct {
		Request buyrequest.BuyRequest `json:"buy_request"`
	}
	if resp.Code != status || json.Unmarshal(resp.Body.Bytes(), &result) != nil || result.Request.ID == 0 {
		t.Fatalf("HTTP %d, body %s", resp.Code, resp.Body)
	}
	return result.Request
}

type buyRequestList struct {
	Items []buyrequest.BuyRequest `json:"items"`
	Next  *string                 `json:"next_cursor"`
}

func readBuyRequestList(t *testing.T, resp *httptest.ResponseRecorder) buyRequestList {
	t.Helper()
	var page buyRequestList
	if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &page) != nil || page.Items == nil {
		t.Fatalf("HTTP %d, body %s", resp.Code, resp.Body)
	}
	return page
}

func TestGuestBuyRequestLifecycleAndBrokerVisibility(t *testing.T) {
	h, db := authRouter(t, false)
	requests := buyrequest.NewService(db, calendar.NewService(db))
	created := callBuyRequest(h, "POST", "", "")
	draft := readBuyRequest(t, created, 201)
	cookies := created.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatal("missing guest cookie")
	}
	guest := cookies[0]
	if guest.Name == sessionCookie || guest.Value == "" || !guest.HttpOnly || guest.Secure || guest.SameSite != http.SameSiteLaxMode ||
		guest.Path != buyRequestsPath || draft.BuyerID != nil || draft.Status != "draft" || draft.PublishedAt != nil || draft.TimeWindows == nil {
		t.Fatal("unexpected guest ownership or cookie")
	}
	buyer, buyerID := profileAccount(t, h, "buy-request-buyer@example.com")
	other, otherID := profileAccount(t, h, "buy-request-other@example.com")
	path := fmt.Sprintf("/%d", draft.ID)
	expectAuthError(t, callBuyRequest(h, "POST", path+"/publish", "", guest), 401, "unauthorized")
	expectAuthError(t, callBuyRequest(h, "GET", path, "", buyer), 404, "buy_request_not_found")
	expectAuthError(t, callBuyRequest(h, "PATCH", path, "{}", other), 404, "buy_request_not_found")
	expectAuthError(t, callBuyRequest(h, "DELETE", path, "", other), 404, "buy_request_not_found")
	if _, err := requests.PublishedForBroker(t.Context(), buyerID, draft.ID); !errors.Is(err, buyrequest.ErrNotFound) {
		t.Fatal(err)
	}
	second := callBuyRequest(h, "POST", "", `{"title":"另一份草稿"}`, guest)
	otherDraft := readBuyRequest(t, second, 201)
	if len(second.Result().Cookies()) != 0 {
		t.Fatal("guest credential changed")
	}
	firstPage := readBuyRequestList(t, callBuyRequest(h, "GET", "?status=draft&limit=1", "", guest))
	if len(firstPage.Items) != 1 || firstPage.Items[0].ID != otherDraft.ID || firstPage.Next == nil {
		t.Fatal(firstPage)
	}
	nextPage := readBuyRequestList(t, callBuyRequest(h, "GET", "?status=draft&limit=1&cursor="+*firstPage.Next, "", guest))
	if len(nextPage.Items) != 1 || nextPage.Items[0].ID != draft.ID || nextPage.Next != nil {
		t.Fatal(nextPage)
	}

	start := time.Now().UTC().Truncate(time.Minute).Add(48 * time.Hour)
	body := fmt.Sprintf(`{"title":"请教开书店","details":"经营交流","private_notes":"只告诉经纪人","meeting_mode":"offline","expected_total_price_cents":50000,
		"time_windows":[{"start_at":%q,"end_at":%q}]}`, start.Format(time.RFC3339), start.Add(4*time.Hour).Format(time.RFC3339))
	edited := readBuyRequest(t, callBuyRequest(h, "PATCH", path, body, guest), 200)
	if edited.ExpectedTotalPriceCents == nil || *edited.ExpectedTotalPriceCents != 50000 || edited.DurationMinutes != nil || len(edited.TimeWindows) != 1 {
		t.Fatal(edited)
	}
	for _, patch := range []string{`{"duration_minutes":120}`, `{"expected_total_price_cents":50000}`} {
		edited = readBuyRequest(t, callBuyRequest(h, "PATCH", path, patch, guest), 200)
		if edited.ExpectedTotalPriceCents == nil || *edited.ExpectedTotalPriceCents != 50000 || edited.DurationMinutes == nil || *edited.DurationMinutes != 120 {
			t.Fatal(edited)
		}
	}
	expectAuthError(t, callBuyRequest(h, "POST", path+"/publish", "", buyer, guest), 400, "buy_request_invalid_location")
	readBuyRequest(t, callBuyRequest(h, "PATCH", path, `{"location":"  杭州西湖附近  "}`, buyer, guest), 200)
	published := readBuyRequest(t, callBuyRequest(h, "POST", path+"/publish", "", buyer, guest), 200)
	if published.ID != draft.ID || published.Status != "published" || published.PublishedAt == nil || *published.BuyerID != buyerID ||
		published.Location != "杭州西湖附近" || published.ExpectedTotalPriceCents == nil || *published.ExpectedTotalPriceCents != 50000 {
		t.Fatal(published)
	}
	repeated := readBuyRequest(t, callBuyRequest(h, "POST", path+"/publish", "{}", buyer), 200)
	if !reflect.DeepEqual(published, repeated) {
		t.Fatal(repeated)
	}
	readBuyRequest(t, callBuyRequest(h, "GET", path, "", buyer), 200)
	expectAuthError(t, callBuyRequest(h, "GET", path, "", guest), 404, "buy_request_not_found")
	expectAuthError(t, callBuyRequest(h, "GET", path, "", other), 404, "buy_request_not_found")
	expectAuthError(t, callBuyRequest(h, "PATCH", path, `{"private_notes":null}`, buyer), 409, "buy_request_published")
	material, err := requests.PublishedForBroker(t.Context(), buyerID, draft.ID)
	if err != nil || !reflect.DeepEqual(material, published) || material.PrivateNotes != "只告诉经纪人" {
		t.Fatal(material, err)
	}
	if _, err := requests.PublishedForBroker(t.Context(), otherID, draft.ID); !errors.Is(err, buyrequest.ErrNotFound) {
		t.Fatal(err)
	}
	guestPage := readBuyRequestList(t, callBuyRequest(h, "GET", "", "", guest))
	if len(guestPage.Items) != 1 || guestPage.Items[0].ID != otherDraft.ID {
		t.Fatal(guestPage)
	}
	ownerPage := readBuyRequestList(t, callBuyRequest(h, "GET", "?status=published", "", buyer))
	if len(ownerPage.Items) != 1 || !reflect.DeepEqual(ownerPage.Items[0], published) {
		t.Fatal(ownerPage)
	}
	expectAuthError(t, callBuyRequest(h, "DELETE", path, "", buyer), 409, "buy_request_published")
	if resp := callBuyRequest(h, "DELETE", fmt.Sprintf("/%d", otherDraft.ID), "", guest); resp.Code != 204 {
		t.Fatal(resp.Body)
	}
	readBuyRequest(t, callBuyRequest(h, "GET", path, "", buyer), 200)
	if _, err := requests.PublishedForBroker(t.Context(), buyerID, draft.ID); err != nil {
		t.Fatal(err)
	}
	if items := readBuyRequestList(t, callBuyRequest(h, "GET", "", "", buyer, guest)).Items; len(items) != 1 || items[0].ID != draft.ID {
		t.Fatal(items)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM buy_request_time_windows").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestBuyRequestClearOfflinePreferences(t *testing.T) {
	h, db := authRouter(t, false)
	buyer, buyerID := profileAccount(t, h, "flexible-request@example.com")
	service := buyrequest.NewService(db, calendar.NewService(db))
	for _, tc := range []struct{ name, modeJSON, wantMode string }{
		{"switch online", `"online"`, "online"}, {"clear meeting mode", `null`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := readBuyRequest(t, callBuyRequest(h, "POST", "", `{"title":"看看作品集","meeting_mode":"offline","location":"静安寺",
				"expected_total_price_cents":9223372036854775807,"duration_minutes":60,"private_notes":"想先听听建议",
				"time_windows":[{"start_at":"2020-01-01T09:00:00Z","end_at":"2020-01-01T10:00:00Z"}]}`, buyer), 201)
			if draft.Location != "静安寺" || draft.ExpectedTotalPriceCents == nil || *draft.ExpectedTotalPriceCents != math.MaxInt64 {
				t.Fatal(draft)
			}
			path := fmt.Sprintf("/%d", draft.ID)
			patch := fmt.Sprintf(`{"meeting_mode":%s,"expected_total_price_cents":null,"duration_minutes":null,"time_windows":[]}`, tc.modeJSON)
			edited := readBuyRequest(t, callBuyRequest(h, "PATCH", path, patch, buyer), 200)
			if edited.MeetingMode != tc.wantMode || edited.Location != "" || edited.DurationMinutes != nil || edited.ExpectedTotalPriceCents != nil ||
				edited.TimeWindows == nil || len(edited.TimeWindows) != 0 {
				t.Fatal(edited)
			}
			expectAuthError(t, callBuyRequest(h, "POST", path+"/publish", "", buyer), 400, "buy_request_invalid_details")
			get := callBuyRequest(h, "GET", path, "", buyer)
			if got := readBuyRequest(t, get, 200); !reflect.DeepEqual(got, edited) {
				t.Fatal(got)
			}
			var envelope struct {
				Fields map[string]json.RawMessage `json:"buy_request"`
			}
			if err := json.Unmarshal(get.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"location", "location_note", "total_price_cents"} {
				if _, ok := envelope.Fields[key]; ok {
					t.Fatalf("unexpected field %s in %s", key, get.Body)
				}
			}
			if string(envelope.Fields["expected_total_price_cents"]) != "null" || string(envelope.Fields["duration_minutes"]) != "null" || string(envelope.Fields["time_windows"]) != "[]" {
				t.Fatal(get.Body)
			}
			material, err := service.PublishedForBroker(t.Context(), buyerID, draft.ID)
			if !errors.Is(err, buyrequest.ErrNotFound) || edited.PrivateNotes != "想先听听建议" {
				t.Fatal(material, err)
			}
		})
	}
}

func TestBuyRequestHTTPInputsAndCookies(t *testing.T) {
	h, _ := authRouter(t, true)
	for _, body := range []string{`null`, `{"buyer_id":9}`, `{"published_at":null}`, `{"id":1}`, `{"duration_minutes":1.5}`,
		`{"expected_total_price_cents":1.5}`, `{"expected_total_price_cents":9223372036854775808}`,
		`{"hourly_rate_cents":1.5}`, `{"total_price_cents":49999}`, `{"location_note":"西湖"}`, `{"location":123}`} {
		expectAuthError(t, callBuyRequest(h, "POST", "", body), 400, "invalid_request")
	}
	for _, field := range []struct{ body, code string }{
		{`{"attachments":[{"name":"a.pdf","url":"https://example.test/a.pdf"}]}`, "attachments"},
		{`{"attachments":[{"name":"a.pdf","url":"https://example.test/a.pdf","size_bytes":-1}]}`, "attachments"},
		{`{"attachments":[{"name":"","url":"https://example.test/a.pdf","size_bytes":0}]}`, "attachments"},
		{`{"attachments":[{"name":"a.pdf","url":"/a.pdf","size_bytes":1}]}`, "attachments"},
		{`{"attachments":[` + strings.TrimSuffix(strings.Repeat(`{"name":"a","url":"https://example.test/a","size_bytes":0},`, 10), ",") + `]}`, "attachments"},
		{`{"time_windows":[{"start_at":"2030-01-01T09:00:00Z"}]}`, "time_windows"},
		{`{"time_windows":[{"start_at":"2030-01-01T09:00:00+24:00","end_at":"2030-01-01T10:00:00Z"}]}`, "time_windows"},
		{`{"time_windows":[{"start_at":"2030-01-01T09:00:00Z","end_at":"2030-01-01T10:00:01Z"}]}`, "time_windows"},
		{`{"time_windows":[{"other":123}]}`, "time_windows"},
		{`{"meeting_mode":"both"}`, "meeting_mode"}, {`{"target_user_id":123456}`, "target_user_id"},
		{`{"duration_minutes":0}`, "duration_minutes"}, {`{"expected_total_price_cents":-1}`, "expected_total_price_cents"},
		{`{"expected_total_price_cents":0}`, "expected_total_price_cents"},
	} {
		expectAuthError(t, callBuyRequest(h, "POST", "", field.body), 400, "buy_request_invalid_"+field.code)
	}
	for _, query := range []string{"?status=closed", "?limit=0", "?cursor=unknown", "?status=draft&status=published", "?buyer_id=1"} {
		expectAuthError(t, callBuyRequest(h, "GET", query, ""), 400, "invalid_request")
	}
	expectAuthError(t, callBuyRequest(h, "POST", "", "{}", &http.Cookie{Name: sessionCookie, Value: "expired"}), 401, "unauthorized")
	fake := &http.Cookie{Name: guestDraftCookie, Value: "chosen-by-client"}
	resp := callBuyRequest(h, "POST", "", "{}", fake)
	r := readBuyRequest(t, resp, 201)
	guests := resp.Result().Cookies()
	if len(guests) != 1 || guests[0].Value == fake.Value || !guests[0].Secure {
		t.Fatal("invalid guest credential issuance")
	}
	expectAuthError(t, callBuyRequest(h, "GET", fmt.Sprintf("/%d", r.ID), "", fake), 404, "buy_request_not_found")
	req := httptest.NewRequest("POST", buyRequestsPath, strings.NewReader("{}"))
	req.Header.Set("Origin", "https://unrelated.example")
	blocked := httptest.NewRecorder()
	h.ServeHTTP(blocked, req)
	expectAuthError(t, blocked, 403, "cross_origin_denied")
}
