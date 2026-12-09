package negotiation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/llm"
)

type scriptedModel struct {
	replies  []llm.Result
	requests []llm.Request
}

func (m *scriptedModel) Complete(_ context.Context, req llm.Request) (llm.Result, error) {
	i := len(m.requests)
	m.requests = append(m.requests, req)
	if i >= len(m.replies) {
		return llm.Result{}, fmt.Errorf("unexpected model call %d", i+1)
	}
	return m.replies[i], nil
}

func assistant(reason string, content any, calls ...llm.ToolCall) llm.Result {
	message := map[string]any{"role": "assistant", "content": content}
	if len(calls) > 0 {
		message["tool_calls"] = calls
	}
	raw, err := json.Marshal(message)
	if err != nil {
		panic(err)
	}
	return llm.Result{Choices: []llm.Choice{{Message: raw, FinishReason: reason}}}
}

func readSkillCall(id, skill string) llm.ToolCall {
	call := llm.ToolCall{ID: id, Type: "function"}
	call.Function.Name = "read_skill"
	call.Function.Arguments = fmt.Sprintf(`{"id":%q}`, skill)
	return call
}

func contents(t *testing.T, messages []json.RawMessage) []string {
	t.Helper()
	texts := make([]string, len(messages))
	for i, raw := range messages {
		var message struct {
			Content *string `json:"content"`
		}
		if err := json.Unmarshal(raw, &message); err != nil {
			t.Fatal(err)
		}
		if message.Content != nil {
			texts[i] = *message.Content
		}
	}
	return texts
}

func TestBrokersRunOnTheNegotiationScene(t *testing.T) {
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	model := &scriptedModel{replies: []llm.Result{
		assistant(llm.FinishStop, proposeJSON(60000, startAt)),
		assistant(llm.FinishStop, `{"choice":"accept"}`),
		assistant(llm.FinishToolCalls, nil, readSkillCall("call-1", pathResetSkill)),
		assistant(llm.FinishStop, noDealJSON),
	}}
	result, err := WithAgents(agent.NewRuntime(catalog, model), 1, 2).Negotiate(context.Background(), streetPortrait())
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != Declined || len(result.Turns) != 2 || len(model.requests) != 4 {
		t.Fatalf("outcome %s after %d turns and %d model calls", result.Outcome, len(result.Turns), len(model.requests))
	}
	seller := result.Turns[1]
	if !slices.Equal(seller.Internal.SkillsRead, []string{pathResetSkill}) || len(seller.Internal.Rejections) != 1 || !strings.HasPrefix(seller.Internal.Rejections[0], "输出不符合格式要求：") {
		t.Fatalf("unexpected seller turn: %+v", seller.Internal)
	}
	opening := contents(t, model.requests[0].Messages)
	if len(opening) != 2 || !strings.Contains(opening[0], "Broker-to-broker negotiation") || !strings.Contains(opening[1], `"side":"buyer"`) || !strings.Contains(opening[1], "私密底线") {
		t.Fatalf("unexpected buyer request: %q", opening)
	}
	rerun := contents(t, model.requests[2].Messages)
	if len(rerun) != 2 || !strings.Contains(rerun[1], `"side":"seller"`) || !strings.Contains(rerun[1], "输出不符合格式要求") || strings.Contains(rerun[1], "私密底线") || strings.Contains(rerun[1], "内部判断") {
		t.Fatalf("unexpected seller rerun request: %q", rerun)
	}
	if final := contents(t, model.requests[3].Messages); len(final) != 4 || !strings.Contains(final[3], "What this is for") {
		t.Fatalf("the skill result must reach the model before the final answer: %q", final)
	}
}
