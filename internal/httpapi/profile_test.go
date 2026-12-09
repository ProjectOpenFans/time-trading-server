package httpapi

import (
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/profile"
)

const ownProfilePath = "/api/profile"
const firstProfileBody = `{"handle":"MING","nickname":"小明","city":"上海","gender":"male"}`
const secondProfileBody = `{"handle":"MING","nickname":"小红","city":"北京","gender":"female"}`

func profileRequest(router http.Handler, method, path, body string, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	return resp
}

func profileAccount(t *testing.T, router http.Handler, email string) (*http.Cookie, int64) {
	t.Helper()
	return profileAccountWithHandle(t, router, email, fmt.Sprintf("U%08X", crc32.ChecksumIEEE([]byte(email))))
}

func profileAccountWithHandle(t *testing.T, router http.Handler, email, handle string) (*http.Cookie, int64) {
	t.Helper()
	resp := authRequest(router, "POST", "register", registrationBody(email, handle), nil, "")
	cookie := expectCookie(t, resp, 201, 2592000, false)
	var account struct {
		User auth.User `json:"user"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &account); err != nil {
		t.Fatal(err)
	}
	return cookie, account.User.ID
}

func expectProfile(t *testing.T, resp *httptest.ResponseRecorder, status int) profile.Profile {
	t.Helper()
	if resp.Code != status {
		t.Fatalf("status = %d, want %d, body = %s", resp.Code, status, resp.Body.String())
	}
	var wire map[string]map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	fields := wire["profile"]
	expected := []string{"user_id", "handle", "nickname", "bio", "city", "gender", "avatar", "tags", "attachments", "has_listed", "created_at", "updated_at"}
	if _, ok := fields["avatar_file_id"]; ok {
		expected = append(expected, "avatar_file_id")
	}
	if string(fields["has_listed"]) == "true" {
		expected = append(expected, "expected_hourly_rate_cents")
	}
	if len(wire) != 1 || len(fields) != len(expected) {
		t.Fatalf("unexpected profile response: %s", resp.Body.String())
	}
	for _, key := range expected {
		if _, ok := fields[key]; !ok {
			t.Fatalf("profile missing %q", key)
		}
	}
	var body struct {
		Profile profile.Profile `json:"profile"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	p := body.Profile
	if p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() || p.CreatedAt.Location() != time.UTC || p.UpdatedAt.Location() != time.UTC {
		t.Fatalf("unexpected timestamps: %+v", p)
	}
	return p
}

func TestProfileFlowAndOwnership(t *testing.T) {
	router, _ := authRouter(t, false)
	alice, aliceID := profileAccountWithHandle(t, router, "alice@example.com", "MING")
	bob, bobID := profileAccountWithHandle(t, router, "bob@example.com", "BOB")
	publicPath := fmt.Sprintf("/api/users/%d/profile", aliceID)
	registered := expectProfile(t, profileRequest(router, "GET", ownProfilePath, "", alice, ""), 200)
	if registered.UserID != aliceID || registered.Handle != "MING" || registered.Nickname != "小明" || registered.HasListed || registered.Bio != "" || registered.Tags == nil || len(registered.Tags) != 0 {
		t.Fatalf("registered profile: %+v", registered)
	}
	if got := expectProfile(t, profileRequest(router, "GET", publicPath, "", nil, ""), 200); !reflect.DeepEqual(got, registered) {
		t.Fatalf("public profile after registration: %+v", got)
	}
	expectAuthError(t, profileRequest(router, "GET", "/api/users/9223372036854775807/profile", "", nil, ""), 404, "profile_not_found")
	input := sampleListingRequest()
	input.Bio = "周末写 Go"
	listing := createTestListing(t, router, alice, input)
	first := expectProfile(t, profileRequest(router, "PUT", ownProfilePath, firstProfileBody, alice, ""), 200)
	bobBody := strings.Replace(firstProfileBody, `"MING"`, `"BOB"`, 1)
	other := expectProfile(t, profileRequest(router, "PUT", ownProfilePath, bobBody, bob, ""), 200)
	if first.UserID != aliceID || other.UserID != bobID || !first.HasListed || other.HasListed ||
		!reflect.DeepEqual(first.ListingFields, listing.ListingFields) || first.CreatedAt != registered.CreatedAt {
		t.Fatalf("updated profiles: %+v, %+v", first, other)
	}
	for _, resp := range []*httptest.ResponseRecorder{
		profileRequest(router, "GET", ownProfilePath, "", alice, ""),
		profileRequest(router, "GET", publicPath, "", nil, ""),
	} {
		if got := expectProfile(t, resp, 200); !reflect.DeepEqual(got, first) {
			t.Fatalf("read = %+v, want %+v", got, first)
		}
	}
	body := secondProfileBody
	forged := strings.Replace(body, "{", fmt.Sprintf(`{"user_id":%d,`, bobID), 1)
	expectAuthError(t, profileRequest(router, "PUT", ownProfilePath, forged, alice, ""), 400, "invalid_request")
	updated := expectProfile(t, profileRequest(router, "PUT", ownProfilePath, body, alice, ""), 200)
	var want profile.Identity
	if err := json.Unmarshal([]byte(body), &want); err != nil {
		t.Fatal(err)
	}
	if updated.UserID != aliceID || updated.CreatedAt != first.CreatedAt || updated.Identity != want ||
		!reflect.DeepEqual(updated.ListingFields, listing.ListingFields) {
		t.Fatalf("updated = %+v, want input %+v", updated, want)
	}
	if got := expectProfile(t, profileRequest(router, "GET", publicPath, "", bob, ""), 200); !reflect.DeepEqual(got, updated) {
		t.Fatalf("public read after update = %+v", got)
	}
	if got := expectProfile(t, profileRequest(router, "GET", ownProfilePath, "", bob, ""), 200); !reflect.DeepEqual(got, other) {
		t.Fatalf("other account after update = %+v", got)
	}
}

func TestListingTagLimits(t *testing.T) {
	router, _ := authRouter(t, false)
	cookie, _ := profileAccountWithHandle(t, router, "test@example.com", "MING")
	tags := make([]string, 21)
	for i := range tags {
		tags[i] = strconv.Itoa(21 - i)
	}
	input := sampleListingRequest()
	input.Tags = tags[:1]
	first := createTestListing(t, router, cookie, input)
	if !reflect.DeepEqual(first.Tags, tags[:1]) {
		t.Fatalf("first tags = %v", first.Tags)
	}
	changeTags := func(values []string) *httptest.ResponseRecorder {
		return profileRequest(router, "PATCH", listingPath, listingJSON(t, map[string][]string{"tags": values})+" \n", cookie, "")
	}
	saved := expectListing(t, changeTags(tags[:20]), 200)
	if saved.Bio != "" || !reflect.DeepEqual(saved.Tags, tags[:20]) {
		t.Fatalf("expected empty bio and twenty ordered tags, got %+v", saved)
	}
	for _, invalid := range [][]string{nil, {}, tags, {"Go", " Go "}, {" "}, {"Go\r"}, {strings.Repeat("字", 21)}} {
		expectAuthError(t, changeTags(invalid), 400, "invalid_listing_tags")
	}
	if got := expectListing(t, profileRequest(router, "GET", listingPath, "", cookie, ""), 200); !reflect.DeepEqual(got, saved) {
		t.Fatalf("stored after invalid update = %+v, want %+v", got, saved)
	}
}

func TestProfileInputErrors(t *testing.T) {
	router, _ := authRouter(t, false)
	cookie, _ := profileAccountWithHandle(t, router, "test@example.com", "MING")
	saved := expectProfile(t, profileRequest(router, "PUT", ownProfilePath, firstProfileBody, cookie, ""), 200)
	for _, body := range []string{
		"", "{", "null", "[]", firstProfileBody + "{}", firstProfileBody + "x",
		strings.Replace(firstProfileBody, "{", `{"extra":true,`, 1),
		strings.Replace(firstProfileBody, "{", `{"updated_at":"today",`, 1),
		strings.Replace(firstProfileBody, "{", `{"created_at":0,`, 1),
		strings.Replace(firstProfileBody, "小明", "\xff", 1),
		strings.Replace(firstProfileBody, "小明", `小明\n`, 1),
		strings.Replace(firstProfileBody, "}", `,"avatar_file_id":"unknown-avatar"}`, 1),
		strings.Replace(firstProfileBody, "{", `{"tags":["摄影"],`, 1),
		strings.Replace(firstProfileBody, "{", `{"bio":"周末写 Go",`, 1),
		strings.Replace(firstProfileBody, "{", `{"expected_hourly_rate_cents":20000,`, 1),
	} {
		expectAuthError(t, profileRequest(router, "PUT", ownProfilePath, body, cookie, ""), 400, "invalid_request")
	}
	if got := expectProfile(t, profileRequest(router, "GET", ownProfilePath, "", cookie, ""), 200); !reflect.DeepEqual(got, saved) {
		t.Fatalf("stored after invalid update = %+v, want %+v", got, saved)
	}
	for _, id := range []string{"abc", "+1", "0", "-1", "9223372036854775808", "1.0"} {
		expectAuthError(t, profileRequest(router, "GET", "/api/users/"+id+"/profile", "", nil, ""), 400, "invalid_request")
	}
}

func TestProfileAccessAndFailures(t *testing.T) {
	router, db := authRouter(t, false)
	cookie, id := profileAccountWithHandle(t, router, "test@example.com", "MING")
	saved := expectProfile(t, profileRequest(router, "PUT", ownProfilePath, firstProfileBody, cookie, ""), 200)
	for _, session := range []*http.Cookie{nil, cookie} {
		resp := profileRequest(router, "PUT", ownProfilePath, secondProfileBody, session, "https://other.example")
		expectAuthError(t, resp, 403, "cross_origin_denied")
	}
	expectAuthError(t, profileRequest(router, "DELETE", ownProfilePath, "", cookie, ""), 405, "method_not_allowed")
	if _, err := db.Exec(`CREATE TRIGGER reject_update BEFORE UPDATE ON profiles BEGIN SELECT RAISE(ABORT, 'private details'); END`); err != nil {
		t.Fatal(err)
	}
	failed := profileRequest(router, "PUT", ownProfilePath, secondProfileBody, cookie, "")
	expectAuthError(t, failed, 500, "internal_error")
	if strings.Contains(failed.Body.String(), "private details") {
		t.Fatal("database error in response")
	}
	expectCookie(t, authRequest(router, "POST", "logout", "", cookie, ""), 204, -1, false)
	login := authRequest(router, "POST", "login", strings.Replace(signInBody, "User@Example.com", "test@example.com", 1), nil, "")
	expired := expectCookie(t, login, 200, 2592000, false)
	if _, err := db.Exec("UPDATE sessions SET expires_at = 0 WHERE user_id = ?", id); err != nil {
		t.Fatal(err)
	}
	for _, session := range []*http.Cookie{nil, {Name: sessionCookie, Value: "invalid"}, cookie, expired} {
		for _, method := range []string{"GET", "PUT"} {
			expectAuthError(t, profileRequest(router, method, ownProfilePath, "", session, ""), 401, "unauthorized")
		}
	}
	public := profileRequest(router, "GET", fmt.Sprintf("/api/users/%d/profile", id), "", nil, "")
	if got := expectProfile(t, public, 200); !reflect.DeepEqual(got, saved) {
		t.Fatalf("after rejected writes = %+v, want %+v", got, saved)
	}
}

func TestConcurrentProfileUpdates(t *testing.T) {
	router, _ := authRouter(t, false)
	cookie, _ := profileAccountWithHandle(t, router, "test@example.com", "MING")
	start := make(chan struct{})
	type submission struct {
		body string
		resp *httptest.ResponseRecorder
	}
	results := make(chan submission, 2)
	for _, body := range []string{firstProfileBody, secondProfileBody} {
		go func() {
			<-start
			results <- submission{body, profileRequest(router, "PUT", ownProfilePath, body, cookie, "")}
		}()
	}
	close(start)
	var saved [2]profile.Profile
	for i := range saved {
		result := <-results
		saved[i] = expectProfile(t, result.resp, 200)
		var want profile.Identity
		if err := json.Unmarshal([]byte(result.body), &want); err != nil {
			t.Fatal(err)
		}
		if saved[i].Identity != want {
			t.Fatalf("response = %+v, submitted %+v", saved[i].Identity, want)
		}
	}
	if got := expectProfile(t, profileRequest(router, "GET", ownProfilePath, "", cookie, ""), 200); !reflect.DeepEqual(got, saved[0]) && !reflect.DeepEqual(got, saved[1]) {
		t.Fatalf("final profile = %+v, want one of %+v", got, saved)
	}
}
