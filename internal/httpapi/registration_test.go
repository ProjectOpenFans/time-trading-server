package httpapi

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestRegistrationRequiresCompleteProfile(t *testing.T) {
	router, db := authRouter(t, false)
	send := func(t *testing.T, edit func(map[string]any)) *httptest.ResponseRecorder {
		t.Helper()
		var body map[string]any
		if err := json.Unmarshal([]byte(signUpBody), &body); err != nil {
			t.Fatal(err)
		}
		edit(body)
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return authRequest(router, "POST", "register", string(raw), nil, "")
	}
	for _, field := range []string{"email", "password", "handle", "nickname", "avatar", "gender", "city"} {
		t.Run("missing_"+field, func(t *testing.T) {
			expectAuthError(t, send(t, func(body map[string]any) { delete(body, field) }), 400, "invalid_request")
			expectRowCounts(t, db, 0, 0)
		})
	}
	for _, invalid := range []struct {
		field string
		value any
	}{
		{"handle", "123456"},
		{"handle", "AB_CD"},
		{"city", "广州"},
		{"avatar", "/avatar.png"},
		{"gender", ""},
		{"nickname", " "},
		{"tags", []string{"摄影"}},
	} {
		t.Run("invalid_"+invalid.field, func(t *testing.T) {
			expectAuthError(t, send(t, func(body map[string]any) { body[invalid.field] = invalid.value }), 400, "invalid_request")
			expectRowCounts(t, db, 0, 0)
		})
	}
	expectAuthError(t, authRequest(router, "POST", "login", signInBody, nil, ""), 401, "invalid_credentials")
	cookie := expectCookie(t, authRequest(router, "POST", "register", signUpBody, nil, ""), 201, 2592000, false)
	expectRowCounts(t, db, 1, 1)
	expectListingRows(t, db, [3]int{})
	saved := expectProfile(t, profileRequest(router, "PUT", ownProfilePath, secondProfileBody, cookie, ""), 200)
	if saved.HasListed || len(saved.Tags) != 0 || saved.ExpectedHourlyRateCents != nil || saved.Nickname != "小红" {
		t.Fatalf("saved profile before listing: %+v", saved)
	}
}

func TestConcurrentRegistrationClaimsHandle(t *testing.T) {
	router, db := authRouter(t, false)
	type result struct {
		email string
		resp  *httptest.ResponseRecorder
	}
	results := make(chan result, 2)
	start := make(chan struct{})
	for _, input := range []struct{ email, handle string }{{"first@example.com", "Tom7"}, {"second@example.com", "tOM7"}} {
		go func() {
			<-start
			results <- result{input.email, authRequest(router, "POST", "register", registrationBody(input.email, input.handle), nil, "")}
		}()
	}
	close(start)
	accepted, rejected := <-results, <-results
	if accepted.resp.Code == 409 {
		accepted, rejected = rejected, accepted
	}
	expectCookie(t, accepted.resp, 201, 2592000, false)
	expectAuthError(t, rejected.resp, 409, "handle_taken")
	expectRowCounts(t, db, 1, 1)
	expectCookie(t, authRequest(router, "POST", "register", registrationBody(rejected.email, "AVAILABLE"), nil, ""), 201, 2592000, false)
	expectRowCounts(t, db, 2, 2)
}

func TestRegistrationRollsBackWhenProfileWriteFails(t *testing.T) {
	router, db := authRouter(t, false)
	if _, err := db.Exec(`
		CREATE TRIGGER fail_profile BEFORE INSERT ON profiles BEGIN SELECT RAISE(ABORT, 'profile failure'); END
	`); err != nil {
		t.Fatal(err)
	}
	expectAuthError(t, authRequest(router, "POST", "register", signUpBody, nil, ""), 500, "internal_error")
	expectRowCounts(t, db, 0, 0)
	if _, err := db.Exec("DROP TRIGGER fail_profile"); err != nil {
		t.Fatal(err)
	}
	expectCookie(t, authRequest(router, "POST", "register", signUpBody, nil, ""), 201, 2592000, false)
	expectRowCounts(t, db, 1, 1)
}
