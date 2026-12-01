package httpapi

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sqlite"
)

const signInBody = `{"email":" User@Example.com ","password":"a test passphrase"}`

func authRouter(t *testing.T, secure bool) (http.Handler, *sql.DB) {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	calendars := calendar.NewService(db)
	return NewRouter(db, auth.NewService(db), profile.NewService(db), calendars, booking.NewService(db, calendars), buyrequest.NewService(db, calendars), secure), db
}

func authRequest(router http.Handler, method, endpoint, body string, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/auth/"+endpoint, strings.NewReader(body))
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

func expectCookie(t *testing.T, resp *httptest.ResponseRecorder, status, maxAge int, secure bool) *http.Cookie {
	t.Helper()
	if resp.Code != status {
		t.Fatalf("status = %d, body = %s", resp.Code, resp.Body.String())
	}
	cookies := resp.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookie count = %d", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != "session_id" || cookie.Path != "/" || cookie.Domain != "" || cookie.MaxAge != maxAge ||
		!cookie.HttpOnly || cookie.Secure != secure || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatal("unexpected cookie attributes")
	}
	if maxAge < 0 {
		if cookie.Value != "" || !strings.Contains(resp.Header().Get("Set-Cookie"), "Max-Age=0") || resp.Body.Len() != 0 {
			t.Fatal("logout must expire the cookie and return an empty body")
		}
	} else if cookie.Value == "" {
		t.Fatal("missing session token")
	}
	return cookie
}

func expectAuthError(t *testing.T, resp *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if resp.Code != status || len(body) != 2 || body["code"] != code || body["message"] == "" {
		t.Fatalf("unexpected response: %d %v", resp.Code, body)
	}
	if resp.Header().Get("Set-Cookie") != "" {
		t.Fatal("error response changed the cookie")
	}
}

