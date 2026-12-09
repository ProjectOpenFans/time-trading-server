package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/inspiration"
	"time-trading-server/internal/sellerprofile"
)

func TestHomeBrokerLive(t *testing.T) {
	if os.Getenv("HOME_BROKER_LIVE") != "1" {
		t.Skip("set HOME_BROKER_LIVE=1 to use the configured model")
	}
	withAPIConsoleSession(t, func(h http.Handler, owner *http.Cookie) {
		run := func(t *testing.T, path string, body any, cookie *http.Cookie, dst any) {
			t.Helper()
			r := serverRequest(t.Context(), h, "POST", path, mustHomeJSON(t, body), cookie)
			if r.Code/100 != 2 || json.Unmarshal(r.Body.Bytes(), dst) != nil {
				t.Fatalf("%s: %d %s", path, r.Code, r.Body)
			}
		}
		room := func(t *testing.T, scene string) string {
			var d conversation.Detail
			run(t, "/api/conversations", map[string]string{"scene": scene}, owner, &d)
			return fmt.Sprintf("/api/conversations/%d/messages", d.Conversation.ID)
		}
		send := func(t *testing.T, path, key, text string) conversation.SendResult {
			var result conversation.SendResult
			run(t, path, conversation.SendInput{ClientMessageID: key, Text: text}, owner, &result)
			if result.Reply == nil || len(result.PinnedCards) != 1 {
				t.Fatalf("missing broker reply: %+v", result)
			}
			t.Log(text, "→", result.Reply.Text)
			return result
		}
		buy := func(t *testing.T, path, key, text string) buyrequest.Editor {
			res := send(t, path, key, text)
			var e buyrequest.Editor
			if err := json.Unmarshal(res.PinnedCards[0].Data, &e); err != nil || e.Guidance == nil {
				t.Fatalf("missing buyer guidance: %s", res.PinnedCards[0].Data)
			}
			t.Log("step", e.Guidance.Step)
			return e
		}

		t.Run("buy", func(t *testing.T) {
			path := room(t, "buy_request")
			e := buy(t, path, "first", "最近有点想转行，想约个人")
			if e.Guidance.Step != "subject" {
				t.Fatalf("step %s", e.Guidance.Step)
			}
			e = buy(t, path, "subject", "我在做运营，想线上找做过产品招聘的人帮我逐题练产品岗面试，周六下午有空。先出200元一小时，最多能加到260元一小时。")
			if e.Pricing.HourlyRateCents == nil || *e.Pricing.HourlyRateCents != 20000 || e.Guidance.PriceCeiling.HourlyRateCents == nil || *e.Guidance.PriceCeiling.HourlyRateCents != 26000 || strings.Contains(e.Details, "260") {
				t.Fatalf("%+v", e)
			}
			e = buy(t, path, "duration", "练90分钟。")
			if e.Guidance.Step != "private" {
				t.Fatalf("wanted private step, got %s", e.Guidance.Step)
			}
			e = buy(t, path, "private", "我最怕整场都在推课。")
			if e.Guidance.Step != "contract" || e.Pricing.ExpectedTotalPriceCents == nil || *e.Pricing.ExpectedTotalPriceCents != 30000 || strings.Contains(e.Details, "推课") || !strings.Contains(e.CounterpartyRequirements+e.PrivateNotes, "课") {
				t.Fatalf("%+v", e)
			}
		})
		t.Run("estimate", func(t *testing.T) {
			e := buy(t, room(t, "buy_request"), "quote", "我网球3.0，想找同样3.0的人对打90分钟，就想多打几个来回，帮我按平台建议价先填。")
			if e.Pricing.RateSource != "suggested" || e.Pricing.HourlyRateCents == nil {
				t.Fatalf("missing quote %+v", e)
			}
		})
		t.Run("seller", func(t *testing.T) {
			path := room(t, "time_listing")
			res := send(t, path, "sell", "我会修老相机，主页挂800一小时，低于500的单别叫我，以后每周三15点到17点有空。")
			var e sellerprofile.Editor
			if err := json.Unmarshal(res.PinnedCards[0].Data, &e); err != nil || e.Pending == nil || e.Preview.ExpectedHourlyRateCents != 80000 || !strings.Contains(strings.Join(e.Preview.TradingPreferences, ""), "500") || !strings.Contains(strings.Join(e.Preview.Tags, ""), "相机") || len(e.Preview.Availabilities) <= len(e.Current.Availabilities) {
				t.Fatalf("%s", res.PinnedCards[0].Data)
			}
		})
		t.Run("listing", func(t *testing.T) {
			var d inspiration.Intake
			run(t, "/api/listing/intake", map[string]string{"text": "我做了五年产品经理，主页挂800一小时，只接线上，以后每周三15点到17点有空。"}, nil, &d)
			if len(d.SuggestedTags) == 0 || d.Prefill == nil || len(d.Prefill.Weekly) != 1 || d.Prefill.ExpectedHourlyRateCents == nil || *d.Prefill.ExpectedHourlyRateCents != 80000 || len(d.Prefill.TradingPreferences) != 1 {
				t.Fatalf("%+v %+v", d, d.Prefill)
			}
		})
	})
}
