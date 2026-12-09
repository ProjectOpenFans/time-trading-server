package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/llm"
)

func TestBuyerPriceStepCalibratesAgainstPublicLocalListings(t *testing.T) {
	s, db, buyer := conversationDB(t)
	ctx := t.Context()
	for _, v := range []struct {
		id    int64
		city  string
		price int
	}{{buyer.UserID, "上海", 500000}, {10, "上海", 100000}, {11, "上海", 20000}, {12, "北京", 90000}} {
		if v.id != buyer.UserID {
			if _, err := db.ExecContext(ctx, "INSERT INTO users(id,email,password_hash,created_at,updated_at) VALUES(?,?,'hash',0,0)", v.id, fmt.Sprintf("player%d@example.test", v.id)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO profiles(user_id,handle,nickname,city,gender,created_at,updated_at) VALUES(?,?,?,?,'female',0,0)", v.id, fmt.Sprintf("P%03d", v.id), "实名不用于报价", v.city); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO seller_listings(user_id,first_listed_at,updated_at,expected_hourly_rate_cents,suggested_hourly_rate_cents,valuation_explanation,trading_preferences) VALUES(?,0,0,?,100,'仅卖家可见的解释','["本人私下最低接单价"]')`, v.id, v.price); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO listing_tags(user_id,position,tag) VALUES(?,0,'业余网球3.0')", v.id); err != nil {
			t.Fatal(err)
		}
	}
	var estimates int
	connectModel(t, s, func(_ context.Context, req llm.Request) (llm.Result, error) {
		_, system := readModelMessage(t, req.Messages[0])
		if strings.Contains(system, "你为未指定卖家") {
			estimates++
			_, raw := readModelMessage(t, req.Messages[1])
			var in agent.NeedValuationInput
			if err := json.Unmarshal([]byte(raw), &in); err != nil || in.Candidates == nil || len(*in.Candidates) != 2 {
				t.Fatal(raw, err)
			}
			if in.OfflineCity == nil || *in.OfflineCity != "上海" || strings.Contains(raw, "本人私下") || strings.Contains(raw, "仅卖家") || strings.Contains(raw, "实名") {
				t.Fatal(raw)
			}
			got := *in.Candidates
			if got[0].UserID != 10 || got[1].UserID != 11 || *got[0].HourlyRateCents != 100000 || *got[1].HourlyRateCents != 20000 {
				t.Fatal(got)
			}
			return modelAnswer(`{"scores":{"level":1,"proof":0,"scarcity":0,"stakes":2,"skills":2,"brand":1,"reach":0,"charm":1,"city":0},"matches":[{"user_id":10,"fit":"full","basis":"hobby"},{"user_id":11,"fit":"full","basis":"hobby"}]}`), nil
		}
		_, message := readModelMessage(t, req.Messages[len(req.Messages)-1])
		pricing := `"duration_minutes":90`
		if strings.Contains(message, "总共500") {
			pricing = `"expected_total_price_cents":50000`
		}
		if strings.Contains(message, "我出250") {
			pricing = `"duration_minutes":90,"hourly_rate_cents":25000`
		}
		return modelAnswer(`{"reply":"准备出价。","step":"price","pricing":{` + pricing + `},"valuation_request":"在上海找网球3.0搭子对拉","valuation_terms":["网球"],"valuation_local_city":"上海","draft_changes":{"title":"约网球搭子对拉","details":"想找网球3.0的搭子在上海对拉。"}}`), nil
	})
	for _, tc := range []struct {
		text        string
		target      bool
		rate, total int64
		source      string
	}{
		{"上海约网球3.0的搭子对拉90分钟，按建议价", false, 30000, 45000, "suggested"},
		{"上海约网球搭子，总共500", false, 0, 50000, ""},
		{"上海约网球搭子，我出250一小时", false, 25000, 37500, ""},
		{"约这个人打网球90分钟", true, 100000, 150000, "seller"},
	} {
		room := openChat(t, s, buyer, BuyRequest).Conversation.ID
		if tc.target {
			act(t, s, buyer, room, "target", "edit_draft", `{"target_user_id":10}`)
		}
		result, err := s.Send(ctx, buyer, room, SendInput{ClientMessageID: "buy", Text: tc.text})
		var e buyrequest.Editor
		if err != nil || result.Reply == nil || len(result.PinnedCards) != 1 || json.Unmarshal(result.PinnedCards[0].Data, &e) != nil || e.Pricing.ExpectedTotalPriceCents == nil || *e.Pricing.ExpectedTotalPriceCents != tc.total {
			t.Fatal(tc.text, e, err)
		}
		if tc.rate == 0 && e.Pricing.HourlyRateCents != nil || tc.rate > 0 && (e.Pricing.HourlyRateCents == nil || *e.Pricing.HourlyRateCents != tc.rate) || tc.source != "" && tc.source != e.Pricing.RateSource {
			t.Fatal(tc.text, e.Pricing)
		}
		if tc.source == "suggested" && (e.Guidance.Step != "price" || !strings.Contains(result.Reply.Text, "公开挂牌价") || strings.Contains(result.Reply.Text, "实名") || strings.Contains(result.Reply.Text, "1,000") || e.Pricing.Confirmed) {
			t.Fatal(result.Reply, e)
		}
	}
	if estimates != 1 {
		t.Fatal("unexpected valuations", estimates)
	}
}
