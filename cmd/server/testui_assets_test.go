package main

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"

	"time-trading-server/internal/sqlite"
)

func TestTestUIAssetsAreOptIn(t *testing.T) {
	err := sqlite.WithMemory(t.Context(), func(db *sql.DB) error {
		for _, enabled := range []bool{false, true} {
			router, err := newHandler(t.Context(), db, false, enabled)
			if err != nil {
				return err
			}
			for path, media := range map[string]string{
				"/test-ui/app.js":    "javascript",
				"/test-ui/llm.js":    "javascript",
				"/test-ui/theme.css": "text/css",
				"/test-ui/app.css":   "text/css",
			} {
				response := serverRequest(t.Context(), router, http.MethodGet, path, "", nil)
				if !enabled {
					if response.Code != http.StatusNotFound {
						t.Errorf("%s outside test mode: HTTP %d", path, response.Code)
					}
					continue
				}
				kind := response.Header().Get("Content-Type")
				if response.Code != http.StatusOK || !strings.Contains(kind, media) || response.Body.Len() == 0 {
					t.Errorf("%s in test mode: HTTP %d, MIME %q, %d bytes", path, response.Code, kind, response.Body.Len())
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
