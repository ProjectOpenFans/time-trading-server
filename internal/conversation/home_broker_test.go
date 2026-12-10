package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
)

func TestHomeBuyerKeepsPrivateAnswerAcrossTurns(t *testing.T) {
	s, _, owner := conversationDB(t)
	id := openChat(t, s, owner, BuyRequest).Conversation.ID
	from := time.Now().UTC().Truncate(time.Hour).Add(24 * time.Hour)
	until := from.Add(3 * time.Hour)
	replies := []string{
		`{"step":"subject","subject_state":"need_context","reply":"这次主要想练面试的哪一部分？","draft_changes":{"title":"产品岗模拟面试","details":"想练习产品岗面试。","meeting_mode":"online"}}`,
		fmt.Sprintf(`{"step":"subject","subject_state":"need_context","reply":"还想问你些背景。","pricing":{"expected_total_price_cents":50000},"time_selection":{"time_windows":[{"start_at":%q,"end_at":%q}]},"price_ceiling":{"total_price_cents":60000},"draft_changes":{"private_notes":"最多六百元。"}}`, from.Format(time.RFC3339), until.Format(time.RFC3339)),
		`{"step":"private","reply":"还有什么不想让对方知道？","draft_changes":{"details":"我最怕对方推课","private_notes":"最多六百元。","counterparty_requirements":"不要推课"},"pricing":{"hourly_rate_cents":60000}}`,
		`{"step":"contract","reply":"时间已调整。","pricing":{"duration_minutes":60}}`,
	}
	var index int
	connectModel(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
		if index >= len(replies) {
			t.Fatal("unexpected model turn")
		}
		answer := replies[index]
		index++
		return modelAnswer(answer), nil
	})
	send := func(key, text string) (SendResult, buyrequest.Editor) {
		t.Helper()
		result, err := s.Send(t.Context(), owner, id, SendInput{ClientMessageID: key, Text: text})
		var e buyrequest.Editor
		if err != nil || result.Reply == nil || len(result.PinnedCards) != 1 || json.Unmarshal(result.PinnedCards[0].Data, &e) != nil {
			t.Fatalf("%s: %v %+v", key, err, result)
		}
		return result, e
	}
	_, e := send("subject", "想线上练产品岗面试")
	if e.Guidance == nil || !e.Guidance.SubjectAsked {
		t.Fatal(e.Guidance)
	}
	_, e = send("budget", "背景没什么可补充的，明天下午行，总共出500，最多600")
	if e.Guidance.Step != "private" || !e.Guidance.PrivateAsked || e.Guidance.PriceCeiling.TotalPriceCents == nil || *e.Guidance.PriceCeiling.TotalPriceCents != 60000 || e.HourlyRateCents != nil || e.DurationMinutes != nil {
		t.Fatal(e)
	}
	result, e := send("private", "只告诉你，我不想对方推课")
	if e.Guidance.Step != "contract" || e.Details != "想练习产品岗面试。" || e.CounterpartyRequirements != "不要推课" || e.HourlyRateCents != nil || len(result.Reply.Cards) != 1 || result.Reply.Cards[0].Type != BuyRequest {
		t.Fatal(e, result.Reply)
	}
	act(t, s, owner, id, "manual", "edit_draft", `{"details":"我在右侧手写的面试目标"}`)
	_, e = send("duration", "改成60分钟")
	if e.Details != "我在右侧手写的面试目标" || e.DurationMinutes == nil || *e.DurationMinutes != 60 {
		t.Fatal(e)
	}
}

