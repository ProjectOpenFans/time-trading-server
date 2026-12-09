package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"time-trading-server/internal/sqlite"
)

const consoleLLMPath = "/api-console/llm/complete"
const textRequest = `{"messages":[{"role":"user","content":"hello"}]}`

func callLLMRoute(ctx context.Context, router http.Handler, body string, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, consoleLLMPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	return recorder
}

func requireLLMError(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != status || len(body) != 2 || body["code"] != code || body["message"] == "" {
		t.Fatalf("HTTP %d, body %s, want %d %s", response.Code, response.Body, status, code)
	}
}

func withAPIConsoleSession(t *testing.T, check func(http.Handler, *http.Cookie)) {
	t.Helper()
	err := sqlite.WithMemory(t.Context(), func(db *sql.DB) error {
		router, err := newHandler(t.Context(), db, false, true, nil)
		if err != nil {
			return err
		}
		resp := httptest.NewRecorder()
		login := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"email":"buyer@example.test","password":"time-trading-demo"}`))
		login.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(resp, login)
		cookies := resp.Result().Cookies()
		if resp.Code != http.StatusOK || len(cookies) != 1 {
			return fmt.Errorf("test account login failed: %d", resp.Code)
		}
		check(router, cookies[0])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestConsoleLLMAccessAndProvider(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		number := calls.Add(1)
		var body struct{ Model string }
		err := json.NewDecoder(r.Body).Decode(&body)
		if err != nil || body.Model != "test-flash" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer local-fixture-only" {
			t.Error("test-only client configuration did not reach provider")
		}
		if number == 1 {
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ready"},"finish_reason":"stop"}],"usage":{"total_tokens":5}}`)
			return
		}
		http.Error(w, "private upstream failure", http.StatusUnauthorized)
	}))
	defer provider.Close()
	t.Setenv("LLM_API_KEY", "local-fixture-only")
	t.Setenv("LLM_BASE_URL", provider.URL+"/v1")
	t.Setenv("LLM_MODEL", "test-flash")
	err := sqlite.WithMemory(t.Context(), func(db *sql.DB) error {
		router, err := newHandler(t.Context(), db, false, false, nil)
		if err != nil {
			return err
		}
		requireLLMError(t, callLLMRoute(t.Context(), router, textRequest, nil, ""), http.StatusNotFound, "not_found")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	withAPIConsoleSession(t, func(router http.Handler, cookie *http.Cookie) {
		requireLLMError(t, callLLMRoute(t.Context(), router, textRequest, nil, ""), http.StatusUnauthorized, "unauthorized")
		requireLLMError(t, callLLMRoute(t.Context(), router, textRequest, cookie, "https://different.test"), http.StatusForbidden, "cross_origin_denied")
		requireLLMError(t, callLLMRoute(t.Context(), router, `{"messages":[{"role":"user","content":"hi"}],"stream":true}`, cookie, ""), http.StatusBadRequest, "invalid_request")
		requireLLMError(t, callLLMRoute(t.Context(), router, `{"base_url":"https://other.test"}`, cookie, ""), http.StatusBadRequest, "invalid_request")
		if calls.Load() != 0 {
			t.Fatalf("%d upstream calls before valid input", calls.Load())
		}
		resp := callLLMRoute(t.Context(), router, textRequest, cookie, "http://example.com")
		if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"content":"ready"`) || !strings.Contains(resp.Body.String(), `"total_tokens":5`) {
			t.Fatalf("success response: %d %s", resp.Code, resp.Body)
		}
		resp = callLLMRoute(t.Context(), router, textRequest, cookie, "")
		requireLLMError(t, resp, http.StatusBadGateway, "llm_upstream_error")
		if strings.Contains(resp.Body.String(), "private upstream") || calls.Load() != 2 {
			t.Fatalf("provider failure response: %s, calls: %d", resp.Body, calls.Load())
		}
	})
}

func TestConsoleLLMWithoutKey(t *testing.T) {
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("LLM_BASE_URL", "")
	withAPIConsoleSession(t, func(router http.Handler, cookie *http.Cookie) {
		for _, resource := range []struct{ path, marker string }{
			{"/api-console", consoleLLMPath}, {"/api-console", "get_room_temperature"}, {"/api-console/llm.js", "function createLLMForm"},
		} {
			page := httptest.NewRecorder()
			router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, resource.path, nil))
			if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), resource.marker) {
				t.Fatalf("missing %q in %s (HTTP %d)", resource.marker, resource.path, page.Code)
			}
		}
		requireLLMError(t, callLLMRoute(t.Context(), router, textRequest, cookie, ""), http.StatusServiceUnavailable, "llm_not_configured")
	})
}

func TestConsoleLLMCancelsUpstream(t *testing.T) {
	started := make(chan struct{})
	stopped := make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(5 * time.Second):
			t.Error("upstream context remained active")
		}
	}))
	defer provider.Close()
	t.Setenv("LLM_API_KEY", "fixture")
	t.Setenv("LLM_BASE_URL", provider.URL)
	withAPIConsoleSession(t, func(router http.Handler, cookie *http.Cookie) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- callLLMRoute(ctx, router, textRequest, cookie, "") }()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("request did not reach provider")
		}
		cancel()
		select {
		case response := <-done:
			requireLLMError(t, response, http.StatusRequestTimeout, "llm_request_canceled")
		case <-time.After(5 * time.Second):
			t.Fatal("route did not return after cancellation")
		}
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("provider did not observe cancellation")
		}
	})
}

func TestSingleCallUpstreamProtocol(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","tool_calls":[{"id":"1","type":"function","function":{"name":"a","arguments":"{}"}}]}}]}`)
	}))
	defer provider.Close()
	t.Setenv("LLM_API_KEY", "fixture")
	t.Setenv("LLM_BASE_URL", provider.URL)
	withAPIConsoleSession(t, func(h http.Handler, cookie *http.Cookie) {
		for _, extra := range []string{`"tool_choice":"auto"`, `"response_format":{"type":"invalid"}`, `"tools":[{"type":"function","function":{"name":"a","parameters":[]}}]`} {
			body := strings.TrimSuffix(textRequest, "}") + "," + extra + "}"
			requireLLMError(t, callLLMRoute(t.Context(), h, body, cookie, ""), 400, "invalid_request")
		}
		requireLLMError(t, callLLMRoute(t.Context(), h, textRequest, cookie, ""), 502, "llm_invalid_response")
	})
}
