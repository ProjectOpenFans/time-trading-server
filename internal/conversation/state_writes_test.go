package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/sellerprofile"
)

func TestBudgetUpdateAcrossWritePaths(t *testing.T) {
	for _, path := range []string{"panel", "agent", "patch"} {
		t.Run(path, func(t *testing.T) {
			s, _, a := conversationDB(t)
			ctx := t.Context()
			d := openChat(t, s, a, BuyRequest)
			id := d.Conversation.ID
			base := act(t, s, a, id, "base", "confirm_pricing", `{"duration_minutes":120,"expected_total_price_cents":50000}`)
			actor := "user"
			var changeID int64
			switch path {
			case "panel":
				form := act(t, s, a, id, "new", "edit_draft", `{"expected_total_price_cents":80000}`)
				changeID = form.Message.ID
				again := act(t, s, a, id, "new", "edit_draft", `{"expected_total_price_cents":80000}`)
				if again.Message.ID != changeID || form.Message.Cards[0].Type != "action_result" {
					t.Fatal(again.Message)
				}
				act(t, s, a, id, "same", "edit_pricing", `{"expected_total_price_cents":80000}`)
			case "agent":
				actor = "agent"
				connectModel(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
					if len(req.Messages) != 5 {
						t.Fatalf("first chat after confirmation: %d messages", len(req.Messages))
					}
					requireUpdate(t, req.Messages[1], base.Message.ID, BuyRequest, "user", "confirm_pricing")
					return modelAnswer(`{"reply":"预算已改。","pricing":{"expected_total_price_cents":80000}}`), nil
				})
				res := sendTurn(t, s, a, id, "new", "改成 800 元")
				changeID = res.Reply.ID
				again, err := s.Retry(ctx, a, id, res.Message.ID)
				if err != nil || again.Reply == nil || again.Reply.ID != changeID || res.Reply.Cards[0].Type != "pricing" {
					t.Fatal(again.Reply, err)
				}
			case "patch":
				before, err := s.Get(ctx, a, id)
				if err != nil {
					t.Fatal(err)
				}
				beforeCount := messageCount(t, s, id)
				for range 2 {
					_, err := s.requests.Update(ctx, buyrequest.Owner{UserID: a.UserID}, draftCard(t, d.PinnedCards).ID,
						buyrequest.Patch{ExpectedTotalPriceCents: buyrequest.Set(new(int64(80000)))})
					if err != nil {
						t.Fatal(err)
					}
				}
				list, err := s.List(ctx, a, ListFilter{Limit: 1})
				if err != nil || len(list.Items) != 1 || list.Items[0] != before.Conversation {
					t.Fatal("internal edit changed conversation preview or activity", list, err)
				}
				if after := messageCount(t, s, id); after != beforeCount {
					t.Fatalf("off-page edit changed message total from %d to %d", beforeCount, after)
				}
				page, err := s.Messages(ctx, a, id, MessageFilter{AfterID: &base.Reply.ID, Limit: 1})
				if err != nil || page.HasMore || len(page.Items) != 0 {
					t.Fatal(page, err)
				}
				latest, err := s.Get(ctx, a, id)
				if err != nil {
					t.Fatal(err)
				}
				budget := draftCard(t, latest.PinnedCards).ExpectedTotalPriceCents
				if budget == nil || *budget != 80000 {
					t.Fatal("draft budget", budget)
				}
				stale := ActionInput{"publish", "publish_buy_request", versionData(t, base.PinnedCards)}
				if _, err := s.Act(ctx, a, id, stale); !errors.Is(err, ErrEditorVersion) {
					t.Fatal("stale panel", err)
				}
				return
			}
			history := nextHistory(t, s, a, id)
			if path == "agent" {
				if len(history) != 6 {
					t.Fatal("duplicate or missing agent history", len(history))
				}
				user, input := readEntry(t, history[2])
				broker, reply := readEntry(t, history[3])
				if user != "user" || input.Text != "改成 800 元" || broker != "assistant" || reply.Text != "预算已改。" ||
					reply.ID != changeID || reply.ReplyTo == nil || *reply.ReplyTo != input.ID || reply.Update != nil {
					t.Fatal(input, reply)
				}
			} else if len(history) != 7 {
				t.Fatal("duplicate or missing panel history", len(history))
			}
			deltaIndex := 2
			if path == "agent" {
				deltaIndex = 4
			}
			changes := requireUpdate(t, history[deltaIndex], changeID, BuyRequest, actor, "edit_pricing")
			requireJSON(t, changes, `{"pricing":{"expected_total_price_cents":{"from":50000,"to":80000},"hourly_rate_cents":{"from":25000,"to":40000},"confirmed":{"from":true,"to":false}}}`)
			stale := ActionInput{"publish", "publish_buy_request", versionData(t, base.PinnedCards)}
			if _, err := s.Act(ctx, a, id, stale); !errors.Is(err, ErrEditorVersion) {
				t.Fatal("stale panel", err)
			}
		})
	}
}

