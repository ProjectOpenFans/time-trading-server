package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/llm"
)

func holdFirstReply(t *testing.T, s *Service, answer string) (wait, release func()) {
	t.Helper()
	started, resume := make(chan struct{}), make(chan struct{})
	release = sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	var first sync.Once
	connectModel(t, s, func(ctx context.Context, _ llm.Request) (llm.Result, error) {
		first.Do(func() {
			close(started)
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
		return modelAnswer(answer), nil
	})
	return func() {
		t.Helper()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("model did not start")
		}
	}, release
}

func TestSlowReplyKeepsNewerBudget(t *testing.T) {
	for _, tc := range []struct {
		name, action, patch string
		confirmed           bool
	}{
		{"confirmed existing total", "confirm_pricing", `{"expected_total_price_cents":80000}`, true},
		{"changed total versus derived total", "edit_pricing", `{"duration_minutes":60,"hourly_rate_cents":80000}`, false},
		{"direct draft edit", "patch", `{"expected_total_price_cents":80000}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, a := conversationDB(t)
			ctx := t.Context()
			d := openChat(t, s, a, BuyRequest)
			id := d.Conversation.ID
			if tc.confirmed {
				act(t, s, a, id, "budget", "edit_pricing", `{"expected_total_price_cents":50000}`)
			}
			wait, release := holdFirstReply(t, s, `{"reply":"收到","draft_changes":{"details":"聊作品集"},"pricing":`+tc.patch+`}`)
			done := make(chan error, 1)
			go func() {
				result, err := s.Send(ctx, a, id, SendInput{ClientMessageID: "chat", Text: "先按八百算"})
				if err == nil && result.Reply == nil {
					err = errors.New("missing reply")
				}
				done <- err
			}()
			wait()
			switch tc.action {
			case "confirm_pricing":
				act(t, s, a, id, "form", tc.action, `{}`)
			case "edit_pricing":
				act(t, s, a, id, "form", tc.action, `{"expected_total_price_cents":50000}`)
			case "patch":
				draft := draftCard(t, d.PinnedCards)
				_, err := s.requests.Update(ctx, buyrequest.Owner{UserID: a.UserID}, draft.ID, buyrequest.Patch{ExpectedTotalPriceCents: buyrequest.Set(new(int64(50000)))})
				if err != nil {
					t.Fatal(err)
				}
			}
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			d, err := s.Get(ctx, a, id)
			var e buyrequest.Editor
			if err != nil || json.Unmarshal(d.PinnedCards[0].Data, &e) != nil || e.ExpectedTotalPriceCents == nil || *e.ExpectedTotalPriceCents != 50000 || e.Pricing.Confirmed != tc.confirmed {
				t.Fatal(e, err)
			}
			if tc.action != "patch" && e.Details != "聊作品集" {
				t.Fatal("lost unrelated edit", e)
			}
			next, err := s.Send(ctx, a, id, SendInput{ClientMessageID: "next", Text: "现在改成八百"})
			if err != nil || next.Reply == nil {
				t.Fatal(next, err)
			}
			budget := draftCard(t, next.PinnedCards).ExpectedTotalPriceCents
			if budget == nil || *budget != 80000 {
				t.Fatal("new turn could not change the budget", budget)
			}
		})
	}
}

func TestRetryAfterDirectDraftEdit(t *testing.T) {
	s, _, a := conversationDB(t)
	ctx := t.Context()
	d := openChat(t, s, a, BuyRequest)
	id := d.Conversation.ID
	pending, err := s.Send(ctx, a, id, SendInput{ClientMessageID: "old", Text: "改标题"})
	if err != nil || pending.Reply != nil {
		t.Fatal(pending, err)
	}
	_, err = s.requests.Update(ctx, buyrequest.Owner{UserID: a.UserID}, draftCard(t, d.PinnedCards).ID, buyrequest.Patch{Title: buyrequest.Set("手填标题")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Retry(ctx, a, id, pending.Message.ID); !errors.Is(err, ErrRetrySuperseded) {
		t.Fatal(err)
	}
}

func TestRetryOnlyAppliesToCurrentUnansweredMessage(t *testing.T) {
	s, _, a := conversationDB(t)
	ctx := t.Context()
	d := openChat(t, s, a, BuyRequest)
	id := d.Conversation.ID
	old, err := s.Send(ctx, a, id, SendInput{ClientMessageID: "old", Text: "改为旧标题"})
	if err != nil || old.Reply != nil {
		t.Fatal(old, err)
	}
	calls := 0
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) {
		calls++
		return modelAnswer(`{"reply":"收到","draft_changes":{"title":"新标题"}}`), nil
	})
	current, err := s.Send(ctx, a, id, SendInput{ClientMessageID: "new", Text: "改为新标题"})
	if err != nil || current.Reply == nil {
		t.Fatal(current, err)
	}
	if _, err := s.Retry(ctx, a, id, old.Message.ID); !errors.Is(err, ErrRetrySuperseded) {
		t.Fatal(err)
	}
	act(t, s, a, id, "later", "edit_draft", `{"details":"新详情"}`)
	again, err := s.Retry(ctx, a, id, current.Message.ID)
	if err != nil || again.Reply == nil || again.Reply.ID != current.Reply.ID || calls != 1 || draftCard(t, again.PinnedCards).Title != "新标题" {
		t.Fatal(again, err, calls)
	}
}

func TestRetryRechecksSellerPreviewAtCommit(t *testing.T) {
	s, _, a, id := setupSeller(t)
	ctx := t.Context()
	old, err := s.Send(ctx, a, id, SendInput{ClientMessageID: "old", Text: "加个音乐标签"})
	if err != nil || old.Reply != nil {
		t.Fatal(old, err)
	}
	wait, release := holdFirstReply(t, s, `{"reply":"已改","tag_changes":{"add":["音乐"]}}`)
	done := make(chan error, 1)
	go func() {
		_, err := s.Retry(ctx, a, id, old.Message.ID)
		done <- err
	}()
	wait()
	act(t, s, a, id, "latest", "edit_seller_preview", `{"tag_changes":{"add":["网球"]}}`)
	release()
	if err := <-done; !errors.Is(err, ErrRetrySuperseded) {
		t.Fatal(err)
	}
	d, err := s.Get(ctx, a, id)
	if err != nil || len(d.Messages.Items) != 2 || !slices.Equal(sellerPanel(t, s, a, id).Preview.Tags, []string{"摄影", "网球"}) {
		t.Fatal(d, err)
	}
}
