package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"time-trading-server/internal/inspiration"
)

func TestHomeIntakeReturnsEditableFourPartPrefillWithoutListing(t *testing.T) {
	useHomeModel(t, func(raw json.RawMessage) any {
		var in struct{ Text, ServerTime string }
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &in) != nil || json.Unmarshal(raw, &fields) != nil || fields["server_time"] == nil {
			t.Fatal("missing server clock")
		}
		out := map[string]any{"tags": []string{"五年产品经理"}, "expected_hourly_rate_cents": 80000, "trading_preferences": []string{"只接线上"}, "availability": []any{map[string]any{"weekday": 3, "start_minute": 900, "end_minute": 1020}, map[string]any{"date": "2098-12-20", "start_minute": 870, "end_minute": 960}}}
		if in.Text == "我是建筑师，挂牌每小时120万元" {
			return map[string]any{"tags": []string{"建筑师"}, "expected_hourly_rate_cents": 120_000_000}
		}
		if in.Text == "周末想赚点外快" {
			return map[string]any{"tags": []string{}, "question": "周末你愿意带别人做什么？"}
		}
		if in.Text == "时间冲突" {
			out["availability"] = []any{map[string]any{"date": "2098-12-20", "weekday": 3, "start_minute": 900, "end_minute": 1020}}
		}
		return out
	})
	withAPIConsoleSession(t, func(h http.Handler, _ *http.Cookie) {
		call := func(text string, want int) inspiration.Intake {
			t.Helper()
			r := serverRequest(t.Context(), h, "POST", "/api/listing/intake", mustHomeJSON(t, map[string]string{"text": text}), nil)
			if r.Code != want {
				t.Fatal(r.Code, r.Body)
			}
			var d inspiration.Intake
			if want == 200 && json.Unmarshal(r.Body.Bytes(), &d) != nil {
				t.Fatal(r.Body)
			}
			return d
		}
		d := call("我做了五年产品经理，800一小时，只接线上。每周三15点到17点和2098年12月20日14点半到16点可以。", 200)
		p := d.Prefill
		if d.Question != "" || len(d.SuggestedTags) != 1 || p == nil || p.ExpectedHourlyRateCents == nil || *p.ExpectedHourlyRateCents != 80000 || len(p.TradingPreferences) != 1 || len(p.Weekly) != 1 || p.Weekly[0].Repeat != "weekly" || p.Weekly[0].StartAt.Weekday() != 3 || len(p.OneTime) != 1 || p.OneTime[0].Repeat != "" || p.OneTime[0].StartAt.Minute() != 30 {
			t.Fatal(d, p)
		}
		if d := call("周末想赚点外快", 200); d.Prefill != nil || len(d.SuggestedTags) != 0 || d.Question == "" {
			t.Fatal(d)
		}
		if d := call("我是建筑师，挂牌每小时120万元", 200); d.Prefill == nil || d.Prefill.ExpectedHourlyRateCents == nil || *d.Prefill.ExpectedHourlyRateCents != 120_000_000 {
			t.Fatal(d)
		}
		call("时间冲突", 502)
		r := serverRequest(t.Context(), h, "POST", "/api/listing/intake", `{"text":"周末","server_time":"2099-01-01"}`, nil)
		if r.Code != 400 {
			t.Fatal(r.Code, r.Body)
		}
	})
}
