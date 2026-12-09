package agentportal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"time-trading-server/internal/agent"
)

func assetDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"runtime.json", "infra.md"} {
		data, err := os.ReadFile(filepath.Join("../agent", name))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func openPortal(t *testing.T, dir string, client agent.Completer) *Portal {
	t.Helper()
	p, err := Open(dir, client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

func sendJSON(ctx context.Context, h http.Handler, method, url, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, "http://127.0.0.1"+url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func api(t *testing.T, h http.Handler, method, url string, body any, status int) []byte {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp := sendJSON(t.Context(), h, method, url, string(raw))
	if resp.Code != status {
		t.Fatalf("%s %s: HTTP %d %s, want %d", method, url, resp.Code, resp.Body, status)
	}
	return resp.Body.Bytes()
}

func list(t *testing.T, p *Portal) inventory {
	t.Helper()
	var s inventory
	if err := json.Unmarshal(api(t, p, "GET", "/api/workspace", nil, 200), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func requireBuiltinTools(t *testing.T, s inventory) {
	t.Helper()
	names := []string{"get_current_time", "get_self_profile", "get_published_buy_request", "get_target_seller", "preview_buy_pricing", "get_my_availability", "publish_buy_request", "save_seller_profile"}
	if len(s.Tools) != len(names) {
		t.Fatalf("unexpected tools: %+v", s.Tools)
	}
	for _, name := range names {
		if tool, ok := s.tool(name); !ok || tool.Proposed {
			t.Fatalf("missing builtin tool %q", name)
		}
	}
}

func newScene(t *testing.T, p *Portal, id, prompt string, skills, tools []string) {
	t.Helper()
	api(t, p, "POST", "/api/scenes", map[string]any{"id": id, "prompt": prompt, "config": map[string]any{"id": id, "system_prompt": "system.md", "input": map[string]string{"type": "string"}, "output": map[string]string{"type": "string"}, "tools": tools, "skills": skills}}, 204)
}

func TestWorkspaceLifecycleAndRevisions(t *testing.T) {
	dir := assetDir(t)
	p := openPortal(t, dir, nil)
	if res := sendJSON(t.Context(), p, "GET", "/", ""); res.Code != 200 || !strings.Contains(res.Body.String(), "Agent Portal") {
		t.Fatalf("portal page %d: %s", res.Code, res.Body)
	}
	got := list(t, p)
	requireBuiltinTools(t, got)
	if len(got.Scenes) != 0 || len(got.Skills) != 0 {
		t.Fatal(got)
	}
	api(t, p, "POST", "/api/skills", map[string]string{"id": "policy", "description": "说明 #1: \"引用\"", "body": "规则第一版"}, 204)
	api(t, p, "POST", "/api/skills", map[string]string{"id": "policy", "description": "重复", "body": "x"}, 409)
	newScene(t, p, "support", "原文", []string{"policy"}, nil)
	s := list(t, p)
	if len(s.Skills) != 1 || len(s.Skills[0].UsedBy) != 1 || s.Skills[0].UsedBy[0] != "support" || s.Skills[0].Description != "说明 #1: \"引用\"" {
		t.Fatal(s.Skills)
	}
	skill := s.Skills[0]
	if msg := api(t, p, "DELETE", "/api/skills/policy", revisionInput{skill.Revision}, 409); !strings.Contains(string(msg), "support") {
		t.Fatal(string(msg))
	}
	api(t, p, "PUT", "/api/skills/policy", skillInput{ID: "policy", Description: "新说明", Body: "规则第二版", Revision: skill.Revision}, 204)
	api(t, p, "PUT", "/api/skills/policy", skillInput{ID: "policy", Description: "过期", Body: "过期", Revision: skill.Revision}, 409)

	sceneDir := filepath.Join(dir, "scenes", "support")
	if err := os.Mkdir(filepath.Join(sceneDir, "prompts"), 0755); err != nil {
		t.Fatal(err)
	}
	promptName := filepath.Join(sceneDir, "prompts", "own.md")
	if err := os.Rename(filepath.Join(sceneDir, "system.md"), promptName); err != nil {
		t.Fatal(err)
	}
	config := `{"id":"support","system_prompt":"prompts/own.md","skills":["policy"],"input":{"type":"string"},"output":{"type":"string"},"model":"custom","limits":{"max_tool_calls":5}}`
	if err := os.WriteFile(filepath.Join(sceneDir, "agent.json"), []byte(config), 0644); err != nil {
		t.Fatal(err)
	}
	s = list(t, p)
	rev := s.Scenes[0].Revision
	if err := os.WriteFile(promptName, []byte("IDE 修改"), 0644); err != nil {
		t.Fatal(err)
	}
	api(t, p, "PUT", "/api/scenes/support/prompt", map[string]string{"revision": rev, "prompt": "过期"}, 409)
	rev = list(t, p).Scenes[0].Revision
	api(t, p, "PUT", "/api/scenes/support/prompt", map[string]string{"revision": rev, "prompt": "   "}, 400)
	api(t, p, "PUT", "/api/scenes/support/prompt", map[string]string{"revision": rev, "prompt": "合法新稿"}, 204)
	raw, err := os.ReadFile(filepath.Join(sceneDir, "agent.json"))
	if err != nil || string(raw) != config {
		t.Fatalf("prompt save changed settings: %s %v", raw, err)
	}
	reopened := openPortal(t, dir, nil)
	s = list(t, reopened)
	if s.Scenes[0].Prompt != "合法新稿" || s.Skills[0].Body != "规则第二版" {
		t.Fatal(s)
	}
	rev = s.Scenes[0].Revision
	api(t, p, "PUT", "/api/scenes/support/settings", settingsInput{rev, json.RawMessage(strings.Replace(config, "prompts/own.md", "../infra.md", 1))}, 400)
	api(t, p, "PUT", "/api/scenes/support/settings", settingsInput{rev, json.RawMessage(strings.Replace(config, "custom", "another-model", 1))}, 204)
	api(t, p, "DELETE", "/api/scenes/support", revisionInput{rev}, 409)
	s = list(t, p)
	api(t, p, "DELETE", "/api/scenes/support", revisionInput{s.Scenes[0].Revision}, 204)
	api(t, p, "DELETE", "/api/skills/policy", revisionInput{s.Skills[0].Revision}, 204)
	api(t, reopened, "PUT", "/api/scenes/support/prompt", map[string]string{"revision": s.Scenes[0].Revision, "prompt": "另一页的草稿"}, 409)
	api(t, reopened, "DELETE", "/api/skills/policy", revisionInput{s.Skills[0].Revision}, 409)
	if got := list(t, reopened); len(got.Scenes)+len(got.Skills) != 0 {
		t.Fatal(got)
	}
	newScene(t, reopened, "next", "from empty", nil, nil)
}

func TestWorkspaceAccessBoundaries(t *testing.T) {
	dir := assetDir(t)
	p := openPortal(t, dir, nil)
	for _, tc := range []struct{ host, origin string }{{"other.test", ""}, {"127.0.0.1", "http://other.test"}} {
		req := httptest.NewRequest("POST", "http://"+tc.host+"/api/skills", strings.NewReader("{}"))
		req.Header.Set("Origin", tc.origin)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Fatal(rec.Code, rec.Body)
		}
	}
	api(t, p, "POST", "/api/skills", skillInput{ID: "../outside", Description: "test", Body: "test"}, 400)
	api(t, p, "POST", "/api/skills", skillInput{ID: "bad?name", Description: "test", Body: "test"}, 400)
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(dir, "skills")); err != nil {
		t.Fatal(err)
	}
	api(t, p, "POST", "/api/skills", skillInput{ID: "note", Description: "test", Body: "test"}, 400)
	files, err := os.ReadDir(other)
	if err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}