func TestStateUpdateWriteRollsBackBusinessChanges(t *testing.T) {
	s, db, a := conversationDB(t)
	ctx := t.Context()
	d := openChat(t, s, a, BuyRequest)
	id := d.Conversation.ID
	_, err := db.ExecContext(ctx, `CREATE TRIGGER reject_update BEFORE INSERT ON conversation_messages
		WHEN NEW.state_update IS NOT NULL BEGIN SELECT RAISE(ABORT,'failed event write'); END`)
	if err != nil {
		t.Fatal(err)
	}
	form := ActionInput{"form", "edit_draft", json.RawMessage(`{"title":"面板"}`)}
	if _, err := s.Act(ctx, a, id, form); err == nil {
		t.Fatal("panel write unexpectedly committed")
	}
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) {
		return modelAnswer(`{"reply":"已改标题","draft_changes":{"title":"对话"}}`), nil
	})
	pending, err := s.Send(ctx, a, id, SendInput{ClientMessageID: "turn", Text: "改标题"})
	if err != nil || pending.Reply != nil {
		t.Fatal(pending, err)
	}
	other := openChat(t, s, a, BuyRequest)
	beforeCount := messageCount(t, s, other.Conversation.ID)
	if _, err := s.requests.Update(ctx, buyrequest.Owner{UserID: a.UserID}, draftCard(t, other.PinnedCards).ID, buyrequest.Patch{Title: buyrequest.Set("直接修改")}); err != nil {
		t.Fatal(err)
	}
	if after := messageCount(t, s, other.Conversation.ID); after != beforeCount {
		t.Fatalf("off-page edit changed message total from %d to %d", beforeCount, after)
	}
	d, err = s.Get(ctx, a, id)
	if err != nil || draftCard(t, d.PinnedCards).Title != "" || len(d.Messages.Items) != 1 {
		t.Fatal(d, err)
	}
	if _, err := db.ExecContext(ctx, "DROP TRIGGER reject_update"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Retry(ctx, a, id, pending.Message.ID)
	if err != nil || got.Reply == nil || draftCard(t, got.PinnedCards).Title != "对话" {
		t.Fatal("rollback left a direct-edit marker or a partial reply", got, err)
	}
	history := nextHistory(t, s, a, id)
	if len(history) != 4 {
		t.Fatal(len(history))
	}
	requireJSON(t, requireUpdate(t, history[2], got.Reply.ID, BuyRequest, "agent", "edit_draft"), `{"title":{"from":"","to":"对话"}}`)
}

func TestBuyerWindowsCombinedEditAndPublication(t *testing.T) {
	s, _, a := conversationDB(t)
	id := openChat(t, s, a, BuyRequest).Conversation.ID
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
	at := func(hours int) string { return start.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339) }
	first := act(t, s, a, id, "time", "confirm_time", fmt.Sprintf(`{"time_windows":[{"start_at":%q,"end_at":%q},{"start_at":%q,"end_at":%q}]}`, at(1), at(2), at(0), at(1)))
	act(t, s, a, id, "same-time", "confirm_time", fmt.Sprintf(`{"time_windows":[{"start_at":%q,"end_at":%q}]}`, at(0), at(2)))
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) {
		return modelAnswer(fmt.Sprintf(`{"reply":"调整好了。","pricing":{"expected_total_price_cents":30000},"draft_changes":{"title":"  约球  ","details":"打网球","meeting_mode":"offline","location":"网球场"},"time_selection":{"time_windows":[{"start_at":%q,"end_at":%q}]}}`, at(4), at(5))), nil
	})
	res := sendTurn(t, s, a, id, "combined", "标题、时间和总预算一起改")
	if len(res.Reply.Cards) != 3 {
		t.Fatal(res.Reply.Cards)
	}
	pub := act(t, s, a, id, "publish", "publish_buy_request", string(versionData(t, res.PinnedCards)))
	if _, err := s.Act(t.Context(), a, id, ActionInput{"already-published", "publish_buy_request", versionData(t, pub.PinnedCards)}); !errors.Is(err, ErrReadOnly) {
		t.Fatal(err)
	}
	_, history, err := s.replyHistory(t.Context(), a, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 10 {
		t.Fatal(len(history))
	}
	firstWindow := fmt.Sprintf(`{"start_at":%q,"end_at":%q}`, at(0), at(2))
	nextWindow := fmt.Sprintf(`{"start_at":%q,"end_at":%q}`, at(4), at(5))
	delta := requireUpdate(t, history[0], first.Message.ID, BuyRequest, "user", "confirm_time")
	requireJSON(t, delta, fmt.Sprintf(`{"time_selection":{"confirmed":{"from":false,"to":true},"time_windows":{"add":[%s]}}}`, firstWindow))
	delta = requireUpdate(t, history[6], res.Reply.ID, BuyRequest, "agent", "edit_draft")
	var blocks map[string]json.RawMessage
	if err := json.Unmarshal(delta, &blocks); err != nil || len(blocks) != 6 || blocks["pricing"] == nil {
		t.Fatal(string(delta), err)
	}
	requireJSON(t, blocks["time_selection"], fmt.Sprintf(`{"confirmed":{"from":true,"to":false},"time_windows":{"add":[%s],"remove":[%s]}}`, nextWindow, firstWindow))
	requireJSON(t, blocks["title"], `{"from":"","to":"约球"}`)
	delta = requireUpdate(t, history[7], pub.Message.ID, BuyRequest, "user", "publish_buy_request")
	published := draftCard(t, pub.PinnedCards)
	requireJSON(t, delta, fmt.Sprintf(`{"status":{"from":"draft","to":"published"},"published_at":{"from":null,"to":%q}}`, published.PublishedAt.Format(time.RFC3339)))
}

