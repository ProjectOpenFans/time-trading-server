package conversation

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/testfixture"
)

var updatePortalCases = flag.Bool("update-portal-cases", false, "refresh the Agent Portal business-turn fixtures")

type portalCaseFixture struct {
	SceneID     string                     `json:"scene_id"`
	Title       string                     `json:"title"`
	Question    string                     `json:"question"`
	Clock       time.Time                  `json:"clock"`
	UserID      int64                      `json:"user_id"`
	History     []json.RawMessage          `json:"history"`
	Snapshot    json.RawMessage            `json:"snapshot"`
	ToolResults map[string]json.RawMessage `json:"tool_results,omitempty"`
}

type requestTerms map[string][]map[string]any

func (seen requestTerms) record(t *testing.T, req llm.Request) {
	t.Helper()
	for _, raw := range req.Messages {
		var message map[string]any
		if err := json.Unmarshal(raw, &message); err != nil {
			t.Fatal(err)
		}
		seen["message"] = append(seen["message"], message)
		if message["role"] == "tool" || message["tool_calls"] != nil {
			seen["tool_message"] = append(seen["tool_message"], message)
		}
	}
	role, _ := readModelMessage(t, req.Messages[len(req.Messages)-1])
	if role != "user" {
		return
	}
	for i, raw := range req.Messages[1 : len(req.Messages)-1] {
		_, content := readModelMessage(t, raw)
		var fields map[string]any
		if err := json.Unmarshal([]byte(content), &fields); err != nil {
			t.Fatal(err)
		}
		source := "history"
		if i == len(req.Messages)-3 {
			source = "state"
		}
		seen[source] = append(seen[source], fields)
	}
}

func requestLookup(t *testing.T, name string) llm.Result {
	t.Helper()
	call := llm.ToolCall{ID: name, Type: "function"}
	call.Function.Name, call.Function.Arguments = name, "{}"
	raw, err := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []llm.ToolCall{call}})
	if err != nil {
		t.Fatal(err)
	}
	return llm.Result{Choices: []llm.Choice{{FinishReason: llm.FinishToolCalls, Message: raw}}}
}

func (seen requestTerms) capture(t *testing.T, s *Service, a Actor, room int64, c portalCaseFixture, draft *DraftContext) llm.Request {
	t.Helper()
	var requests []llm.Request
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, func() time.Time { return c.Clock }))
	if err != nil {
		t.Fatal(err)
	}
	lookup := map[string]string{"buy-request-editor": "get_target_seller", "seller-profile-editor": "get_my_availability"}[c.SceneID]
	model := chatModel(func(_ context.Context, req llm.Request) (llm.Result, error) {
		seen.record(t, req)
		requests = append(requests, req)
		if lookup != "" {
			if len(requests) == 1 {
				return requestLookup(t, lookup), nil
			}
			role, content := readModelMessage(t, req.Messages[len(req.Messages)-1])
			if role != "tool" || !llm.ValidJSONObject([]byte(content)) {
				t.Fatalf("missing business result for %s: %s", lookup, content)
			}
			c.ToolResults[lookup] = json.RawMessage(content)
		}
		return modelAnswer(`{"reply":"已核对。"}`), nil
	})
	s.UseAgents(agent.NewRuntime(catalog, model))
	res, err := s.Send(t.Context(), a, room, SendInput{ClientMessageID: "case-question", Text: c.Question, DraftContext: draft})
	if err != nil || res.Reply == nil || len(requests) == 0 {
		t.Fatalf("%s: reply=%v err=%v", c.SceneID, res.Reply, err)
	}
	return requests[0]
}

func seedCaseHistory(t *testing.T, s *Service, a Actor, id int64, question, answer string) {
	t.Helper()
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) { return modelAnswer(answer), nil })
	sendTurn(t, s, a, id, "before", question)
}

func captureBudget(t *testing.T, c portalCaseFixture, seen requestTerms) (Actor, llm.Request) {
	s, db, buyer := conversationDB(t)
	s.now = func() time.Time { return c.Clock }
	s.requests = buyrequest.NewServiceWithClock(db, calendar.NewServiceWithClock(db, s.now), s.now)
	id := openChat(t, s, buyer, BuyRequest).Conversation.ID
	if _, err := db.Exec("UPDATE buy_requests SET created_at=?,updated_at=?", c.Clock.Unix(), c.Clock.Unix()); err != nil {
		t.Fatal(err)
	}
	seedCaseHistory(t, s, buyer, id, "预算可以在面板填写吗？", `{"reply":"可以，在价格面板填写后可以点击确认。"}`)
	act(t, s, buyer, id, "budget", "edit_pricing", `{"expected_total_price_cents":50000}`)
	act(t, s, buyer, id, "confirm", "confirm_pricing", `{}`)
	return buyer, seen.capture(t, s, buyer, id, c, nil)
}

