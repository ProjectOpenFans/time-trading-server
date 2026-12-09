package main

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"time-trading-server/internal/sqlite"
)

const retiredConsolePath = "/test-ui"

func TestAPIConsoleAssetsAreOptIn(t *testing.T) {
	err := sqlite.WithMemory(t.Context(), func(db *sql.DB) error {
		for _, enabled := range []bool{false, true} {
			router, err := newHandler(t.Context(), db, false, enabled, nil)
			if err != nil {
				return err
			}
			for path, media := range map[string]string{
				"/api-console/booking.js": "javascript",
				"/api-console/app.js":     "javascript",
				"/api-console/llm.js":     "javascript",
				"/api-console/theme.css":  "text/css",
				"/api-console/app.css":    "text/css",
			} {
				response := serverRequest(t.Context(), router, http.MethodGet, path, "", nil)
				if !enabled {
					if response.Code != http.StatusNotFound {
						t.Errorf("%s outside console mode: HTTP %d", path, response.Code)
					}
					continue
				}
				kind := response.Header().Get("Content-Type")
				if response.Code != http.StatusOK || !strings.Contains(kind, media) || response.Body.Len() == 0 {
					t.Errorf("%s in console mode: HTTP %d, MIME %q, %d bytes", path, response.Code, kind, response.Body.Len())
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRetiredConsoleRoutesReturnNotFound(t *testing.T) {
	withAPIConsoleSession(t, func(router http.Handler, cookie *http.Cookie) {
		for _, suffix := range []string{"", "/app.css", "/app.js", "/llm.js", "/theme.css"} {
			path := retiredConsolePath + suffix
			response := serverRequest(t.Context(), router, http.MethodGet, path, "", cookie)
			if response.Code != http.StatusNotFound {
				t.Errorf("GET %s: HTTP %d, want 404", path, response.Code)
			}
		}
		path := retiredConsolePath + "/llm/complete"
		response := serverRequest(t.Context(), router, http.MethodPost, path, textRequest, cookie)
		if response.Code != http.StatusNotFound {
			t.Errorf("POST %s: HTTP %d, want 404", path, response.Code)
		}
	})
}