func TestSellerPreviewDiscardAndSaveUpdateIDs(t *testing.T) {
	s, db, a, id := setupSeller(t)
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
	at, end := start.Format(time.RFC3339), start.Add(time.Hour).Format(time.RFC3339)
	stage := fmt.Sprintf(`{"tag_changes":{"add":["网球"]},"availability_changes":[{"op":"add","start_at":%q,"end_at":%q}]}`, at, end)
	first := act(t, s, a, id, "stage", "edit_seller_preview", stage)
	temp := sellerPanel(t, s, a, id).Preview.Availabilities[0].ID
	undo := act(t, s, a, id, "undo", "edit_seller_preview", `{"replace":true}`)
	act(t, s, a, id, "no-op", "edit_seller_preview", `{"replace":true}`)
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) {
		return modelAnswer(`{"reply":"已暂存。",` + stage[1:]), nil
	})
	restaged := sendTurn(t, s, a, id, "chat", "重新暂存标签和时段")
	second := sellerPanel(t, s, a, id).Preview.Availabilities[0].ID
	cal := calendar.NewService(db)
	blocked, err := cal.Create(t.Context(), a.UserID, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	save := ActionInput{"save", "save_seller_profile", json.RawMessage(`{}`)}
	if _, err := s.Act(t.Context(), a, id, save); !errors.Is(err, calendar.ErrAvailabilityConflict) {
		t.Fatal(err)
	}
	if panel := sellerPanel(t, s, a, id); len(panel.Current.Tags) != 1 || panel.Current.Tags[0] != "摄影" || panel.Pending == nil {
		t.Fatal("failed save wrote tags or cleared preview", panel)
	}
	if err := cal.Delete(t.Context(), a.UserID, blocked.ID); err != nil {
		t.Fatal(err)
	}
	history := nextHistory(t, s, a, id)
	if len(history) != 12 || temp >= 0 || second >= temp {
		t.Fatal("active preview history", len(history), temp, second)
	}
	for _, tc := range []struct {
		index           int
		id, recordID    int64
		actor, op, side string
	}{
		{0, first.Message.ID, temp, "user", "add", "to"},
		{2, undo.Message.ID, temp, "user", "remove", "from"},
		{8, restaged.Reply.ID, second, "agent", "add", "to"},
	} {
		delta := requireUpdate(t, history[tc.index], tc.id, "seller_profile", tc.actor, "edit_seller_preview")
		want := fmt.Sprintf(`{"preview":{"tags":{%q:["网球"]},"availabilities":[{"id":%d,"op":%q,"changes":{"start_at":{%q:%q},"end_at":{%q:%q}}}]}}`,
			tc.op, tc.recordID, tc.op, tc.side, at, tc.side, end)
		requireJSON(t, delta, want)
	}
	saved, err := s.Act(t.Context(), a, id, save)
	if err != nil || len(saved.PinnedCards) != 0 || len(saved.Message.Cards) != 1 || saved.Message.Cards[0].Type != "action_result" {
		t.Fatal(saved, err)
	}
	var result struct {
		Action, Result string
		After          sellerprofile.Values
	}
	if err := json.Unmarshal(saved.Message.Cards[0].Data, &result); err != nil || result.Action != save.Action || result.Result != "saved" ||
		!slices.Equal(result.After.Tags, []string{"摄影", "网球"}) || len(result.After.Availabilities) != 1 {
		t.Fatal(result, err)
	}
	permanent := result.After.Availabilities[0]
	if permanent.ID <= 0 || !permanent.StartAt.Equal(start) || !permanent.EndAt.Equal(start.Add(time.Hour)) {
		t.Fatal("saved slot", permanent)
	}
	again, err := s.Act(t.Context(), a, id, save)
	if err != nil || again.Message.ID != saved.Message.ID {
		t.Fatal("replayed save", again, err)
	}
	if _, _, err := s.replyHistory(t.Context(), a, id, restaged.Message.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("seller history after save", err)
	}
}