func TestHomeBuyerQuoteUsesSkillAndHonorsCeiling(t *testing.T) {
	for _, tc := range []struct {
		name string
		cap  int
		want bool
	}{{"accepted", 60000, true}, {"hourly cap", 20000, false}} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, owner := conversationDB(t)
			id := openChat(t, s, owner, BuyRequest).Conversation.ID
			var estimates, skillReads int
			connectModel(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
				_, system := readModelMessage(t, req.Messages[0])
				if strings.Contains(system, "你为未指定卖家") {
					lastRole, _ := readModelMessage(t, req.Messages[len(req.Messages)-1])
					if lastRole != "tool" {
						skillReads++
						call := llm.ToolCall{ID: "rubric", Type: "function"}
						call.Function.Name = "read_skill"
						call.Function.Arguments = `{"id":"need-pricing"}`
						msg, _ := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []llm.ToolCall{call}})
						return llm.Result{Choices: []llm.Choice{{FinishReason: llm.FinishToolCalls, Message: msg}}}, nil
					}
					estimates++
					return modelAnswer(`{"scores":{"level":3,"proof":1,"scarcity":2,"stakes":2,"skills":0,"brand":1,"reach":0,"charm":1,"city":-2}}`), nil
				}
				return modelAnswer(fmt.Sprintf(`{"reply":"准备出价。","step":"price","valuation_request":"请从PE转向创业的人聊职业选择","pricing":{"duration_minutes":60},"price_ceiling":{"hourly_rate_cents":%d}}`, tc.cap)), nil
			})
			r, err := s.Send(t.Context(), owner, id, SendInput{ClientMessageID: "quote", Text: "想约一小时聊职业选择，按建议价填"})
			var e buyrequest.Editor
			if err != nil || estimates != 1 || skillReads != 1 || r.Reply == nil || json.Unmarshal(r.PinnedCards[0].Data, &e) != nil || (e.HourlyRateCents != nil) != tc.want || e.Pricing.Confirmed {
				t.Fatal(estimates, err, e, r.Reply)
			}
			if tc.want && (*e.HourlyRateCents != 55000 || e.Pricing.RateSource != "suggested" || !e.Guidance.RateShown) {
				t.Fatal(e)
			}
			if !tc.want && (strings.Contains(r.Reply.Text, "550") || e.Pricing.ExpectedTotalPriceCents != nil) {
				t.Fatal(r.Reply, e.Pricing)
			}
		})
	}
}

func TestHomeSellerStagesRelativePriceAndPrivateThreshold(t *testing.T) {
	s, _, owner, id := setupSeller(t)
	act(t, s, owner, id, "staged-base", "edit_seller_preview", `{"profile_changes":{"expected_hourly_rate_cents":38000}}`)
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) {
		return modelAnswer(`{"reply":"门槛只记在私下。","rate_adjustment":{"percent":20},"profile_changes":{"trading_preferences":["低于500的单别叫我"]},"tag_changes":{"add":["网球4.0"]}}`), nil
	})
	r, err := s.Send(t.Context(), owner, id, SendInput{ClientMessageID: "relative", Text: "挂牌价涨两成，低于五百的别叫我。我网球4.0。"})
	e := sellerPanel(t, s, owner, id)
	if err != nil || r.Reply == nil || !strings.Contains(r.Reply.Text, "460") || e.Preview.ExpectedHourlyRateCents != 46000 || e.Current.ExpectedHourlyRateCents == 46000 || len(e.Preview.TradingPreferences) != 1 || strings.Contains(strings.Join(e.Preview.Tags, ""), "500") {
		t.Fatal(e, err, r.Reply)
	}
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) {
		return modelAnswer(`{"reply":"已更新预览。","rate_adjustment":{"delta_cents":120000000}}`), nil
	})
	if _, err = s.Send(t.Context(), owner, id, SendInput{ClientMessageID: "raise", Text: "在预览的挂牌时价上再加120万元。"}); err != nil {
		t.Fatal(err)
	}
	if got := sellerPanel(t, s, owner, id).Preview.ExpectedHourlyRateCents; got != 120_046_000 {
		t.Fatal("listing adjustment above one million yuan", got)
	}
}

func TestSellerAdjustsLargeListingRates(t *testing.T) {
	const base int64 = 9_223_372_036_854_775_000
	for _, tc := range []struct {
		base, want     int64
		percent, delta *int64
	}{
		{100_000_000, 120_000_000, new(int64(20)), nil},
		{base, base, new(int64(0)), nil},
		{base, base - 1000, nil, new(int64(-1000))},
		{base, 0, nil, new(int64(1000))},
		{base, 0, new(int64(200)), nil},
		{100, 0, new(int64(-100)), nil},
	} {
		got, ok := adjustedListingRate(tc.base, tc.percent, tc.delta)
		if got != tc.want || ok != (tc.want > 0) {
			t.Fatal(tc, got, ok)
		}
	}
}

