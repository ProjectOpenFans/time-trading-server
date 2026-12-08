package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/sellerprofile"
)

type replayUsage struct {
	Input  int `json:"prompt_tokens"`
	Hit    int `json:"prompt_cache_hit_tokens"`
	Miss   int `json:"prompt_cache_miss_tokens"`
	Output int `json:"completion_tokens"`
}

func usageOf(t *testing.T, res llm.Result) replayUsage {
	t.Helper()
	var usage replayUsage
	if err := json.Unmarshal(res.Usage, &usage); err != nil || usage.Input == 0 || usage.Input != usage.Hit+usage.Miss {
		t.Errorf("incomplete provider usage: %s", res.Usage)
	}
	return usage
}

type replay struct {
	client  *llm.Client
	request llm.Request
}

func connectReplay(t *testing.T, s *Service, simulate chatModel) *replay {
	t.Helper()
	complete := simulate
	r := &replay{}
	if os.Getenv("STATE_UPDATE_LIVE_REPLAY") == "1" {
		client, err := llm.NewClient(os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_API_KEY"), os.Getenv("LLM_MODEL"))
		if err != nil {
			t.Fatal(err)
		}
		r.client = client
		start := time.Now()
		var elapsed time.Duration
		var calls, input, hit, miss, output int
		var model string
		t.Cleanup(func() {
			t.Logf("live model=%s calls=%d input=%d hit=%d miss=%d output=%d start=%s elapsed=%s",
				model, calls, input, hit, miss, output, start.UTC().Format(time.RFC3339), elapsed.Round(time.Millisecond))
		})
		complete = func(ctx context.Context, req llm.Request) (llm.Result, error) {
			res, err := client.Complete(ctx, req)
			elapsed = time.Since(start)
			if err != nil {
				return res, err
			}
			usage := usageOf(t, res)
			calls++
			model = res.Model
			input += usage.Input
			hit += usage.Hit
			miss += usage.Miss
			output += usage.Output
			return res, nil
		}
	}
	var previous []json.RawMessage
	connectModel(t, s, func(ctx context.Context, req llm.Request) (llm.Result, error) {
		last := len(req.Messages) - 1
		role, input := readModelMessage(t, req.Messages[last])
		if role == "user" {
			r.request = req
			role, snapshot := readEntry(t, req.Messages[last-1])
			if role != "user" || len(snapshot.State) != 1 || snapshot.Update != nil {
				t.Fatalf("missing latest snapshot before %q", input)
			}
			prefix := req.Messages[:last-1]
			if len(previous) > len(prefix) {
				t.Fatal("completed history shortened")
			}
			for i, message := range previous {
				if !bytes.Equal(message, prefix[i]) {
					t.Fatalf("completed history changed at %d", i)
				}
			}
			for _, message := range prefix[1:] {
				_, entry := readEntry(t, message)
				if entry.ID == 0 || entry.State != nil || entry.Text == input {
					t.Fatalf("unexpected history before %q: %s", input, message)
				}
			}
			previous = prefix
		}
		return complete(ctx, req)
	})
	return r
}

func TestEditorHistoryReplay(t *testing.T) {
	t.Run("buyer_40_budgets", func(t *testing.T) {
		t.Parallel()
		s, _, a := conversationDB(t)
		id := openChat(t, s, a, BuyRequest).Conversation.ID
		var cents int
		run := connectReplay(t, s, func(context.Context, llm.Request) (llm.Result, error) {
			return modelAnswer(fmt.Sprintf(`{"reply":"已更新总预算。","pricing":{"expected_total_price_cents":%d}}`, cents)), nil
		})
		var replies []int64
		for i := range 40 {
			cents = (500 + i) * 100
			res := sendTurn(t, s, a, id, fmt.Sprint(i), fmt.Sprintf("请把这张买单的总预算设成 %d 元。", cents/100))
			draft := draftCard(t, res.PinnedCards)
			if draft.ExpectedTotalPriceCents == nil || *draft.ExpectedTotalPriceCents != int64(cents) {
				t.Fatalf("turn %d budget: %v; reply: %s", i, draft.ExpectedTotalPriceCents, res.Reply.Text)
			}
			replies = append(replies, res.Reply.ID)
		}
		history := nextHistory(t, s, a, id)
		if len(history) != 40*3+1 {
			t.Fatal("unexpected buyer history length", len(history))
		}
		for i, reply := range replies {
			changes := requireUpdate(t, history[i*3+2], reply, BuyRequest, "agent", "edit_pricing")
			if i > 0 {
				requireJSON(t, changes, fmt.Sprintf(`{"pricing":{"expected_total_price_cents":{"from":%d,"to":%d}}}`, (499+i)*100, (500+i)*100))
			}
		}
		run.compareHistory(t, s, id, history)
	})
	t.Run("seller_80_slots_12_edits", func(t *testing.T) {
		t.Parallel()
		s, db, a, id := setupSeller(t)
		start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
		cal := calendar.NewService(db)
		var target int64
		for i := range 80 {
			at := start.Add(time.Duration(i) * 3 * time.Hour)
			record, err := cal.Create(t.Context(), a.UserID, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: at, EndAt: at.Add(time.Hour)}})
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				target = record.ID
			}
		}
		var end string
		run := connectReplay(t, s, func(context.Context, llm.Request) (llm.Result, error) {
			return modelAnswer(fmt.Sprintf(`{"reply":"结束时间已暂存。","availability_changes":[{"op":"update","id":%d,"end_at":%q}]}`, target, end)), nil
		})
		var replies []int64
		for i := range 12 {
			end = start.Add(time.Hour + time.Duration(i+1)*time.Minute).Format(time.RFC3339)
			res := sendTurn(t, s, a, id, fmt.Sprint(i), fmt.Sprintf("只把编号 %d 的开放时段的结束时间改为 %s，起点照旧。", target, end))
			replies = append(replies, res.Reply.ID)
		}
		history := nextHistory(t, s, a, id)
		if len(history) != 12*3+1 {
			t.Fatal("unexpected seller history length", len(history))
		}
		for i, reply := range replies {
			from := start.Add(time.Hour + time.Duration(i)*time.Minute)
			to := from.Add(time.Minute)
			changes := requireUpdate(t, history[i*3+2], reply, "seller_profile", "agent", "edit_seller_preview")
			requireJSON(t, changes, fmt.Sprintf(`{"preview":{"availabilities":[{"id":%d,"op":"update","changes":{"end_at":{"from":%q,"to":%q}}}]}}`, target, from.Format(time.RFC3339), to.Format(time.RFC3339)))
		}
		_, snapshot := readEntry(t, history[len(history)-1])
		var editor sellerprofile.Editor
		if len(snapshot.State) != 1 || json.Unmarshal(snapshot.State[0].Data, &editor) != nil ||
			len(editor.Preview.Availabilities) != 80 || editor.Current.Availabilities != nil || editor.Current.DateOverrides != nil {
			t.Fatal("seller snapshot must include the editable preview and omit the public schedule")
		}
		run.compareHistory(t, s, id, history)
		panel := sellerPanel(t, s, a, id)
		connectModel(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
			role, content := readModelMessage(t, req.Messages[len(req.Messages)-1])
			if role == "user" {
				return requestLookup(t, "get_my_availability"), nil
			}
			var published calendar.Rules
			if role != "tool" || json.Unmarshal([]byte(content), &published) != nil || len(published.Availabilities) != 80 ||
				!published.Availabilities[0].EndAt.Equal(start.Add(time.Hour)) || !reflect.DeepEqual(published, panel.Current.Rules) {
				t.Fatal("public query differs from the saved calendar", content)
			}
			return modelAnswer(`{"reply":"已核对公开排班。"}`), nil
		})
		sendTurn(t, s, a, id, "public-rules", "请核对我已公开的排班。")
	})
	t.Run("mixed_chat", func(t *testing.T) {
		t.Parallel()
		s, _, a := conversationDB(t)
		id := openChat(t, s, a, BuyRequest).Conversation.ID
		coffee := "一台 800 元的家用咖啡机，日常怎么清洁？"
		budget := "回到刚才的买单，现在的总预算是多少？"
		connectReplay(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
			_, input := readModelMessage(t, req.Messages[len(req.Messages)-1])
			switch input {
			case coffee:
				return modelAnswer(`{"reply":"使用后清洗滤网和接水盘，定期除垢。"}`), nil
			case budget:
				_, snapshot := readEntry(t, req.Messages[len(req.Messages)-2])
				cents := draftCard(t, snapshot.State).ExpectedTotalPriceCents
				return modelAnswer(fmt.Sprintf(`{"reply":"当前总预算是 %d 元。"}`, *cents/100)), nil
			default:
				return modelAnswer(`{"reply":"已记下预算。","pricing":{"expected_total_price_cents":50000}}`), nil
			}
		})
		sendTurn(t, s, a, id, "initial", "把我的买单总预算设为 500 元。")
		chat := sendTurn(t, s, a, id, "coffee", coffee)
		if len(chat.Reply.Cards) != 0 || !strings.ContainsAny(chat.Reply.Text, "洗垢擦") || strings.Contains(chat.Reply.Text, "买单") ||
			*draftCard(t, chat.PinnedCards).ExpectedTotalPriceCents != 50000 {
			t.Fatalf("coffee reply: %s, cards=%d", chat.Reply.Text, len(chat.Reply.Cards))
		}
		act(t, s, a, id, "manual", "edit_pricing", `{"expected_total_price_cents":90000}`)
		answer := sendTurn(t, s, a, id, "budget", budget)
		if len(answer.Reply.Cards) != 0 || strings.Contains(answer.Reply.Text, "咖啡") || !(strings.Contains(answer.Reply.Text, "900") || strings.Contains(answer.Reply.Text, "九百")) ||
			*draftCard(t, answer.PinnedCards).ExpectedTotalPriceCents != 90000 {
			t.Fatalf("budget reply: %s, cards=%d", answer.Reply.Text, len(answer.Reply.Cards))
		}
		t.Logf("coffee: %s\nbudget: %s", chat.Reply.Text, answer.Reply.Text)
	})
}

