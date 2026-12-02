package httpapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"testing"
)

const userSearchPath = "/api/users/search"

func TestPublicUserSearch(t *testing.T) {
	router, _ := authRouter(t, false)
	check := func(query string, items []map[string]any) {
		t.Helper()
		resp := profileRequest(router, http.MethodGet, userSearchPath+"?query="+url.QueryEscape(query), "", nil, "")
		var body map[string][]map[string]any
		if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if resp.Code != 200 || !reflect.DeepEqual(body, map[string][]map[string]any{"items": items}) {
			t.Fatalf("search %q: got %d %s, want items %v", query, resp.Code, resp.Body.String(), items)
		}
	}
	check("ming", []map[string]any{})
	owner, id := profileAccountWithHandle(t, router, "ming@example.com", "MING")
	result := []map[string]any{{
		"user_id": float64(id), "handle": "MING", "nickname": "小明",
		"bio": "", "avatar": "https://example.com/a.png", "has_listed": false,
	}}
	check("@mi", result)
	check("上海", []map[string]any{})
	input := sampleListingRequest()
	input.Bio = "周末写 Go"
	createTestListing(t, router, owner, input)
	result[0]["bio"] = "周末写 Go"
	result[0]["has_listed"] = true
	result[0]["expected_hourly_rate_cents"] = float64(20000)
	check("明", result)
}

func TestUserSearchQueryErrors(t *testing.T) {
	router, _ := authRouter(t, false)
	for _, query := range []string{"", "?query=", "?query=++", "?query=%40", "?query=%FF", "?query=%ZZ", "?query=a&query=b", "?query=a&limit=5"} {
		t.Run(query, func(t *testing.T) {
			resp := profileRequest(router, http.MethodGet, userSearchPath+query, "", nil, "")
			expectAuthError(t, resp, 400, "invalid_request")
		})
	}
}
