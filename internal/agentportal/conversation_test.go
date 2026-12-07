package agentportal

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/llm"
)

type modelFunc func(context.Context, llm.Request) (llm.Result, error)

func (f modelFunc) Complete(ctx context.Context, req llm.Request) (llm.Result, error) {
	return f(ctx, req)
}

func answer(text string) llm.Result {
	message, _ := json.Marshal(map[string]string{"role": "assistant", "content": text, "reasoning_content": "provider trace"})
	return llm.Result{Choices: []llm.Choice{{FinishReason: llm.FinishStop, Message: message}}, Usage: json.RawMessage(`{"total_tokens":7}`)}
}

func toolCall(name, args string) llm.Result {
	message, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call-1", "type": "function", "function": map[string]string{"name": name, "arguments": args}}}})
	return llm.Result{Choices: []llm.Choice{{FinishReason: llm.FinishToolCalls, Message: message}}}
}

func lastMessage(req llm.Request) (role, content string) {
	var m struct{ Role, Content string }
	if err := json.Unmarshal(req.Messages[len(req.Messages)-1], &m); err != nil {
		panic(err)
	}
	return m.Role, m.Content
}

func fixtureModel(_ context.Context, req llm.Request) (llm.Result, error) {
	role, msg := lastMessage(req)
	if role == "tool" {
		return answer(msg), nil
	}
	switch msg {
	case "skill":
		return toolCall("read_skill", `{"id":"rules"}`), nil
	case "time":
		return toolCall("get_current_time", "{}"), nil
	case "profile":
		return toolCall("get_self_profile", "{}"), nil
	case "bad":
		return toolCall("lookup", `{"number":true}`), nil
	case "missing":
		return toolCall("lookup", `{"number":9,"order":"B202"}`), nil
	default:
		return toolCall("lookup", `{ "order":"B101","number":1.0 }`), nil
	}
}

func createChat(t *testing.T, p *Portal, input chatSetup) (string, string) {
	t.Helper()
	var chat struct{ ID, System string }
	raw := api(t, p, "POST", "/api/conversations", input, 201)
	if err := json.Unmarshal(raw, &chat); err != nil || chat.ID == "" || chat.System == "" {
		t.Fatal(string(raw), err)
	}
	return chat.ID, chat.System
}

func turn(t *testing.T, p *Portal, id, message string) turnReply {
	t.Helper()
	raw := api(t, p, "POST", "/api/conversations/"+id+"/turns", map[string]string{"message": message}, 200)
	var reply turnReply
	if err := json.Unmarshal(raw, &reply); err != nil || reply.Output == nil {
		t.Fatal(string(raw), err)
	}
	return reply
}