func (r *replay) compareHistory(t *testing.T, s *Service, id int64, history []json.RawMessage) {
	t.Helper()
	rows, err := s.db.QueryContext(t.Context(), "SELECT "+messageColumns+" FROM conversation_messages WHERE conversation_id=? AND "+visibleMessage+" AND client_message_id IS NOT 'inspect' ORDER BY id", id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var previous []json.RawMessage
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			t.Fatal(err)
		}
		role := "user"
		if m.ReplyToID != nil {
			role = "assistant"
		}
		data, err := json.Marshal(struct {
			ID      int64  `json:"message_id"`
			Text    string `json:"text,omitempty"`
			Cards   []Card `json:"cards,omitempty"`
			ReplyTo *int64 `json:"reply_to_id,omitempty"`
		}{m.ID, m.Text, m.Cards, m.ReplyToID})
		if err != nil {
			t.Fatal(err)
		}
		msg, err := json.Marshal(map[string]string{"role": role, "content": string(data)})
		if err != nil {
			t.Fatal(err)
		}
		previous = append(previous, msg)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	old, _ := json.Marshal(previous)
	current, _ := json.Marshal(history[:len(history)-1])
	t.Logf("completed history JSON bytes: full cards=%d state updates=%d", len(old), len(current))
	if r.client == nil {
		return
	}
	for _, variant := range []struct {
		name    string
		archive []json.RawMessage
	}{{"full cards", previous}, {"state updates", history[:len(history)-1]}} {
		req := r.request
		req.Messages = append([]json.RawMessage{req.Messages[0]}, variant.archive...)
		req.Messages = append(req.Messages, history[len(history)-1], llm.NewUserMessage("核对面板，简短回复收到即可。"))
		start := time.Now()
		res, err := r.client.Complete(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		u := usageOf(t, res)
		t.Logf("matched final request (%s): input=%d hit=%d miss=%d output=%d elapsed=%s",
			variant.name, u.Input, u.Hit, u.Miss, u.Output, time.Since(start).Round(time.Millisecond))
	}
}
