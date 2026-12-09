package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/llm"
)

type chatModel func(context.Context, llm.Request) (llm.Result, error)

func (f chatModel) Complete(ctx context.Context, r llm.Request) (llm.Result, error) { return f(ctx, r) }
func modelAnswer(content string) llm.Result {
	raw, _ := json.Marshal(map[string]string{"role": "assistant", "content": content})
	return llm.Result{Choices: []llm.Choice{{Message: raw, FinishReason: llm.FinishStop}}}
}
func connectModel(t *testing.T, s *Service, model chatModel) {
	t.Helper()
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, time.Now))
	if err != nil {
		t.Fatal(err)
	}
	s.UseAgents(agent.NewRuntime(catalog, chatModel(func(ctx context.Context, req llm.Request) (llm.Result, error) {
		if len(req.Tools) == 0 {
			var facts struct{ Guidance string }
			_, input := readModelMessage(t, req.Messages[len(req.Messages)-1])
			if json.Unmarshal([]byte(input), &facts) == nil && facts.Guidance != "" {
				out, _ := json.Marshal(map[string]string{"reply": facts.Guidance})
				return modelAnswer(string(out)), nil
			}
		}
		return model(ctx, req)
	})))
}
func act(t *testing.T, s *Service, actor Actor, id int64, key, name, data string) ActionResult {
	t.Helper()
	res, err := s.Act(t.Context(), actor, id, ActionInput{key, name, json.RawMessage(data)})
	if err != nil {
		t.Fatal(name, err)
	}
	return res
}

func TestBuyerAgentRebasesSlowReplyOnManualPrice(t *testing.T) {
	s, _, actor := conversationDB(t)
	ctx := t.Context()
	id := openChat(t, s, actor, BuyRequest).Conversation.ID
	form := act(t, s, actor, id, "form", "edit_draft", `{"title":"作品集交流"}`)
	entered, release := make(chan struct{}), make(chan struct{})
	calls := 0
	connectModel(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
		calls++
		var first struct{ Role, Content string }
		if err := json.Unmarshal(req.Messages[0], &first); err != nil || first.Role != "system" || !strings.Contains(first.Content, "买家经纪人") {
			t.Error(first, err)
		}
		var parts []string
		for _, raw := range req.Messages {
			var m struct{ Content string }
			json.Unmarshal(raw, &m)
			parts = append(parts, m.Content)
		}
		all := strings.Join(parts, "\n")
		t.Run("model history", func(t *testing.T) {
			formChanges := requireUpdate(t, req.Messages[1], form.Message.ID, BuyRequest, "user", "edit_draft")
			requireJSON(t, formChanges, `{"title":{"from":"","to":"作品集交流"}}`)
			role, snapshot := readEntry(t, req.Messages[len(req.Messages)-2])
			if role != "user" || len(snapshot.State) != 1 || snapshot.State[0].Type != BuyRequest {
				t.Error("missing current buyer state", snapshot)
			}
		})
		if calls == 1 {
			return modelAnswer(`{"reply":"已记下时价","pricing":{"hourly_rate_cents":80000}}`), nil
		}
		if strings.Count(all, "再加九十分钟") != 1 {
			t.Error("duplicated input", all)
		}
		if calls == 2 {
			close(entered)
			<-release
		}
		return modelAnswer(`{"reply":"已更新时长","pricing":{"duration_minutes":90,"hourly_rate_cents":80000},"draft_changes":{"details":"聊作品集"}}`), nil
	})
	r, err := s.Send(ctx, actor, id, SendInput{ClientMessageID: "rate", Text: "每小时八百"})
	if err != nil || r.Reply == nil || len(r.Reply.Cards) != 1 {
		t.Fatal(r, err)
	}
	var stored buyrequest.Editor
	refreshed, err := s.Get(ctx, actor, id)
	if err != nil || json.Unmarshal(refreshed.PinnedCards[0].Data, &stored) != nil || *stored.Pricing.HourlyRateCents != 80000 {
		t.Fatal(stored, err)
	}
	done := make(chan error, 1)
	go func() {
		r, err := s.Send(ctx, actor, id, SendInput{ClientMessageID: "duration", Text: "再加九十分钟"})
		if err == nil && (r.Reply == nil || len(r.Reply.Cards) != 2) {
			err = errors.New("missing multi-card reply")
		}
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("model did not start")
	}
	act(t, s, actor, id, "price", "edit_pricing", `{"hourly_rate_cents":60000}`)
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	d, err := s.Get(ctx, actor, id)
	if err != nil || json.Unmarshal(d.PinnedCards[0].Data, &stored) != nil || *stored.ExpectedTotalPriceCents != 90000 || stored.Pricing.Confirmed || calls != 3 {
		t.Fatal(stored, err, calls)
	}
	if len(d.Messages.Items) != 8 {
		t.Fatal(d.Messages)
	}
}

func draftForPublication(title string, budget int64) string {
	start := time.Now().UTC().Truncate(time.Minute).Add(48 * time.Hour)
	return fmt.Sprintf(`{"title":%q,"details":"就约定主题交流","meeting_mode":"online","expected_total_price_cents":%d,"time_windows":[{"start_at":%q,"end_at":%q}]}`, title, budget, start.Format(time.RFC3339), start.Add(2*time.Hour).Format(time.RFC3339))
}

func TestBuyerGuestActionsPublishSameDraftAfterClaim(t *testing.T) {
	s, db, user := conversationDB(t)
	ctx := t.Context()
	d, token, err := s.Create(ctx, Actor{}, BuyRequest)
	if err != nil {
		t.Fatal(err)
	}
	id := d.Conversation.ID
	guest := Actor{GuestTokens: []string{token}}
	act(t, s, guest, id, "title", "edit_draft", draftForPublication("聊开店", 50000))
	in := ActionInput{"publish", "publish_buy_request", json.RawMessage(`{}`)}
	if _, err := s.Act(ctx, guest, id, in); !errors.Is(err, buyrequest.ErrUnauthorized) {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := ClaimGuests(ctx, tx, user.UserID, guest.GuestTokens); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	in.Data = currentVersionData(t, s, user, id)
	got, err := s.Act(ctx, user, id, in)
	if err != nil {
		t.Fatal(err)
	}
	published := draftCard(t, got.PinnedCards)
	if published.ID != draftCard(t, d.PinnedCards).ID || published.Status != buyrequest.Published || published.DurationMinutes != nil {
		t.Fatal(published)
	}
}