func TestAuthFlow(t *testing.T) {
	router, _ := authRouter(t, false)
	registered := authRequest(router, "POST", "register", signInBody, nil, "")
	first := expectCookie(t, registered, 201, 2592000, false)
	var body struct {
		User auth.User `json:"user"`
	}
	decoder := json.NewDecoder(bytes.NewReader(registered.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.User.ID <= 0 || body.User.Email != "user@example.com" || body.User.CreatedAt.IsZero() || body.User.CreatedAt.Location() != time.UTC {
		t.Fatalf("unexpected user: %+v", body.User)
	}
	login := authRequest(router, "POST", "login", signInBody, nil, "")
	second := expectCookie(t, login, 200, 2592000, false)
	if first.Value == second.Value {
		t.Fatal("login reused the first session")
	}
	me := authRequest(router, "GET", "me", "", first, "")
	if me.Code != 200 || me.Body.String() != registered.Body.String() || me.Body.String() != login.Body.String() {
		t.Fatalf("unexpected current user: %d %s", me.Code, me.Body.String())
	}
	for _, cookie := range []*http.Cookie{first, first, nil} {
		expectCookie(t, authRequest(router, "POST", "logout", "", cookie, ""), 204, -1, false)
	}
	for _, cookie := range []*http.Cookie{first, nil, {Name: "session_id", Value: "unknown"}} {
		expectAuthError(t, authRequest(router, "GET", "me", "", cookie, ""), 401, "unauthorized")
	}
	if other := authRequest(router, "GET", "me", "", second, ""); other.Code != 200 {
		t.Fatalf("other device: status = %d", other.Code)
	}
}

func TestAuthInputErrors(t *testing.T) {
	router, _ := authRouter(t, false)
	expectCookie(t, authRequest(router, "POST", "register", signInBody, nil, ""), 201, 2592000, false)
	for _, body := range []string{
		"", "{", signInBody + "{}", `{"email":"a@example.com"}`,
		`{"email":true,"password":"a test passphrase"}`,
		`{"email":"a@example.com","password":""}`,
		`{"email":"bad","password":"a test passphrase"}`,
		strings.Replace(signInBody, "a test passphrase", strings.Repeat("a", 73), 1),
	} {
		for _, endpoint := range []string{"login", "register"} {
			expectAuthError(t, authRequest(router, "POST", endpoint, body, nil, ""), 400, "invalid_request")
		}
	}
	short := strings.Replace(signInBody, "a test passphrase", "short", 1)
	expectAuthError(t, authRequest(router, "POST", "register", short, nil, ""), 400, "invalid_request")
	wrong := authRequest(router, "POST", "login", short, nil, "")
	unknown := authRequest(router, "POST", "login", strings.Replace(signInBody, "User@", "other@", 1), nil, "")
	expectAuthError(t, wrong, 401, "invalid_credentials")
	expectAuthError(t, unknown, 401, "invalid_credentials")
	if wrong.Body.String() != unknown.Body.String() {
		t.Fatal("login failure messages differ")
	}
}

func expectRowCounts(t *testing.T, db *sql.DB, wantUsers, wantSessions int) {
	t.Helper()
	var users, sessions int
	err := db.QueryRow("SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM sessions)").Scan(&users, &sessions)
	if err != nil || users != wantUsers || sessions != wantSessions {
		t.Fatalf("users = %d, sessions = %d, error = %v", users, sessions, err)
	}
}

func TestConcurrentRegistration(t *testing.T) {
	router, db := authRouter(t, false)
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, body := range []string{signInBody, strings.Replace(signInBody, " User@Example.com ", "user@example.com", 1)} {
		go func() {
			<-start
			responses <- authRequest(router, "POST", "register", body, nil, "")
		}()
	}
	close(start)
	first, second := <-responses, <-responses
	if first.Code == 409 {
		first, second = second, first
	}
	expectCookie(t, first, 201, 2592000, false)
	expectAuthError(t, second, 409, "email_taken")
	expectRowCounts(t, db, 1, 1)
}

func TestRegistrationRollback(t *testing.T) {
	router, db := authRouter(t, false)
	if _, err := db.Exec(`CREATE TRIGGER fail_session BEFORE INSERT ON sessions BEGIN SELECT RAISE(ABORT, 'session failure'); END`); err != nil {
		t.Fatal(err)
	}
	resp := authRequest(router, "POST", "register", signInBody, nil, "")
	expectAuthError(t, resp, 500, "internal_error")
	expectRowCounts(t, db, 0, 0)
}

func TestLogoutFailureAndExpiry(t *testing.T) {
	router, db := authRouter(t, true)
	cookie := expectCookie(t, authRequest(router, "POST", "register", signInBody, nil, ""), 201, 2592000, true)
	if _, err := db.Exec(`CREATE TRIGGER fail_logout BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'delete failure'); END`); err != nil {
		t.Fatal(err)
	}
	expectAuthError(t, authRequest(router, "POST", "logout", "", cookie, ""), 500, "internal_error")
	expectRowCounts(t, db, 1, 1)
	if _, err := db.Exec("DROP TRIGGER fail_logout"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE sessions SET expires_at = 0"); err != nil {
		t.Fatal(err)
	}
	expectAuthError(t, authRequest(router, "GET", "me", "", cookie, ""), 401, "unauthorized")
	expectCookie(t, authRequest(router, "POST", "logout", "", cookie, ""), 204, -1, true)
	expectRowCounts(t, db, 1, 0)
}

func TestCrossOriginAuthWrites(t *testing.T) {
	router, db := authRouter(t, false)
	cookie := expectCookie(t, authRequest(router, "POST", "register", signInBody, nil, ""), 201, 2592000, false)
	for _, endpoint := range []string{"register", "login", "logout"} {
		resp := authRequest(router, "POST", endpoint, signInBody, cookie, "https://other.example")
		expectAuthError(t, resp, 403, "cross_origin_denied")
	}
	expectRowCounts(t, db, 1, 1)
	if resp := authRequest(router, "GET", "me", "", cookie, ""); resp.Code != 200 {
		t.Fatalf("session after denied logout: status = %d", resp.Code)
	}
}
