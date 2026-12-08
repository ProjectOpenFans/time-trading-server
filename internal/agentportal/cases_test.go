package agentportal

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/sellerprofile"
)

func TestFixedCaseWorkspaceAndSelection(t *testing.T) {
	p := openPortal(t, filepath.Join("..", "agent"), nil)
	raw := api(t, p, "GET", "/api/workspace", nil, 200)
	var w inventory
	if err := json.Unmarshal(raw, &w); err != nil || len(w.Cases) != 5 || len(w.Terms) == 0 || w.SkillTool.Name != "read_skill" {
		t.Fatal(err, w.Cases)
	}
	for _, c := range w.Cases {
		if c.Question == "" || c.Title == "" || c.SceneID == "" {
			t.Fatal(c)
		}
	}
	if bytes.Contains(raw, []byte(`"snapshot":`)) || bytes.Contains(raw, []byte(`"tool_results":`)) || bytes.Contains(raw, []byte("产品设计作品集评审")) {
		t.Fatal("workspace metadata contains the private sample snapshot")
	}
	for _, setup := range []chatSetup{
		{SceneID: "buy-request-editor", CaseID: "missing"},
		{SceneID: "seller-profile-editor", CaseID: "confirmed-budget"},
		{SceneID: "buy-request-editor", CaseID: "confirmed-budget", Selections: map[string][]string{"get_target_seller": {"有定向卖家"}}},
	} {
		api(t, p, "POST", "/api/conversations", setup, 400)
	}
	doc, _ := w.scene("buy-request-editor")
	doc.Config, _ = setJSONField(doc.Config, "input", map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false})
	api(t, p, "POST", "/api/conversations", chatSetup{SceneID: doc.ID, Scene: &doc, CaseID: "confirmed-budget"}, 400)
}

func TestFixedCaseRequiresMatchingSourceData(t *testing.T) {
	for _, tc := range []struct {
		id, field, value string
	}{
		{"target-seller", "tool_results", `{"get_target_seller":{"target_seller":{"user_id":7}}}`},
		{"saved-and-staged", "tool_results", `{"get_my_availability":{"availabilities":[]}}`},
		{"private-title", "clock", `"2026-12-10T10:00:00+08:00"`},
	} {
		t.Run(tc.id, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "agent", "portal", "cases", tc.id+".json"))
			if err != nil {
				t.Fatal(err)
			}
			raw, err = setJSONField(raw, tc.field, json.RawMessage(tc.value))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := readCase(tc.id, raw); err == nil {
				t.Fatal("accepted inconsistent business data", tc.field)
			}
		})
	}
}

func checkCaseSnapshot(t *testing.T, caseID string, raw json.RawMessage) {
	t.Helper()
	var message struct{ Role, Content string }
	if err := json.Unmarshal(raw, &message); err != nil || message.Role != "user" {
		t.Fatal("snapshot role", err)
	}
	var facts struct {
		State      []struct{ Data json.RawMessage } `json:"current_state"`
		Contract   booking.Contract
		Draft      booking.ContractTerms `json:"private_draft"`
		ServerTime time.Time             `json:"server_time"`
		Role       string
	}
	if err := json.Unmarshal([]byte(message.Content), &facts); err != nil {
		t.Fatal(err)
	}
	if !facts.ServerTime.Equal(time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)) {
		t.Fatal("snapshot clock", facts.ServerTime)
	}
	switch caseID {
	case "confirmed-budget":
		var e buyrequest.Editor
		if len(facts.State) != 1 || json.Unmarshal(facts.State[0].Data, &e) != nil || e.Pricing.ExpectedTotalPriceCents == nil ||
			*e.Pricing.ExpectedTotalPriceCents != 50000 || !e.Pricing.Confirmed {
			t.Fatal(message.Content)
		}
	case "preview-slot", "saved-and-staged":
		var e sellerprofile.Editor
		if len(facts.State) != 1 || json.Unmarshal(facts.State[0].Data, &e) != nil || e.Current.Availabilities != nil || e.Current.DateOverrides != nil ||
			len(e.Preview.Availabilities) != 1 || e.Preview.Availabilities[0].ID >= 0 || e.Pending == nil {
			t.Fatal(message.Content)
		}
		if caseID == "saved-and-staged" && !e.Preview.Availabilities[0].StartAt.Equal(facts.ServerTime.Add(28*time.Hour)) {
			t.Fatal("missing staged afternoon slot", e.Preview)
		}
	case "target-seller":
		var e buyrequest.Editor
		if len(facts.State) != 1 || json.Unmarshal(facts.State[0].Data, &e) != nil || e.TargetUserID == nil ||
			e.Pricing.HourlyRateCents == nil || *e.Pricing.HourlyRateCents != 16000 || e.Pricing.RateSource != "buyer" ||
			e.TimeSelection.Target != nil || bytes.Contains(facts.State[0].Data, []byte(`"available_slots"`)) {
			t.Fatal(message.Content)
		}
	case "private-title":
		if facts.Role != "buyer" || len(facts.Contract.Versions) != 1 || facts.Contract.Versions[0].Terms.Title != "作品集交流" || facts.Draft.Title != "产品设计作品集评审" {
			t.Fatal(message.Content)
		}
	}
}