func capturePreview(t *testing.T, c portalCaseFixture, seen requestTerms) (Actor, llm.Request) {
	s, _, seller, id := setupSeller(t)
	s.now = func() time.Time { return c.Clock }
	start := c.Clock.Add(24 * time.Hour)
	answer := fmt.Sprintf(`{"reply":"已暂存这段时间。","availability_changes":[{"op":"add","start_at":%q,"end_at":%q}]}`, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339))
	seedCaseHistory(t, s, seller, id, "帮我暂存明天上午十点到十一点。", answer)
	return seller, seen.capture(t, s, seller, id, c, nil)
}

func captureSavedAndStaged(t *testing.T, c portalCaseFixture, seen requestTerms) (Actor, llm.Request) {
	t.Helper()
	s, db, seller, id := setupSeller(t)
	s.now = func() time.Time { return c.Clock }
	cal := calendar.NewServiceWithClock(db, s.now)
	publicStart := c.Clock.Add(24 * time.Hour)
	public, err := cal.Create(t.Context(), seller.UserID, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: publicStart, EndAt: publicStart.Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	staged := publicStart.Add(4 * time.Hour)
	answer := fmt.Sprintf(`{"reply":"上午时段已在预览中替换为下午时段，等待保存。","availability_changes":[{"op":"remove","id":%d},{"op":"add","start_at":%q,"end_at":%q}]}`,
		public.ID, staged.Format(time.RFC3339), staged.Add(time.Hour).Format(time.RFC3339))
	seedCaseHistory(t, s, seller, id, "把明天上午十点的时段换成下午两点到三点，先暂存。", answer)
	return seller, seen.capture(t, s, seller, id, c, nil)
}

func captureTargetSeller(t *testing.T, c portalCaseFixture, seen requestTerms) (Actor, llm.Request) {
	t.Helper()
	s, db, seller, _ := setupSeller(t)
	s.now = func() time.Time { return c.Clock }
	cal := calendar.NewServiceWithClock(db, s.now)
	s.requests = buyrequest.NewServiceWithClock(db, cal, s.now)
	start := c.Clock.Add(24 * time.Hour)
	if _, err := cal.Create(t.Context(), seller.UserID, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(2 * time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	var buyer Actor
	if err := db.QueryRow("INSERT INTO users(email,password_hash,created_at,updated_at) VALUES('case-buyer@example.test','test',1,1) RETURNING id").Scan(&buyer.UserID); err != nil {
		t.Fatal(err)
	}
	id := openChat(t, s, buyer, BuyRequest).Conversation.ID
	if _, err := db.Exec("UPDATE buy_requests SET created_at=?,updated_at=? WHERE buyer_id=?", c.Clock.Unix(), c.Clock.Unix(), buyer.UserID); err != nil {
		t.Fatal(err)
	}
	act(t, s, buyer, id, "select-target", "edit_draft", fmt.Sprintf(`{"target_user_id":%d}`, seller.UserID))
	act(t, s, buyer, id, "offer-rate", "edit_pricing", `{"hourly_rate_cents":16000}`)
	seedCaseHistory(t, s, buyer, id, "我想约这位卖家聊摄影。", `{"reply":"已记下，你可以再核对时价和空档。"}`)
	return buyer, seen.capture(t, s, buyer, id, c, nil)
}

func captureTitles(t *testing.T, c portalCaseFixture, seen requestTerms) (Actor, llm.Request) {
	s, db, buyer := conversationDB(t)
	s.now = func() time.Time { return c.Clock }
	ctx := t.Context()
	var seller Actor
	if err := db.QueryRow("INSERT INTO users(email,password_hash,created_at,updated_at) VALUES('seller@example.test','test',1,1) RETURNING id").Scan(&seller.UserID); err != nil {
		t.Fatal(err)
	}
	id, err := testfixture.Booking(ctx, db, buyer.UserID, seller.UserID, nil, c.Clock.Add(48*time.Hour), c.Clock.Add(49*time.Hour), c.Clock, "作品集交流")
	if err != nil {
		t.Fatal(err)
	}
	s.bookings = booking.NewServiceWithClock(db, calendar.NewServiceWithClock(db, s.now), s.now)
	b, err := s.bookings.Get(ctx, buyer.UserID, id)
	if err != nil {
		t.Fatal(err)
	}
	room := b.Detail(buyer.UserID).NegotiationConversationID
	peerRoom := b.Detail(seller.UserID).NegotiationConversationID
	draft := func(title string) *DraftContext {
		raw, _ := json.Marshal(title)
		return &DraftContext{1, booking.DraftChanges{"title": raw}}
	}
	peer := "卖家仅自己可见的标题"
	if _, err := s.Send(ctx, seller, peerRoom, SendInput{ClientMessageID: "peer", Text: peer, DraftContext: draft(peer)}); err != nil {
		t.Fatal(err)
	}
	seedCaseHistory(t, s, buyer, room, "我能先改自己的草稿吗？", `{"reply":"可以，发出新版后对方才能看到。"}`)
	req := seen.capture(t, s, buyer, room, c, draft("产品设计作品集评审"))
	for _, raw := range req.Messages {
		if strings.Contains(string(raw), peer) {
			t.Fatal("对方房间的内容进入了谈判请求")
		}
	}
	return buyer, req
}

func captureDelayedEdits(t *testing.T, byScene map[string]requestTerms) {
	s, db, seller, sellerRoom := setupSeller(t)
	var buyer Actor
	if err := db.QueryRow("INSERT INTO users(email,password_hash,created_at,updated_at) VALUES('other@example.test','test',1,1) RETURNING id").Scan(&buyer.UserID); err != nil {
		t.Fatal(err)
	}
	buyerRoom := openChat(t, s, buyer, BuyRequest).Conversation.ID
	start := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Hour)
	weekly := fmt.Sprintf(`{"availability_changes":[{"op":"add","start_at":%q,"end_at":%q,"repeat":"weekly"}]}`, start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339))
	for _, tc := range []struct {
		scene        string
		actor        Actor
		room         int64
		action, data string
	}{
		{"buy-request-editor", buyer, buyerRoom, "edit_draft", fmt.Sprintf(`{"target_user_id":%d}`, seller.UserID)},
		{"seller-profile-editor", seller, sellerRoom, "edit_seller_preview", weekly},
	} {
		calls := 0
		connectModel(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
			byScene[tc.scene].record(t, req)
			calls++
			if calls == 1 {
				act(t, s, tc.actor, tc.room, "later-edit", tc.action, tc.data)
			}
			return modelAnswer(`{"reply":"已核对最新面板。"}`), nil
		})
		res := sendTurn(t, s, tc.actor, tc.room, "slow", "请核对面板")
		states := byScene[tc.scene]["state"]
		if calls != 2 || states[len(states)-1]["responding_to_message_id"] != float64(res.Message.ID) {
			t.Errorf("%s · state · responding_to_message_id 应指向较早发言 %d（收到 %d 次模型请求）", tc.scene, res.Message.ID, calls)
		}
	}
}

