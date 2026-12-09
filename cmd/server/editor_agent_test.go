package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"time-trading-server/internal/conversation"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/sqlite"
)

func TestBusinessAgentHTTPRetryWithTools(t *testing.T) {
	var calls atomic.Int32
	var formID atomic.Int64
	var explanations atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req llm.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		raw, err := json.Marshal(req.Messages)
		if err != nil {
			t.Error(err)
			return
		}
		all := string(raw)
		var message struct{ Role, Content string }
		if len(req.Tools) == 0 {
			if len(req.Messages) != 2 || json.Unmarshal(req.Messages[1], &message) != nil || !strings.Contains(message.Content, "周末交流") {
				t.Error("missing committed edit in explanation", message.Content)
			}
			explanations.Add(1)
			fmt.Fprint(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"{\"reply\":\"周末交流这个标题已经保存。\"}"}}]}`)
			return
		}
		var entry struct {
			ID     int64 `json:"message_id"`
			Update struct {
				Object, Actor, Action string
				Changes               struct{ Title struct{ To string } }
			} `json:"state_update"`
		}
		if len(req.Messages) < 2 || json.Unmarshal(req.Messages[1], &message) != nil || message.Role != "user" ||
			json.Unmarshal([]byte(message.Content), &entry) != nil || entry.ID != formID.Load() || entry.Update.Object != "buy_request" ||
			entry.Update.Actor != "user" || entry.Update.Action != "edit_draft" || entry.Update.Changes.Title.To != "周末交流" ||
			strings.Count(all, "预算五百元") != 1 || !strings.Contains(all, "买家经纪人") {
			t.Errorf("missing history or duplicate input in %s", all)
			return
		}
		switch calls.Add(1) {
		case 1:
			http.Error(w, "temporary", 503)
		case 2:
			fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"sel","type":"function","function":{"name":"get_target_seller","arguments":"{}"}},{"id":"price","type":"function","function":{"name":"preview_buy_pricing","arguments":"{\u0022expected_total_price_cents\u0022:50000}"}}]}}]}`)
		default:
			if !strings.Contains(all, "target_seller") || !strings.Contains(all, "50000") || req.ResponseFormat.Type != "json_object" {
				t.Error(all)
			}
			raw, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": `{"reply":"预算已写入","pricing":{"expected_total_price_cents":50000}}`}}}})
			w.Write(raw)
		}
	}))
	defer upstream.Close()
	t.Setenv("LLM_BASE_URL", upstream.URL)
	t.Setenv("LLM_API_KEY", "local-test")
	for _, console := range []bool{false, true} {
		calls.Store(0)
		explanations.Store(0)
		err := sqlite.WithMemory(t.Context(), func(db *sql.DB) error {
			h, err := newHandler(t.Context(), db, false, console, nil)
			if err != nil {
				return err
			}
			if calls.Load() != 0 || explanations.Load() != 0 {
				return fmt.Errorf("startup called upstream")
			}
			d := serverRequest(t.Context(), h, "POST", "/api/conversations", `{"scene":"buy_request"}`, nil)
			var detail conversation.Detail
			if err := json.Unmarshal(d.Body.Bytes(), &detail); err != nil {
				return err
			}
			guest := d.Result().Cookies()[0]
			path := fmt.Sprintf("/api/conversations/%d", detail.Conversation.ID)
			edited := serverRequest(t.Context(), h, "POST", path+"/actions", `{"client_action_id":"form","action":"edit_draft","data":{"title":"周末交流"}}`, guest)
			if edited.Code != 200 {
				return fmt.Errorf("action: %s", edited.Body)
			}
			var form conversation.ActionResult
			if err := json.Unmarshal(edited.Body.Bytes(), &form); err != nil || form.Message.ID == 0 || form.Reply == nil || form.Reply.Text != "周末交流这个标题已经保存。" || explanations.Load() != 1 {
				return fmt.Errorf("action message: %s", edited.Body)
			}
			formID.Store(form.Message.ID)
			sent := serverRequest(t.Context(), h, "POST", path+"/messages", `{"client_message_id":"first","text":"预算五百元"}`, guest)
			var result conversation.SendResult
			if err := json.Unmarshal(sent.Body.Bytes(), &result); err != nil || result.Reply != nil || result.Message.ID == 0 || result.Feedback == "" {
				return fmt.Errorf("failed turn: %s", sent.Body)
			}
			retry := fmt.Sprintf("%s/messages/%d/retry", path, result.Message.ID)
			for range 2 {
				got := serverRequest(t.Context(), h, "POST", retry, "", guest)
				if err := json.Unmarshal(got.Body.Bytes(), &result); err != nil || result.Reply == nil || len(result.Reply.Cards) != 1 || result.Reply.Cards[0].Type != "pricing" {
					return fmt.Errorf("retry: %s", got.Body)
				}
			}
			if calls.Load() != 3 {
				return fmt.Errorf("model called %d times", calls.Load())
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