func TestFixedCaseRepeatsWithBusinessTools(t *testing.T) {
	for _, tc := range []struct {
		scene, id, output string
		toolArgs          map[string]string
	}{
		{"buy-request-editor", "confirmed-budget", `{"reply":"试算完成","pricing":{"expected_total_price_cents":90000}}`,
			map[string]string{"get_target_seller": "{}", "preview_buy_pricing": `{"duration_minutes":30}`}},
		{"seller-profile-editor", "preview-slot", `{"reply":"建议新增标签","tag_changes":{"add":["瑜伽"]}}`,
			map[string]string{"get_my_availability": "{}"}},
		{"seller-profile-editor", "saved-and-staged", `{"reply":"已核对公开和暂存时段。"}`, map[string]string{"get_my_availability": "{}"}},
		{"buy-request-editor", "target-seller", `{"reply":"已核对卖家的时价和空档。"}`, map[string]string{"get_target_seller": "{}", "preview_buy_pricing": `{"duration_minutes":30}`}},
		{"booking-negotiation", "private-title", `{"reply":"建议改写标题","changes":{"title":"本轮建议的标题"}}`, nil},
	} {
		t.Run(tc.id, func(t *testing.T) {
			var requests []llm.Request
			model := modelFunc(func(_ context.Context, req llm.Request) (llm.Result, error) {
				role, _ := lastMessage(req)
				if role == "user" {
					requests = append(requests, req)
					var calls []llm.ToolCall
					for _, tool := range req.Tools {
						if tool.Function.Name == "get_current_time" {
							t.Fatal("default business turn advertised a second clock")
						}
						if args, ok := tc.toolArgs[tool.Function.Name]; ok {
							var call llm.ToolCall
							call.ID, call.Type = tool.Function.Name, "function"
							call.Function.Name, call.Function.Arguments = tool.Function.Name, args
							calls = append(calls, call)
						}
					}
					if len(calls) != len(tc.toolArgs) {
						t.Fatalf("missing tools in %s", tc.scene)
					}
					if len(calls) > 0 {
						raw, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": calls})
						return llm.Result{Choices: []llm.Choice{{FinishReason: llm.FinishToolCalls, Message: raw}}}, nil
					}
				}
				return answer(tc.output), nil
			})
			p := openPortal(t, filepath.Join("..", "agent"), model)
			w := list(t, p)
			doc, _ := w.scene(tc.scene)
			doc.Prompt = "请使用本次未保存的草稿。"
			id, _ := createChat(t, p, chatSetup{SceneID: tc.scene, Scene: &doc, CaseID: tc.id})
			for _, question := range []string{"第一次问法", "换一个问法"} {
				got := turn(t, p, id, question)
				results := map[string]json.RawMessage{}
				for _, step := range got.Steps {
					if step.Kind == "tool_call" {
						if step.Sample != "" || step.Status != "ok" {
							t.Fatal(step)
						}
						results[step.Name] = step.Result
					}
				}
				if len(results) != len(tc.toolArgs) {
					t.Fatal(results)
				}
				if raw, ok := results["preview_buy_pricing"]; ok {
					wantTotal, wantRate := int64(50000), int64(100000)
					if tc.id == "target-seller" {
						wantTotal, wantRate = 8000, 16000
					}
					var pricing buyrequest.Pricing
					if json.Unmarshal(raw, &pricing) != nil || pricing.ExpectedTotalPriceCents == nil || *pricing.ExpectedTotalPriceCents != wantTotal ||
						pricing.HourlyRateCents == nil || *pricing.HourlyRateCents != wantRate || pricing.Confirmed {
						t.Fatal(string(raw))
					}
				}
				if raw, ok := results["get_target_seller"]; ok {
					var lookup struct {
						Target *buyrequest.TargetSeller `json:"target_seller"`
					}
					if err := json.Unmarshal(raw, &lookup); err != nil {
						t.Fatal(err)
					}
					if tc.id == "confirmed-budget" && string(raw) != `{"target_seller":null}` {
						t.Fatal(string(raw))
					}
					if tc.id == "target-seller" {
						seller := lookup.Target
						if seller == nil || seller.UserID != 1 || seller.Nickname != "小邱" || seller.HourlyRateCents == nil || *seller.HourlyRateCents != 12300 ||
							len(seller.AvailableSlots) != 1 || !seller.AvailableSlots[0].StartAt.Equal(time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC)) {
							t.Fatal(string(raw))
						}
					}
				}
				if raw, ok := results["get_my_availability"]; ok {
					var rules calendar.Rules
					if json.Unmarshal(raw, &rules) != nil || rules.Availabilities == nil || rules.DateOverrides == nil {
						t.Fatal(string(raw))
					}
					if tc.id == "preview-slot" && len(rules.Availabilities) != 0 {
						t.Fatal(string(raw))
					}
					if tc.id == "saved-and-staged" && (len(rules.Availabilities) != 1 || rules.Availabilities[0].ID <= 0 ||
						!rules.Availabilities[0].StartAt.Equal(time.Date(2026, 12, 9, 2, 0, 0, 0, time.UTC))) {
						t.Fatal(string(raw))
					}
				}
				req := requests[len(requests)-1]
				if _, text := lastMessage(req); text != question {
					t.Fatal(text)
				}
				if !strings.Contains(string(req.Messages[0]), doc.Prompt) || len(req.Messages) < 5 {
					t.Fatal("missing draft prompt or business history")
				}
				checkCaseSnapshot(t, tc.id, req.Messages[len(req.Messages)-2])
				for _, h := range req.Messages[1 : len(req.Messages)-2] {
					var m struct{ Content string }
					var history struct {
						ID int64 `json:"message_id"`
					}
					if json.Unmarshal(h, &m) != nil || json.Unmarshal([]byte(m.Content), &history) != nil || history.ID == 0 {
						t.Fatalf("unexpected replayed snapshot or model output: %s", h)
					}
				}
			}
			if len(requests) != 2 || !reflect.DeepEqual(requests[0].Messages[:len(requests[0].Messages)-1], requests[1].Messages[:len(requests[1].Messages)-1]) {
				t.Fatal("the second attempt changed the starting turn")
			}
		})
	}
}

func TestSingleTurnDraftKeepsCurrentSnapshot(t *testing.T) {
	p := openPortal(t, filepath.Join("..", "agent"), modelFunc(func(_ context.Context, req llm.Request) (llm.Result, error) {
		if len(req.Messages) != 3 {
			t.Fatalf("single turn has %d messages", len(req.Messages))
		}
		checkCaseSnapshot(t, "confirmed-budget", req.Messages[1])
		return answer(`{"reply":"已核对。"}`), nil
	}))
	w := list(t, p)
	doc, _ := w.scene("buy-request-editor")
	doc.Config, _ = setJSONField(doc.Config, "single_turn", true)
	id, _ := createChat(t, p, chatSetup{SceneID: doc.ID, Scene: &doc, CaseID: "confirmed-budget"})
	turn(t, p, id, "预算是多少")
	turn(t, p, id, "是否已经确认")
}