func hasTerm(root map[string]any, path string) bool {
	var value any = root
	for _, part := range strings.Split(path, ".") {
		key, first := strings.CutSuffix(part, "[0]")
		fields, _ := value.(map[string]any)
		var ok bool
		if value, ok = fields[key]; !ok {
			return false
		}
		if first {
			items, _ := value.([]any)
			if len(items) == 0 {
				return false
			}
			value = items[0]
		}
	}
	return true
}

func TestPortalReferenceMatchesBusinessRequests(t *testing.T) {
	dir := filepath.Join("..", "agent", "portal")
	byScene := map[string]requestTerms{}
	hasTools := map[string]bool{}
	cases := []struct {
		id, scene string
		capture   func(*testing.T, portalCaseFixture, requestTerms) (Actor, llm.Request)
	}{
		{"confirmed-budget", "buy-request-editor", captureBudget},
		{"preview-slot", "seller-profile-editor", capturePreview},
		{"saved-and-staged", "seller-profile-editor", captureSavedAndStaged},
		{"target-seller", "buy-request-editor", captureTargetSeller},
		{"private-title", "booking-negotiation", captureTitles},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			name := filepath.Join(dir, "cases", tc.id+".json")
			raw, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			var c portalCaseFixture
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatal(err)
			}
			if c.SceneID != tc.scene {
				t.Fatalf("case scene %q, want %q", c.SceneID, tc.scene)
			}
			seen := byScene[c.SceneID]
			if seen == nil {
				seen = requestTerms{}
				byScene[c.SceneID] = seen
			}
			c.ToolResults = make(map[string]json.RawMessage)
			actor, req := tc.capture(t, c, seen)
			hasTools[c.SceneID] = len(req.Tools) != 0
			role, content := readModelMessage(t, req.Messages[len(req.Messages)-2])
			if role != "user" {
				t.Fatal("missing business snapshot")
			}
			c.UserID, c.History, c.Snapshot = actor.UserID, req.Messages[1:len(req.Messages)-2], json.RawMessage(content)
			actual, err := json.MarshalIndent(c, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if *updatePortalCases {
				if err := os.WriteFile(name, append(actual, '\n'), 0644); err != nil {
					t.Fatal(err)
				}
			} else {
				requireJSON(t, actual, string(raw))
			}
		})
	}
	if t.Failed() || len(byScene) != 3 {
		return
	}
	captureDelayedEdits(t, byScene)
	var groups []struct {
		Source string
		Scenes []string
		Terms  []struct{ Path, Title, Description string }
	}
	raw, err := os.ReadFile(filepath.Join(dir, "terms.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &groups); err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		scenes := g.Scenes
		if len(scenes) == 0 {
			scenes = slices.Sorted(maps.Keys(byScene))
		}
		for _, scene := range scenes {
			if g.Source == "tool_message" && !hasTools[scene] {
				continue
			}
			for _, term := range g.Terms {
				found := slices.ContainsFunc(byScene[scene][g.Source], func(m map[string]any) bool { return hasTerm(m, term.Path) })
				if !found || term.Title == "" || term.Description == "" {
					t.Errorf("%s · %s · %s 缺少中文释义或在真实请求中找不到此路径", scene, g.Source, term.Path)
				}
			}
		}
	}
}
