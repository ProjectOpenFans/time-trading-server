package agentportal

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"time-trading-server/internal/llm"
)

func TestCasePreviewMatchesFirstModelRequest(t *testing.T) {
	for _, tc := range []struct {
		scene, id  string
		singleTurn bool
	}{
		{"buy-request-editor", "confirmed-budget", false},
		{"buy-request-editor", "target-seller", false},
		{"seller-profile-editor", "preview-slot", false},
		{"seller-profile-editor", "saved-and-staged", false},
		{"booking-negotiation", "private-title", false},
		{"buy-request-editor", "confirmed-budget", true},
	} {
		name := tc.id
		if tc.singleTurn {
			name += "/single_turn"
		}
		t.Run(name, func(t *testing.T) {
			var requests []llm.Request
			p := openPortal(t, filepath.Join("..", "agent"), modelFunc(func(_ context.Context, req llm.Request) (llm.Result, error) {
				requests = append(requests, req)
				return answer(`{"reply":"已核对。"}`), nil
			}))
			w := list(t, p)
			doc, _ := w.scene(tc.scene)
			var err error
			doc.Config, err = setJSONField(doc.Config, "single_turn", tc.singleTurn)
			if err != nil {
				t.Fatal(err)
			}
			var chat struct {
				ID     string
				System string
				Case   struct {
					ID       string
					History  []json.RawMessage
					Snapshot json.RawMessage
				}
			}
			raw := api(t, p, "POST", "/api/conversations", chatSetup{SceneID: tc.scene, Scene: &doc, CaseID: tc.id}, 201)
			if err := json.Unmarshal(raw, &chat); err != nil || chat.Case.ID != tc.id || len(requests) != 0 || bytes.Contains(raw, []byte(`"tool_results":`)) {
				t.Fatalf("start %s, model calls %d, err %v", raw, len(requests), err)
			}
			history := chat.Case.History
			if history == nil || (len(history) == 0) != tc.singleTurn {
				t.Fatalf("single_turn %t, preview history %s", tc.singleTurn, history)
			}
			snapshot := llm.NewUserMessage(string(chat.Case.Snapshot))
			checkCaseSnapshot(t, tc.id, snapshot)
			turn(t, p, chat.ID, "请核对本轮")
			if len(requests) != 1 {
				t.Fatalf("got %d model calls", len(requests))
			}
			messages := requests[0].Messages
			var first struct{ Role, Content string }
			if err := json.Unmarshal(messages[0], &first); err != nil || first.Role != "system" || first.Content != chat.System {
				t.Fatal("system preview differs from the first model request", err)
			}
			if strings.Contains(chat.System, "responding_to_message_id") != (tc.scene != "booking-negotiation") {
				t.Fatal("editor history protocol does not match the selected case")
			}
			for _, tool := range requests[0].Tools {
				i := slices.IndexFunc(w.Tools, func(doc toolDoc) bool { return doc.Name == tool.Function.Name })
				if i < 0 || w.Tools[i].Description != tool.Function.Description || tool.Function.Description == "" || strings.Contains(chat.System, tool.Function.Description) {
					t.Fatalf("expected %s description in the tool definition only", tool.Function.Name)
				}
			}
			if len(messages) != len(history)+3 || !bytes.Equal(messages[len(messages)-2], snapshot) {
				t.Fatalf("request differs from preview: %s", messages)
			}
			sent, err := json.Marshal(messages[1 : len(messages)-2])
			if err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(history)
			if err != nil || !bytes.Equal(sent, want) {
				t.Fatalf("sent history %s, preview %s, err %v", sent, want, err)
			}
		})
	}
}

func TestFreeTrialOmitsCasePreview(t *testing.T) {
	p := openPortal(t, filepath.Join("..", "agent"), nil)
	w := list(t, p)
	for _, id := range []string{"booking-negotiation", "buy-request-editor", "seller-profile-editor"} {
		doc, _ := w.scene(id)
		doc.Config, _ = setJSONField(doc.Config, "tools", []string{})
		raw := api(t, p, "POST", "/api/conversations", chatSetup{SceneID: id, Scene: &doc}, 201)
		var response struct {
			Case   json.RawMessage
			System string
		}
		if err := json.Unmarshal(raw, &response); err != nil || response.Case != nil || strings.Contains(response.System, "responding_to_message_id") {
			t.Fatalf("free trial %s, err %v", raw, err)
		}
	}
}
