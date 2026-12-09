package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/sqlite"
)

const retiredAgentRunPath = retiredConsolePath + "/agent/run"
const supportFirst = `{"scene_id":"platform-support","message":"hi"}`

func serverRequest(ctx context.Context, h http.Handler, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp := httptest.NewRecorder()
	h.ServeHTTP(resp, req)
	return resp
}

func TestStartupLoadsAgentCatalogInBothModes(t *testing.T) {
	failure := errors.New("invalid embedded prompt")
	for _, apiConsole := range []bool{false, true} {
		count := 0
		h, err := newHandlerWithCatalog(t.Context(), nil, false, apiConsole, nil, func(reg *agent.Registry) (*agent.Catalog, error) {
			count++
			if reg == nil {
				t.Error("missing registry")
			}
			return nil, failure
		})
		if count != 1 || h != nil || !errors.Is(err, failure) {
			t.Fatalf("mode %v count %d err %v", apiConsole, count, err)
		}
	}
	t.Setenv("LLM_BASE_URL", ":invalid")
	err := sqlite.WithMemory(t.Context(), func(db *sql.DB) error {
		h, err := newHandler(t.Context(), db, false, false, nil)
		if err != nil {
			return err
		}
		requireLLMError(t, serverRequest(t.Context(), h, "POST", retiredAgentRunPath, supportFirst, nil), 404, "not_found")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRetiredAgentPageAndRoutes(t *testing.T) {
	withAPIConsoleSession(t, func(h http.Handler, buyer *http.Cookie) {
		page := serverRequest(t.Context(), h, "GET", "/api-console", "", nil)
		if page.Code != 200 || strings.Contains(page.Body.String(), retiredConsolePath) || strings.Contains(page.Body.String(), "/api-console/agent") || !strings.Contains(page.Body.String(), consoleLLMPath) {
			t.Fatal("unexpected API Console page", page.Code)
		}
		requireLLMError(t, serverRequest(t.Context(), h, "GET", retiredConsolePath+"/agent.js", "", nil), 404, "not_found")
		for _, cookie := range []*http.Cookie{buyer, nil} {
			requireLLMError(t, serverRequest(t.Context(), h, "POST", retiredAgentRunPath, supportFirst, cookie), 404, "not_found")
		}
		login := serverRequest(t.Context(), h, "POST", "/api/auth/login", `{"email":"newcomer@example.test","password":"time-trading-demo"}`, nil)
		if login.Code != 200 || len(login.Result().Cookies()) != 1 {
			t.Fatal(login.Body)
		}
		card := serverRequest(t.Context(), h, "GET", "/api/profile", "", login.Result().Cookies()[0])
		if card.Code != 200 || !strings.Contains(card.Body.String(), `"handle":"NEWCOMER"`) || !strings.Contains(card.Body.String(), `"tags":[]`) {
			t.Fatal(card.Body)
		}
	})
}
