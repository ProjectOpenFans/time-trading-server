package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
)

func TestExpectedHourlyRate(t *testing.T) {
	router, _ := authRouter(t, false)
	cookie, id := profileAccountWithHandle(t, router, "rate@example.com", "MING")
	publicPath := fmt.Sprintf("/api/users/%d/profile", id)
	update := func(value string) *httptest.ResponseRecorder {
		return profileRequest(router, "PATCH", listingPath, `{"expected_hourly_rate_cents":`+value+"}", cookie, "")
	}
	type rateField struct {
		Rate json.RawMessage `json:"expected_hourly_rate_cents"`
	}
	checkDetail := func(resp *httptest.ResponseRecorder, status int, want string) {
		t.Helper()
		var body struct {
			Profile *rateField `json:"profile"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if resp.Code != status || body.Profile == nil || string(body.Profile.Rate) != want {
			t.Fatalf("want status %d and rate %q, got %d %s", status, want, resp.Code, resp.Body.String())
		}
	}
	checkReads := func(want string) {
		t.Helper()
		checkDetail(profileRequest(router, "GET", ownProfilePath, "", cookie, ""), 200, want)
		checkDetail(profileRequest(router, "GET", publicPath, "", nil, ""), 200, want)
		resp := profileRequest(router, "GET", usersPath, "", nil, "")
		var page struct {
			Items []rateField `json:"items"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if resp.Code != 200 || len(page.Items) != 1 || string(page.Items[0].Rate) != want {
			t.Fatalf("want listed rate %q, got %d %s", want, resp.Code, resp.Body.String())
		}
	}

	createTestListing(t, router, cookie, sampleListingRequest())
	checkReads("20000")
	if updated := expectListing(t, update("100"), 200); *updated.ExpectedHourlyRateCents != 100 {
		t.Fatal(updated)
	}
	for _, invalid := range []string{"0", "1", "199", "-1", "1.5", `"20000"`, "9223372036854775808", "null"} {
		expectAuthError(t, update(invalid), 400, "invalid_listing_expected_hourly_rate_cents")
	}
	checkReads("100")
	if updated := expectListing(t, update("25000"), 200); *updated.ExpectedHourlyRateCents != 25000 {
		t.Fatal(updated)
	}
	checkReads("25000")
	expectListing(t, profileRequest(router, "PATCH", listingPath, `{"bio":"更新简介"}`, cookie, ""), 200)
	checkReads("25000")
}

func TestListingRateAcceptsWholeYuanAboveOneMillion(t *testing.T) {
	router, _ := authRouter(t, false)
	cookie, id := profileAccountWithHandle(t, router, "limit@example.com", "MING")
	input := sampleListingRequest()
	input.ExpectedHourlyRateCents = new(int64(100_000_100))
	createTestListing(t, router, cookie, input)
	expectListing(t, profileRequest(router, "PATCH", listingPath, `{"expected_hourly_rate_cents":9223372036854775800}`, cookie, ""), 200)
	for _, rate := range []string{"100000001", "9223372036854775807"} {
		expectAuthError(t, profileRequest(router, "PATCH", listingPath, `{"expected_hourly_rate_cents":`+rate+"}", cookie, ""),
			400, "invalid_listing_expected_hourly_rate_cents")
	}
	resp := profileRequest(router, "GET", fmt.Sprintf("/api/users/%d/profile", id), "", nil, "")
	var body struct {
		Profile struct {
			Rate int64 `json:"expected_hourly_rate_cents"`
		} `json:"profile"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if resp.Code != 200 || body.Profile.Rate != 9_223_372_036_854_775_800 {
		t.Fatalf("after rejected updates: %d %s", resp.Code, resp.Body.String())
	}
}