func TestProposalsSamplesAndSnapshotIsolation(t *testing.T) {
	dir := assetDir(t)
	p := openPortal(t, dir, modelFunc(fixtureModel))
	api(t, p, "POST", "/api/skills", skillInput{ID: "rules", Description: "规则", Body: "磁盘规则"}, 204)
	newScene(t, p, "support", "磁盘提示", []string{"rules"}, []string{"get_current_time", "get_self_profile"})
	args := json.RawMessage(`{"number":1,"order":"B101"}`)
	proposal := proposalInput{Name: "lookup", Description: "查询进度", Fields: []field{{Name: "order", Type: "string", Required: true}, {Name: "number", Type: "integer", Required: true}}, fixtureFile: fixtureFile{Samples: []sample{
		{"审核中", args, json.RawMessage(`{"status":"pending"}`)}, {"已退款", args, json.RawMessage(`{"status":"refunded"}`)},
	}}}
	api(t, p, "POST", "/api/proposed-tools", proposal, 204)
	if _, err := os.Stat(filepath.Join(dir, proposalPath("lookup"))); err != nil {
		t.Fatal(err)
	}
	api(t, p, "POST", "/api/proposed-tools", proposal, 409)
	badSample := proposal
	badSample.Name = "bad_sample"
	badSample.Samples = []sample{{"无效", json.RawMessage(`{"order":false}`), json.RawMessage("null")}}
	api(t, p, "POST", "/api/proposed-tools", badSample, 400)
	clock := fixtureInput{fixtureFile: fixtureFile{Samples: []sample{{"边界时间", json.RawMessage("{}"), json.RawMessage(`{"current_time":"2026-02-01T17:00:00Z"}`)}}}}
	api(t, p, "PUT", "/api/tools/get_current_time/fixtures", clock, 204)
	api(t, p, "PUT", "/api/tools/get_current_time/fixtures", clock, 409)
	profileFixtures, err := os.ReadFile(filepath.Join("../agent", fixturePath("get_self_profile")))
	if err != nil {
		t.Fatal(err)
	}
	api(t, p, "PUT", "/api/tools/get_self_profile/fixtures", json.RawMessage(profileFixtures), 204)
	reopened := openPortal(t, dir, modelFunc(fixtureModel))
	s := list(t, reopened)
	doc := s.Scenes[0]
	proposed, ok := s.tool("lookup")
	if !ok || !proposed.Proposed || len(proposed.Fields) != 2 || len(proposed.Samples) != 2 || proposed.Revision == "" {
		t.Fatal(proposed)
	}
	api(t, p, "PUT", "/api/scenes/support/settings", settingsInput{doc.Revision, json.RawMessage(`{"id":"support","system_prompt":"system.md","input":{"type":"string"},"output":{"type":"string"},"tools":["lookup"]}`)}, 400)
	doc.Prompt = "草稿提示"
	setup := chatSetup{SceneID: "support", Scene: &doc, Skills: []skillDoc{{ID: "rules", Body: "草稿规则", Description: "草稿说明"}}, Proposals: []string{"lookup"}}
	api(t, p, "POST", "/api/conversations", setup, 400)
	setup.Selections = map[string][]string{"lookup": {"审核中"}, "get_current_time": {"边界时间"}, "get_self_profile": {"仅有基础资料"}}
	old, system := createChat(t, p, setup)
	if !strings.Contains(system, "草稿提示") || !strings.Contains(system, "草稿说明") {
		t.Fatal(system)
	}
	setup.Selections["lookup"] = []string{"已退款"}
	setup.Selections["get_self_profile"] = []string{"已上架卖家"}
	newer, _ := createChat(t, p, setup)
	if got := list(t, p); got.Scenes[0].Prompt == doc.Prompt || got.Skills[0].Body != "磁盘规则" {
		t.Fatal("draft written to disk")
	}
	reply := turn(t, p, old, "progress")
	if len(reply.Steps) != 3 || reply.Steps[1].Kind != "tool_call" || reply.Steps[1].Sample != "审核中" || reply.Steps[1].CallID != "call-1" || !strings.Contains(reply.Output.Text, "pending") {
		t.Fatalf("%+v", reply)
	}
	if got := turn(t, p, old, "profile"); len(got.Steps) != 3 || got.Steps[1].Sample != "仅有基础资料" || !strings.Contains(got.Output.Text, "阿晨") {
		t.Fatalf("%+v", got)
	}
	if got := turn(t, p, newer, "profile"); got.Steps[1].Sample != "已上架卖家" || !strings.Contains(got.Output.Text, "小林") {
		t.Fatalf("%+v", got)
	}
	if got := turn(t, p, newer, "progress"); !strings.Contains(got.Output.Text, "refunded") {
		t.Fatal(got.Output)
	}
	if got := turn(t, p, old, "skill"); !strings.Contains(got.Output.Text, "草稿规则") {
		t.Fatal(got.Output)
	}
	if got := turn(t, p, old, "time"); !strings.Contains(got.Output.Text, "17:00:00") {
		t.Fatal(got.Output)
	}
	standalone, _ := createChat(t, p, chatSetup{SceneID: "support", Selections: map[string][]string{"get_self_profile": {"仅有基础资料"}}})
	if got := turn(t, p, standalone, "time"); !strings.Contains(got.Output.Text, p.clock.Format(time.RFC3339)) {
		t.Fatal(got.Output)
	}

	for _, tc := range []struct{ question, code string }{{"bad", "invalid_tool_arguments"}, {"missing", "fixture_not_found"}} {
		raw := api(t, p, "POST", "/api/conversations/"+old+"/turns", map[string]string{"message": tc.question}, 422)
		var result struct {
			Code  string
			Steps []step
		}
		if err := json.Unmarshal(raw, &result); err != nil || result.Code != tc.code || len(result.Steps) != 2 || result.Steps[1].Name != "lookup" || result.Steps[1].Status != "error" {
			t.Fatal(string(raw), err)
		}
	}
	proposal.Name = "renamed"
	proposal.Revision = proposed.Revision
	api(t, p, "PUT", "/api/proposed-tools/lookup", proposal, 204)
	if _, err := os.Stat(filepath.Join(dir, proposalPath("lookup"))); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	s = list(t, p)
	moved, _ := s.tool("renamed")
	api(t, p, "DELETE", "/api/proposed-tools/renamed", revisionInput{moved.Revision}, 204)
	api(t, reopened, "DELETE", "/api/proposed-tools/renamed", revisionInput{moved.Revision}, 409)
	api(t, p, "DELETE", "/api/scenes/support", revisionInput{s.Scenes[0].Revision}, 204)
	api(t, p, "DELETE", "/api/skills/rules", revisionInput{s.Skills[0].Revision}, 204)
	if got := turn(t, p, old, "progress"); !strings.Contains(got.Output.Text, "pending") {
		t.Fatal(got.Output)
	}
	if got := turn(t, p, old, "skill"); !strings.Contains(got.Output.Text, "草稿规则") {
		t.Fatal(got.Output)
	}
	api(t, p, "POST", "/api/conversations", chatSetup{SceneID: "support"}, 404)
}

