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
	empty := []map[string]any{}
	check("ming", empty)
	owner, id := profileAccountWithHandle(t, router, "ming@example.com", "MING")
	check("@MING", empty)
	check("@mi", empty)
	check("明", empty)
	input := sampleListingRequest()
	input.Bio = "周末写 Go"
	createTestListing(t, router, owner, input)
	result := []map[string]any{{
		"user_id": float64(id), "handle": "MING", "nickname": "小明", "avatar": "https://example.com/a.png",
		"bio": input.Bio, "has_listed": true, "expected_hourly_rate_cents": float64(*input.ExpectedHourlyRateCents),
	}}
	check("@MING", result)
	check("@mi", result)
	check("明", result)
	check("上海", empty)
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
