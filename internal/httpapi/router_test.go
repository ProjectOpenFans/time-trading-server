package httpapi

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sqlite"
)

func TestRouterResponses(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
		closeDB            bool
		status             int
		body               map[string]string
	}{
		{"healthy", http.MethodGet, "/healthz", false, 200,
			map[string]string{"status": "ok"}},
		{"database unavailable", http.MethodGet, "/healthz", true, 503,
			map[string]string{"code": "database_unavailable", "message": "数据库暂不可用"}},
		{"unknown route", http.MethodGet, "/missing", false, 404,
			map[string]string{"code": "not_found", "message": "请求的接口不存在"}},
		{"wrong method", http.MethodPost, "/healthz", false, 405,
			map[string]string{"code": "method_not_allowed", "message": "请求方法不受支持"}},
		{"handler panic", http.MethodGet, "/panic", false, 500,
			map[string]string{"code": "internal_error", "message": "服务器内部错误"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			calendars := calendar.NewService(db)
			router := NewRouter(db, auth.NewService(db), profile.NewService(db), calendars, booking.NewService(db, calendars), buyrequest.NewService(db, calendars), false)
			router.GET("/panic", func(_ *gin.Context) { panic("private failure details") })
			if tc.closeDB {
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
			}

			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil))
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d", response.Code, tc.status)
			}
			if contentType := response.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
				t.Fatalf("unexpected content type %q", contentType)
			}
			var body map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(body, tc.body) {
				t.Fatalf("body = %v, want %v", body, tc.body)
			}
		})
	}
}