func TestHomePrivateCeilingPanelEdits(t *testing.T) {
	s, _, owner := conversationDB(t)
	id := openChat(t, s, owner, BuyRequest).Conversation.ID
	for _, tc := range []struct {
		key, data, note string
		cap             int64
	}{
		{"first", `{"price_ceiling":{"hourly_rate_cents":26000}}`, "每小时 ¥260", 26000},
		{"revise", `{"price_ceiling":{"hourly_rate_cents":24050}}`, "每小时 ¥240.50", 24050},
		{"clear", `{"price_ceiling":{"hourly_rate_cents":0}}`, "", 0},
	} {
		r := act(t, s, owner, id, tc.key, "edit_draft", tc.data)
		var e buyrequest.Editor
		if json.Unmarshal(r.PinnedCards[0].Data, &e) != nil || e.ExpectedTotalPriceCents != nil || e.HourlyRateCents != nil || e.Details != "" {
			t.Fatal(e)
		}
		if tc.cap == 0 {
			if e.PrivateNotes != "" || e.Guidance != nil && e.Guidance.PriceCeiling.HourlyRateCents != nil {
				t.Fatal(e)
			}
			continue
		}
		if !strings.Contains(e.PrivateNotes, tc.note) || e.Guidance == nil || *e.Guidance.PriceCeiling.HourlyRateCents != tc.cap {
			t.Fatal(e)
		}
	}
}

func TestHomeDirectedTimeRequiresOneContinuousFreeSlot(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	at := now.Add(16 * time.Hour)
	target := &buyrequest.TargetSeller{AvailableSlots: []calendar.Slot{{StartAt: at, EndAt: at.Add(time.Hour)}, {StartAt: at.Add(2 * time.Hour), EndAt: at.Add(4 * time.Hour)}}}
	e := buyrequest.Editor{Guidance: &buyrequest.Guidance{Step: "contract"}, Pricing: buyrequest.Pricing{DurationMinutes: new(int64(90))}, TimeSelection: buyrequest.TimeSelection{Target: target}}
	for _, tc := range []struct {
		start, length time.Duration
		ok            bool
	}{{0, time.Hour, false}, {0, 3 * time.Hour, false}, {2*time.Hour + 15*time.Minute, 90 * time.Minute, true}, {8 * 24 * time.Hour, 90 * time.Minute, false}} {
		w := calendar.Slot{StartAt: at.Add(tc.start), EndAt: at.Add(tc.start + tc.length)}
		ch := buyrequest.EditorChanges{Draft: buyrequest.Patch{TimeWindows: buyrequest.Set([]calendar.Slot{w})}}
		if validAgentWindows(ch, e, now) != tc.ok {
			t.Fatal(w, tc.ok)
		}
	}
}

func TestHomePrivateAnswerAlsoEditsNamedPublicField(t *testing.T) {
	s, _, owner := conversationDB(t)
	id := openChat(t, s, owner, BuyRequest).Conversation.ID
	from := time.Now().UTC().Truncate(time.Hour).Add(24 * time.Hour)
	intro := fmt.Sprintf(`{"reply":"还有什么在意的？可以跳过。","step":"private","draft_changes":{"title":"模拟面试","details":"练三道题。","meeting_mode":"online"},"pricing":{"expected_total_price_cents":30000},"time_selection":{"time_windows":[{"start_at":%q,"end_at":%q}]}}`, from.Format(time.RFC3339), from.Add(3*time.Hour).Format(time.RFC3339))
	turns := []string{intro, `{"reply":"时长已调整。","step":"contract","explicit_public_edits":[{"field":"duration_minutes","instruction":"把时长改为90分钟"},{"field":"title","instruction":"把推课写进标题"}],"pricing":{"duration_minutes":90,"hourly_rate_cents":88000},"draft_changes":{"title":"不要推课","details":"我怕推课","counterparty_requirements":"不想对方推课"}}`}
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) {
		answer := turns[0]
		turns = turns[1:]
		return modelAnswer(answer), nil
	})
	for _, turn := range []struct{ key, text, step string }{
		{"intro", "明天线上模拟面试，想练三道题，总共出三百元。", "private"},
		{"change", "我不想让他推课，另外把时长改为90分钟。", "contract"},
	} {
		result, err := s.Send(t.Context(), owner, id, SendInput{ClientMessageID: turn.key, Text: turn.text})
		var e buyrequest.Editor
		if err != nil || len(result.PinnedCards) != 1 || json.Unmarshal(result.PinnedCards[0].Data, &e) != nil || e.Guidance == nil || e.Guidance.Step != turn.step {
			t.Fatal(turn.key, e, err)
		}
		if turn.key == "change" && (e.Title != "模拟面试" || e.Details != "练三道题。" || e.CounterpartyRequirements != "不想对方推课" || e.DurationMinutes == nil || *e.DurationMinutes != 90 || e.ExpectedTotalPriceCents == nil || *e.ExpectedTotalPriceCents != 30000) {
			t.Fatal(e)
		}
	}
}
