package agentportal

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/llm"
)

func TestIndependentTrialMatchesFreshRunAfterTagsChange(t *testing.T) {
	var requests []llm.Request
	model := modelFunc(func(_ context.Context, req llm.Request) (llm.Result, error) {
		requests = append(requests, req)
		return answer(`{"amount":12300}`), nil
	})
	dir := assetDir(t)
	p := openPortal(t, dir, model)
	prompt := "estimate from the current tags"
	config := json.RawMessage(`{
		"id":"estimate","system_prompt":"system.md","single_turn":true,
		"input":{"type":"object","properties":{"tags":{"type":"array","items":{"type":"string"}}},"required":["tags"]},
		"output":{"type":"object","properties":{"amount":{"type":"integer"}},"required":["amount"]}
	}`)
	api(t, p, "POST", "/api/scenes", createSceneInput{ID: "estimate", Prompt: &prompt, Config: config}, 204)
	catalog, err := agent.LoadCatalogFromFS(os.DirFS(dir), agent.NewRegistry(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	start := func(wantSingle bool) string {
		t.Helper()
		var session struct {
			ID         string `json:"id"`
			SingleTurn *bool  `json:"single_turn"`
		}
		raw := api(t, p, "POST", "/api/conversations", chatSetup{SceneID: "estimate"}, 201)
		if err := json.Unmarshal(raw, &session); err != nil || session.SingleTurn == nil || *session.SingleTurn != wantSingle {
			t.Fatal(string(raw), err)
		}
		return session.ID
	}
	send := func(id, input string) {
		t.Helper()
		api(t, p, "POST", "/api/conversations/"+id+"/turns", map[string]json.RawMessage{"message": json.RawMessage(input)}, 200)
	}
	const before = `{"tags":["网球","陶艺"]}`
	const after = `{"tags":["网球"]}`
	single := start(true)
	send(single, before)
	revision := list(t, p).Scenes[0].Revision
	multiConfig, err := setJSONField(config, "single_turn", false)
	if err != nil {
		t.Fatal(err)
	}
	api(t, p, "PUT", "/api/scenes/estimate/settings", settingsInput{revision, multiConfig}, 204)
	send(single, after)
	if _, err := agent.NewRuntime(catalog, model).Run(t.Context(), "estimate", agent.Actor{}, nil, after); err != nil {
		t.Fatal(err)
	}
	if len(requests[1].Messages) != 2 || !reflect.DeepEqual(requests[1], requests[2]) || len(p.chats[single].history) != 0 {
		t.Fatalf("independent trial %s, fresh run %s", requests[1].Messages, requests[2].Messages)
	}
	if _, content := lastMessage(requests[1]); content != after {
		t.Fatal(content)
	}
	multi := start(false)
	send(multi, before)
	send(multi, after)
	if msgs := requests[4].Messages; len(msgs) != 4 || !strings.Contains(string(msgs[1]), "陶艺") || !strings.Contains(string(msgs[2]), "12300") {
		t.Fatalf("conversation lost a successful turn: %s", msgs)
	}
}

func TestStructuredDraftUsesFrozenContract(t *testing.T) {
	requests := []llm.Request{}
	objectReply := `{"extra":true}`
	model := modelFunc(func(_ context.Context, req llm.Request) (llm.Result, error) {
		requests = append(requests, req)
		if req.ResponseFormat != nil {
			return answer(objectReply), nil
		}
		return answer("text reply"), nil
	})
	p := openPortal(t, assetDir(t), model)
	newScene(t, p, "estimate", "original prompt", nil, nil)
	plain, _ := createChat(t, p, chatSetup{SceneID: "estimate"})
	doc := list(t, p).Scenes[0]
	doc.Config = json.RawMessage(`{
		"id":"estimate","system_prompt":"system.md",
		"input":{"type":"object","additionalProperties":false,"properties":{"tags":{"type":"array","items":{"type":"string"}}},"required":["tags"]},
		"output":{"type":"object","additionalProperties":false,"properties":{"amount":{"type":"integer","minimum":0}},"required":["amount"]}
	}`)
	var draft struct {
		ID     string
		System string
		Input  agent.Schema
	}
	raw := api(t, p, "POST", "/api/conversations", chatSetup{SceneID: "estimate", Scene: &doc}, 201)
	if err := json.Unmarshal(raw, &draft); err != nil || draft.ID == "" || draft.Input.Properties["tags"].Type != "array" || !strings.Contains(draft.System, "amount") {
		t.Fatal(string(raw), err)
	}
	if strings.Contains(string(list(t, p).Scenes[0].Config), "tags") {
		t.Fatal("trial wrote the draft contract to disk")
	}
	url := "/api/conversations/" + draft.ID + "/turns"
	for _, bad := range []struct {
		value any
		path  string
	}{
		{"plain text", "input"}, {map[string]any{}, "input.tags"}, {map[string]any{"tags": []string{}, "extra": true}, "input.extra"},
	} {
		raw = api(t, p, "POST", url, map[string]any{"message": bad.value}, 400)
		if !strings.Contains(string(raw), bad.path) || len(requests) != 0 {
			t.Fatal(string(raw), len(requests))
		}
	}
	payload := map[string]any{"message": map[string]any{"tags": []string{}}}
	raw = api(t, p, "POST", url, payload, 502)
	var failed struct {
		Code    string
		Message string
		Steps   []step
	}
	if err := json.Unmarshal(raw, &failed); err != nil || failed.Code != "agent_invalid_output" || !strings.Contains(failed.Message, "output.amount") || len(failed.Steps) != 2 || failed.Steps[0].Response == nil || failed.Steps[1].Status != "error" {
		t.Fatal(string(raw), err)
	}
	doc.Config = json.RawMessage(strings.ReplaceAll(string(doc.Config), "tags", "labels"))
	api(t, p, "PUT", "/api/scenes/estimate/settings", settingsInput{doc.Revision, doc.Config}, 204)
	newer, _ := createChat(t, p, chatSetup{SceneID: "estimate"})
	api(t, p, "POST", "/api/conversations/"+newer+"/turns", payload, 400)
	objectReply = `{"amount":0}`
	raw = api(t, p, "POST", url, payload, 200)
	var got turnReply
	if err := json.Unmarshal(raw, &got); err != nil || got.Output == nil || string(got.Output.JSON) != objectReply || len(requests) != 2 || len(requests[1].Messages) != 2 {
		t.Fatal(string(raw), requests, err)
	}
	_, msg := lastMessage(requests[1])
	if msg != `{"tags":[]}` {
		t.Fatal(msg)
	}
	if reply := turn(t, p, plain, "hello"); reply.Output.Text != "text reply" {
		t.Fatal(reply.Output)
	}
}
