package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"time-trading-server/internal/llm"
)

func TestRunWithSnapshotAcceptsOnlyBusinessObjects(t *testing.T) {
	model := &scriptedModel{replies: []llm.Result{reply(llm.FinishStop, "已核对")}}
	runtime := testRuntime(t, NewRegistry(nil, nil), model, "核对业务事实", nil)
	history := []json.RawMessage{llm.NewUserMessage("先前的问题")}
	for _, raw := range []string{"", "null", "[]", `"金额"`, "{", "{}{}", "{\"title\":\"\xff\"}"} {
		_, err := runtime.RunWithSnapshot(t.Context(), supportID, Actor{}, history, json.RawMessage(raw), "现在呢", nil)
		if !errors.Is(err, ErrInvalidRequest) || len(model.requests) != 0 {
			t.Fatalf("snapshot %q made %d model calls, err %v", raw, len(model.requests), err)
		}
	}
	snapshot := json.RawMessage(`{"role":"buyer","id":9007199254740993}`)
	result, err := runtime.RunWithSnapshot(t.Context(), supportID, Actor{}, history, snapshot, "现在呢", nil)
	if err != nil {
		t.Fatal(err)
	}
	messages := model.requests[0].Messages
	if len(messages) != 4 || !bytes.Equal(messages[1], history[0]) || !bytes.Equal(messages[2], llm.NewUserMessage(string(snapshot))) ||
		contentOf(t, messages[3]) != "现在呢" {
		t.Fatalf("model messages %s", messages)
	}
	if len(result.NewMessages) != 2 || !bytes.Equal(result.NewMessages[0], messages[3]) || contentOf(t, result.NewMessages[1]) != "已核对" {
		t.Fatalf("new messages %s", result.NewMessages)
	}
}
