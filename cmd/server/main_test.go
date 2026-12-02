package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sqlite"
)

func requestConsolePage(t *testing.T, db *sql.DB, enabled bool) *httptest.ResponseRecorder {
	t.Helper()
	h, err := newHandler(t.Context(), db, false, enabled)
	if err != nil {
		t.Fatal(err)
	}
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/api-console", nil))
	return page
}

func TestAPIConsoleRouteIsOptIn(t *testing.T) {
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "normal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	resp := requestConsolePage(t, db, false)
	var body map[string]string
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if resp.Code != http.StatusNotFound || len(body) != 2 || body["code"] != "not_found" || body["message"] == "" {
		t.Fatalf("unexpected response: %d %v", resp.Code, body)
	}
	if resp.Header().Get("Set-Cookie") != "" {
		t.Fatal("error response changed the cookie")
	}
	err = sqlite.WithMemory(ctx, func(db *sql.DB) error {
		resp := requestConsolePage(t, db, true)
		if resp.Code != http.StatusOK || !strings.HasPrefix(resp.Header().Get("Content-Type"), "text/html") || resp.Body.Len() == 0 {
			t.Fatalf("API Console response: status %d, type %q, length %d", resp.Code, resp.Header().Get("Content-Type"), resp.Body.Len())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCleanStartupPreservesOnlyUserData(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "local.db")
	for wantUsers := range 2 {
		db, err := sqlite.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		page := requestConsolePage(t, db, false)
		var users int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM users").Scan(&users); err != nil {
			t.Fatal(err)
		}
		if users != wantUsers || page.Code != http.StatusNotFound {
			t.Fatalf("clean startup: users=%d API Console status=%d", users, page.Code)
		}
		if wantUsers == 0 {
			input := auth.Registration{
				Credentials: auth.Credentials{Email: "local@example.test", Password: "local-session"},
				Identity:    profile.Identity{Handle: "LOCAL", Nickname: "小明", Avatar: "https://example.test/avatar.png", Gender: "male", City: "北京"},
			}
			if _, err := auth.NewService(db).Register(ctx, input); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAPIConsoleRejectsDatabaseFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "explicit.db")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := run(ctx, "127.0.0.1:0", path, false, true)
	if err == nil || !strings.Contains(err.Error(), "-db") {
		t.Fatalf("unexpected startup result %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("explicit database path was accessed: %v", err)
	}
}
