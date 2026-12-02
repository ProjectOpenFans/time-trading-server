package apiconsole

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestPageScriptTargetsExist(t *testing.T) {
	router := gin.New()
	if err := registerPage(router, pageData{}, nil); err != nil {
		t.Fatal(err)
	}
	page := httptest.NewRecorder()
	router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/api-console", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("GET /api-console: %d", page.Code)
	}
	body := page.Body.String()
	const scriptPath = "/api-console/app.js"
	if !strings.Contains(body, `src="`+scriptPath+`"`) {
		t.Fatalf("page does not load %s", scriptPath)
	}
	script := httptest.NewRecorder()
	router.ServeHTTP(script, httptest.NewRequest(http.MethodGet, scriptPath, nil))
	if script.Code != http.StatusOK {
		t.Fatalf("GET %s: %d", scriptPath, script.Code)
	}
	lookups := regexp.MustCompile(`document\.getElementById\("([^"]+)"\)`)
	targets := lookups.FindAllStringSubmatch(script.Body.String(), -1)
	if len(targets) == 0 {
		t.Fatal("no page controls were checked")
	}
	for _, lookup := range targets {
		if !strings.Contains(body, ` id="`+lookup[1]+`"`) {
			t.Errorf("script references missing element %q", lookup[1])
		}
	}
}
