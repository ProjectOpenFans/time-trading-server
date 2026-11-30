package agent

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"time-trading-server/internal/llm"
)

func TestSkillLoadsReuseAndReload(t *testing.T) {
	read := func(id string) llm.ToolCall { return toolCall(id, readSkill, `{"id":"platform-policy-guide"}`) }
	stop := reply(llm.FinishStop, "ok")
	model := &scriptedModel{replies: []llm.Result{
		reply(llm.FinishToolCalls, nil, read("a"), read("b")), reply(llm.FinishToolCalls, nil, read("a")), stop,
		stop, reply(llm.FinishToolCalls, nil, read("a")), stop,
	}}
	r := testRuntime(t, NewRegistry(nil, nil), model, "plain", nil)
	var firstEvents observedEvents
	first, err := r.RunObserved(t.Context(), supportID, Actor{1}, nil, "退款规则是什么？", firstEvents.record)
	if err != nil {
		t.Fatal(err)
	}
	want := observedEvents{
		{"skill_load", policyID, "loaded", "a"},
		{"skill_reuse", policyID, "already_loaded", "b"},
		{"skill_reuse", policyID, "already_loaded", "a"},
	}
	if !reflect.DeepEqual(firstEvents, want) {
		t.Fatal(firstEvents)
	}
	wantBody := r.catalog.scenes[supportID].skills[policyID].body
	for _, i := range []int{3, 4, 6} {
		var data skillResult
		if err := json.Unmarshal([]byte(contentOf(t, first.NewMessages[i])), &data); err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			if data != (skillResult{SkillID: policyID, Status: "loaded", Content: wantBody}) {
				t.Fatal(data)
			}
		} else if data != (skillResult{SkillID: policyID, Status: "already_loaded", Message: r.catalog.skillTool.AlreadyLoadedMessage}) {
			t.Fatal(data)
		}
	}
	var directEvents observedEvents
	direct, err := r.RunObserved(t.Context(), supportID, Actor{1}, first.NewMessages, "需要哪些材料？", directEvents.record)
	if err != nil || len(directEvents) != 0 || len(direct.NewMessages) != 2 {
		t.Fatalf("followup: %+v, events %+v, err %v", direct, directEvents, err)
	}
	if !bytes.Equal(model.requests[3].Messages[3], first.NewMessages[3]) {
		t.Fatal("direct followup lost full policy")
	}
	history := append(first.NewMessages, direct.NewMessages...)
	before, _ := json.Marshal(history)
	var reloadEvents observedEvents
	reload, err := r.RunObserved(t.Context(), supportID, Actor{1}, history, "请重新核对", reloadEvents.record)
	if err != nil || !reflect.DeepEqual(reloadEvents, observedEvents{{"skill_reload", policyID, "reloaded", "a"}}) {
		t.Fatalf("reload: %+v, events %+v, err %v", reload, reloadEvents, err)
	}
	view := model.requests[5].Messages
	old := skillResult{SkillID: policyID, Status: "superseded", Note: r.catalog.skillTool.SupersededNote}.message("a")
	full := skillResult{SkillID: policyID, Status: "loaded", Content: wantBody}.message("a")
	if !bytes.Equal(view[3], old) || !bytes.Equal(view[len(view)-1], full) || !bytes.Equal(reload.NewMessages[2], full) {
		t.Fatalf("old %s new %s", view[3], view[len(view)-1])
	}
	after, _ := json.Marshal(history)
	if !bytes.Equal(before, after) || !bytes.Equal(history[3], full) {
		t.Fatal("reload modified committed history")
	}
}

func TestSkillProjectionMatchesBatchCallAndSkill(t *testing.T) {
	read := func(callID, skillID string) llm.ToolCall { return toolCall(callID, readSkill, `{"id":"`+skillID+`"}`) }
	assistant := func(calls ...llm.ToolCall) json.RawMessage {
		return reply(llm.FinishToolCalls, nil, calls...).Choices[0].Message
	}
	body := func(skillID string) json.RawMessage {
		return skillResult{SkillID: skillID, Status: "loaded", Content: "full " + skillID}.message("x")
	}
	one, two := body("one"), body("two")
	history := []json.RawMessage{
		assistant(read("x", "one"), read("y", "two")), one,
		skillResult{SkillID: "two", Status: "loaded", Content: "full two"}.message("y"),
		assistant(toolCall("x", "get_current_time", "{}")), one,
		assistant(read("x", "two")), one,
		llm.NewUserMessage(contentOf(t, one)), one,
		assistant(read("x", "two")), two,
		assistant(read("x", "one")), one,
	}
	before, _ := json.Marshal(history)
	view := projectMessagesForModel(history, "latest")
	indices := pairedSkillLoads(history)
	if !reflect.DeepEqual(indices, []skillLoad{{1, "x", "one"}, {2, "y", "two"}, {10, "x", "two"}, {12, "x", "one"}}) {
		t.Fatal(indices)
	}
	for i := range history {
		want := history[i]
		switch i {
		case 1:
			want = skillResult{SkillID: "one", Status: "superseded", Note: "latest"}.message("x")
		case 2:
			want = skillResult{SkillID: "two", Status: "superseded", Note: "latest"}.message("y")
		}
		if !bytes.Equal(view[i], want) {
			t.Fatalf("message %d: %s", i, view[i])
		}
		view[i][0] = '!'
	}
	after, _ := json.Marshal(history)
	if !bytes.Equal(before, after) {
		t.Fatal("view aliases history")
	}
}
