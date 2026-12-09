package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestActionHistoryAndRetry(t *testing.T) {
	s, _, actor := conversationDB(t)
	ctx := t.Context()
	id := openChat(t, s, actor, BuyRequest).Conversation.ID
	in := ActionInput{"form", "edit_draft", json.RawMessage(`{"title":"先手填","details":"初稿"}`)}
	first, err := s.Act(ctx, actor, id, in)
	if err != nil {
		t.Fatal(err)
	}
	in.Data = json.RawMessage(`{ "details":"初稿", "title":"先手填" }`)
	second, err := s.Act(ctx, actor, id, in)
	if err != nil || second.Message.ID != first.Message.ID || first.Message.Cards[0].Type != "action_result" {
		t.Fatal(second, err)
	}
	in.Data = json.RawMessage(`{"title":"另一份"}`)
	if _, err := s.Act(ctx, actor, id, in); !errors.Is(err, ErrActionConflict) {
		t.Fatal(err)
	}
	for i := range DefaultLimit + 1 {
		if _, err := s.Send(ctx, actor, id, SendInput{ClientMessageID: fmt.Sprint(i), Text: fmt.Sprintf("历史%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	pending, err := s.Send(ctx, actor, id, SendInput{ClientMessageID: "chat", Text: "请处理本轮"})
	if err != nil {
		t.Fatal(err)
	}
	state, history, err := s.replyHistory(ctx, actor, id, pending.Message.ID)
	if err != nil || len(history) != DefaultLimit+4 {
		t.Fatal(len(history), err)
	}
	role, explanation := readEntry(t, history[1])
	if role != "assistant" || explanation.ReplyTo == nil || *explanation.ReplyTo != first.Message.ID || first.Reply == nil || second.Reply.ID != first.Reply.ID || explanation.Text != first.Reply.Text {
		t.Fatal(explanation, first.Reply, second.Reply)
	}
	changes := requireUpdate(t, history[0], first.Message.ID, BuyRequest, "user", "edit_draft")
	requireJSON(t, changes, `{"details":{"from":"","to":"初稿"},"title":{"from":"","to":"先手填"}}`)
	for _, m := range history {
		if strings.Contains(string(m), "请处理本轮") {
			t.Fatal("duplicated current input")
		}
	}
	calls := 0
	s.PrepareReply = func(context.Context, string, Actor, int64, Message) (ApplyReply, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("provider offline")
		}
		return func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
			return ReplyContent{Text: "已恢复"}, state.check(ctx, tx, actor, id)
		}, nil
	}
	for i := range 3 {
		got, err := s.Retry(ctx, actor, id, pending.Message.ID)
		if err != nil || got.Message.ID != pending.Message.ID || (got.Reply == nil) != (i == 0) {
			t.Fatal(got, err)
		}
	}
	if calls != 2 {
		t.Fatalf("%d model calls", calls)
	}
	if _, err := s.Retry(ctx, actor, id, first.Message.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