func TestUnsavedToolDraftsAreSessionLocal(t *testing.T) {
	dir := assetDir(t)
	p := openPortal(t, dir, modelFunc(fixtureModel))
	proposal := proposalInput{
		Name: "lookup", Description: "查询草稿",
		Fields:      []field{{Name: "order", Type: "string", Required: true}, {Name: "number", Type: "integer"}},
		fixtureFile: fixtureFile{Samples: []sample{{"提案草稿", json.RawMessage(`{"number":1,"order":"B101"}`), json.RawMessage(`"draft result"`)}}},
	}
	setup := chatSetup{
		SceneID: "scratch", Scene: &sceneDoc{ID: "scratch", Prompt: "试聊",
			Config: json.RawMessage(`{"id":"scratch","system_prompt":"system.md","tools":["get_current_time"],"input":{"type":"string"},"output":{"type":"string"}}`)},
		Proposals: []string{"lookup"}, ProposalDrafts: []proposalInput{proposal},
		FixtureDrafts: map[string][]sample{"get_current_time": {{"时间草稿", json.RawMessage("{}"), json.RawMessage(`{"current_time":"draft time"}`)}}},
		Selections:    map[string][]string{"get_current_time": {"时间草稿"}},
	}
	id, _ := createChat(t, p, setup)
	if got := turn(t, p, id, "progress"); !strings.Contains(got.Output.Text, "draft result") {
		t.Fatal(got.Output)
	}
	if got := turn(t, p, id, "time"); !strings.Contains(got.Output.Text, "draft time") {
		t.Fatal(got.Output)
	}
	setup.ProposalDrafts = nil
	api(t, p, "POST", "/api/conversations", setup, 400)
	s := list(t, openPortal(t, dir, nil))
	requireBuiltinTools(t, s)
	if len(s.Scenes) != 0 {
		t.Fatal("drafts leaked into the workspace")
	}
	for _, tool := range s.Tools {
		if len(tool.Samples) != 0 {
			t.Fatalf("draft samples leaked into %s", tool.Name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "portal")); !os.IsNotExist(err) {
		t.Fatal("trial created tool files", err)
	}
}

func TestConcurrentTurnsCommitOnlySuccess(t *testing.T) {
	dir := assetDir(t)
	started := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	model := modelFunc(func(ctx context.Context, req llm.Request) (llm.Result, error) {
		_, msg := lastMessage(req)
		switch msg {
		case "wait":
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return llm.Result{}, ctx.Err()
			}
		case "late":
			cancel()
		case "fail":
			return llm.Result{}, llm.ErrUpstream
		case "after":
			for _, raw := range req.Messages {
				for _, bad := range []string{"fail", "late", "queued"} {
					if strings.Contains(string(raw), bad) {
						t.Errorf("uncommitted message in history: %s", raw)
					}
				}
			}
			if len(req.Messages) != 4 {
				t.Errorf("missing serialized history: %s", req.Messages)
			}
		}
		return answer(msg), nil
	})
	p := openPortal(t, dir, model)
	newScene(t, p, "one", "prompt", nil, nil)
	first, _ := createChat(t, p, chatSetup{SceneID: "one"})
	second, _ := createChat(t, p, chatSetup{SceneID: "one"})
	url := "/api/conversations/" + first + "/turns"
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- sendJSON(t.Context(), p, "POST", url, `{"message":"wait"}`) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("model did not start")
	}
	if got := turn(t, p, second, "independent"); got.Output.Text != "independent" {
		t.Fatal(got.Output)
	}
	queued, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer stop()
	if got := sendJSON(queued, p, "POST", url, `{"message":"queued"}`); got.Code != 504 {
		t.Fatal(got.Code, got.Body)
	}
	close(release)
	select {
	case got := <-done:
		if got.Code != 200 {
			t.Fatal(got.Code, got.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked turn")
	}
	api(t, p, "POST", url, map[string]string{"message": "fail"}, 502)
	if got := sendJSON(ctx, p, "POST", url, `{"message":"late"}`); got.Code != 408 {
		t.Fatal(got.Code, got.Body)
	}
	turn(t, p, first, "after")
}

func TestPortalUpstreamProtocolAndMissingKey(t *testing.T) {
	type response struct {
		code int
		body string
	}
	replies := make(chan response, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ResponseFormat llm.ResponseFormat `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ResponseFormat.Type != "json_object" {
			t.Error("unexpected model request", req, err)
		}
		select {
		case v := <-replies:
			w.WriteHeader(v.code)
			io.WriteString(w, v.body)
		default:
			t.Error("unexpected model call")
			w.WriteHeader(500)
		}
	}))
	defer provider.Close()
	dir := assetDir(t)
	client, err := llm.NewClient(provider.URL, "fixture-secret", "test-model")
	if err != nil {
		t.Fatal(err)
	}
	p := openPortal(t, dir, client)
	newScene(t, p, "one", "prompt", nil, nil)
	scene := list(t, p).Scenes[0]
	config, err := setJSONField(scene.Config, "output", map[string]string{"type": "object"})
	if err != nil {
		t.Fatal(err)
	}
	api(t, p, "PUT", "/api/scenes/one/settings", settingsInput{scene.Revision, config}, 204)
	id, _ := createChat(t, p, chatSetup{SceneID: "one"})
	url := "/api/conversations/" + id + "/turns"
	for _, tc := range []struct {
		body, code string
		status     int
	}{
		{`{"choices":[{"finish_reason":"length","message":{"role":"assistant","content":"{}"}}]}`, "agent_output_truncated", 200},
		{`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"[]"}}]}`, "agent_invalid_output", 200},
		{`{"error":{"message":"private reason"}}`, "agent_invalid_output", 200},
		{"private upstream body", "llm_upstream_error", 429},
	} {
		replies <- response{tc.status, tc.body}
		raw := api(t, p, "POST", url, map[string]string{"message": "hi"}, 502)
		if !strings.Contains(string(raw), tc.code) || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "fixture-secret") {
			t.Fatal(string(raw))
		}
		if strings.Contains(tc.body, `"choices"`) {
			var details turnReply
			if err := json.Unmarshal(raw, &details); err != nil || len(details.Steps) == 0 || details.Steps[0].Response == nil || details.Output != nil {
				t.Fatalf("failed response missing from inspector: %s", raw)
			}
		}
	}
	replies <- response{200, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"answer\":true}","reasoning_content":"public provider field"}}],"usage":{"total_tokens":7}}`}
	got := turn(t, p, id, "hi")
	if string(got.Output.JSON) != `{"answer":true}` || len(got.Steps) != 1 || got.Steps[0].Response == nil || got.Steps[0].Response.Usage == nil {
		t.Fatal(got)
	}
	missingKey, _ := llm.NewClient(provider.URL, "", "")
	offline := openPortal(t, dir, missingKey)
	id, _ = createChat(t, offline, chatSetup{SceneID: "one"})
	raw := api(t, offline, "POST", "/api/conversations/"+id+"/turns", map[string]string{"message": "hi"}, 503)
	if !strings.Contains(string(raw), "llm_not_configured") {
		t.Fatal(string(raw))
	}
}
