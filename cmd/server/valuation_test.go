package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"

	"testing"
	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/discovery"
)

func TestListingValuationUsesKnownCityAndConfirmedTags(t *testing.T) {
	var inputs []agent.HourlyValuationInput
	useHomeModel(t, func(raw json.RawMessage) any {
		var in agent.HourlyValuationInput
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		inputs = append(inputs, in)
		points := -2
		if in.City != nil {
			points = 0
			if *in.City == "杭州" {
				points = -3
			}
		}
		return map[string]any{"scores": map[string]int{"level": 3, "proof": 1, "scarcity": 1, "stakes": 2, "skills": 0, "brand": 1, "reach": 0, "charm": 1, "city": points}, "explanation": "可请教产品工作或开店经验。", "tag_suggestions": []string{"补充负责的产品。"}}
	})
	withAPIConsoleSession(t, func(h http.Handler, owner *http.Cookie) {
		login := serverRequest(t.Context(), h, "POST", "/api/auth/login", `{"email":"newcomer@example.test","password":"time-trading-demo"}`, nil)
		if login.Code != 200 {
			t.Fatal(login.Body)
		}
		user := login.Result().Cookies()[0]
		for _, tc := range []struct {
			city string
			user *http.Cookie
			want int64
		}{
			{"", nil, 49000}, {"杭州", nil, 46000}, {"", user, 0},
		} {
			payload := map[string]any{"tags": []string{"产品经理5年", "伦敦留学", "开过一家咖啡店"}}
			if tc.city != "" {
				payload["city"] = tc.city
			}
			r := serverRequest(t.Context(), h, "POST", "/api/listing/valuation", mustHomeJSON(t, payload), tc.user)
			var q discovery.Valuation
			if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &q) != nil || len(q.TagSuggestions) != 1 || q.Explanation == "" || (tc.want > 0 && q.SuggestedHourlyRateCents != tc.want) {
				t.Fatal(q, r.Body)
			}
			var raw map[string]any
			if err := json.Unmarshal(r.Body.Bytes(), &raw); err != nil || raw["scores"] != nil {
				t.Fatal(raw, err)
			}
		}
		if len(inputs) != 3 || inputs[0].City != nil || inputs[1].City == nil || *inputs[1].City != "杭州" || inputs[2].City == nil || *inputs[2].City == "" {
			t.Fatal(inputs)
		}
	})
}

func TestBuyerPEPriceCardLive(t *testing.T) {
	if os.Getenv("HOME_BROKER_LIVE") != "1" {
		t.Skip("set HOME_BROKER_LIVE=1 to use the configured model")
	}
	withAPIConsoleSession(t, func(h http.Handler, owner *http.Cookie) {
		room := serverRequest(t.Context(), h, "POST", "/api/conversations", `{"scene":"buy_request"}`, owner)
		var d conversation.Detail
		if room.Code != 201 || json.Unmarshal(room.Body.Bytes(), &d) != nil {
			t.Fatal(room.Body)
		}
		path := fmt.Sprintf("/api/conversations/%d/messages", d.Conversation.ID)
		for i, text := range []string{"线上买90分钟，和PE转创业的人聊聊。", "我自己在PE工作，想线上听他讲怎么迈出创业第一步。只要他做过这两件事，时价按平台建议填。"} {
			r := serverRequest(t.Context(), h, "POST", path, mustHomeJSON(t, conversation.SendInput{Text: text, ClientMessageID: fmt.Sprintf("pe-%d", i)}), owner)
			var reply conversation.SendResult
			var editor buyrequest.Editor
			if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &reply) != nil || reply.Reply == nil || len(reply.PinnedCards) != 1 || json.Unmarshal(reply.PinnedCards[0].Data, &editor) != nil || editor.Guidance == nil {
				t.Fatal(r.Body)
			}
			if editor.Guidance.Step == "subject" && i == 0 {
				continue
			}
			if editor.Guidance.Step != "price" || editor.Pricing.RateSource != "suggested" || editor.Pricing.HourlyRateCents == nil || *editor.Pricing.HourlyRateCents != 55000 || editor.ExpectedTotalPriceCents == nil || *editor.ExpectedTotalPriceCents != 82500 || !strings.Contains(reply.Reply.Text, "可以改") {
				t.Fatal(editor, reply.Reply)
			}
			t.Log("报价卡", *editor.Pricing.HourlyRateCents, *editor.ExpectedTotalPriceCents, reply.Reply.Text)
			return
		}
		t.Fatal("missing price card")
	})
}
