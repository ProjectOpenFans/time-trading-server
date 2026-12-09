package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/inspiration"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sqlite"
)

func useHomeModel(t *testing.T, reply func(json.RawMessage) any) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Role, Content string } `json:"messages"`
			Tools    []json.RawMessage                `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) < 2 {
			t.Error("invalid model request", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if strings.Contains(req.Messages[0].Content, "给本人已确认的完整标签") {
			if len(req.Tools) != 1 || !strings.Contains(string(req.Tools[0]), "read_skill") {
				t.Error("missing valuation rubric tool")
				return
			}
			if len(req.Messages) == 2 {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"rubric","type":"function","function":{"name":"read_skill","arguments":"{\"id\":\"need-pricing\"}"}}]}}]}`)
				return
			}
			if len(req.Messages) != 4 || req.Messages[3].Role != "tool" || !strings.Contains(req.Messages[3].Content, "定价标尺") {
				t.Error("valuation did not read the common rubric")
				return
			}
		} else if len(req.Messages) != 2 || len(req.Tools) != 0 {
			t.Error("expected one independent model turn with no tools")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		out, err := json.Marshal(reply(json.RawMessage(req.Messages[1].Content)))
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":%s}}]}`, mustHomeJSON(t, string(out)))
	}))
	t.Cleanup(upstream.Close)
	t.Setenv("LLM_BASE_URL", upstream.URL)
	t.Setenv("LLM_API_KEY", "inspiration-fixture")
	t.Setenv("LLM_MODEL", "test-flash")
}

func mustHomeJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestHomeBuyInspirationUsesRankedUnseenIDs(t *testing.T) {
	useHomeModel(t, func(raw json.RawMessage) any {
		var in agent.BuyInspirationInput
		if err := json.Unmarshal(raw, &in); err != nil || strings.Contains(string(raw), "trading_preferences") {
			t.Error("buyer prompt input", string(raw), err)
		}
		n := len(in.Recent) + 1
		output := map[string]any{"online": fmt.Sprintf("线上约一小时练第%d轮面试", n), "offline": fmt.Sprintf("在%s散步一小时聊第%d个话题", in.City, n)}
		directed := []map[string]any{}
		for _, p := range slices.Backward(in.People) {
			directed = append(directed, map[string]any{"user_id": p.UserID, "text": fmt.Sprintf("约一小时请教你的第%d项特长", p.UserID)})
		}
		output["directed"] = directed
		return output
	})
	ctx := t.Context()
	err := sqlite.WithMemory(ctx, func(db *sql.DB) error {
		h, err := newHandler(ctx, db, false, true, nil)
		if err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, `UPDATE profiles SET nickname='同名'`); err != nil {
			return err
		}
		login := serverRequest(ctx, h, "POST", "/api/auth/login", `{"email":"buyer@example.test","password":"time-trading-demo"}`, nil)
		cookie := login.Result().Cookies()[0]
		var me struct{ User struct{ ID int64 } }
		if json.Unmarshal(login.Body.Bytes(), &me) != nil || me.User.ID == 0 {
			t.Fatal(login.Body)
		}
		for _, owner := range []*http.Cookie{nil, cookie} {
			list := serverRequest(ctx, h, "GET", "/api/users", "", owner)
			var page profile.ListPage
			if json.Unmarshal(list.Body.Bytes(), &page) != nil {
				t.Fatal(list.Body)
			}
			want := []profile.ListItem{}
			for _, p := range page.Items {
				if owner == nil || p.UserID != me.User.ID {
					want = append(want, p)
				}
			}
			req := inspiration.Request{Side: "buy"}
			for {
				resp := serverRequest(ctx, h, "POST", "/api/home/inspirations", mustHomeJSON(t, req), owner)
				var batch inspiration.Batch
				if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &batch) != nil || batch.HasListed != (owner != nil) || resp.Header().Get("Cache-Control") != "private, no-store" {
					t.Fatal(resp.Body)
				}
				count := min(2, len(want))
				if len(batch.Items) != count+2 || batch.Items[0].Target != nil || batch.Items[1].Target != nil {
					t.Fatal(batch)
				}
				for i, item := range batch.Items[2:] {
					p := want[i]
					if item.Target == nil || item.Target.UserID != p.UserID || item.Target.Handle != p.Handle || item.Target.Nickname != "同名" || !strings.Contains(item.Text, fmt.Sprintf("第%d项", p.UserID)) {
						t.Fatal(item, p)
					}
					req.SeenUserIDs = append(req.SeenUserIDs, p.UserID)
				}
				for _, row := range batch.Items {
					req.Recent = append(req.Recent, row.Text)
				}
				if count == 0 {
					break
				}
				want = want[count:]
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestHomeSellBatchesAndFirstListing(t *testing.T) {
	useHomeModel(t, func(raw json.RawMessage) any {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Error(err)
		}
		if fields["has_listed"] != nil {
			var in agent.SellInspirationInput
			if err := json.Unmarshal(raw, &in); err != nil {
				t.Error(err)
			}
			counts := []int{6, 5, 5, 4}
			if in.HasListed {
				m := 5 - len(in.TimeSuggestions)
				if in.HourlyRateCents == nil || len(in.Tags) == 0 || len(in.TimeSuggestions) == 0 {
					t.Error("missing listed context", in)
				}
				counts = []int{5 + (m+2)/3, 0, 5 + (m+1)/3, 5 + m/3}
			} else if in.HourlyRateCents != nil || len(in.Preferences)+len(in.TimeSuggestions)+len(in.Tags) != 0 {
				t.Error("unlisted data", in)
			}
			out := map[string][]string{}
			for i, kind := range []string{"skills", "times", "preferences", "valuation_or_tags"} {
				out[kind] = []string{}
				for j := 0; j < counts[i]; j++ {
					out[kind] = append(out[kind], fmt.Sprintf("%s第%d条建议", kind, j+1))
				}
			}
			return out
		}
		if fields["text"] != nil {
			tags := []string{}
			if strings.Contains(string(raw), "修老相机") {
				tags = append(tags, "修老相机")
			}
			if strings.Contains(string(raw), "产品经理") {
				tags = append(tags, "五年产品经理")
			}
			if strings.Contains(string(raw), "编造") {
				tags = append(tags, "不存在的特长")
			}
			return map[string]any{"tags": tags}
		}
		if string(fields["tags"]) != `["修老相机"]` {
			t.Error("valuation used unconfirmed tags", string(raw))
		}
		return map[string]any{"scores": map[string]int{"level": 2, "proof": 0, "scarcity": 1, "stakes": 1, "skills": 1, "brand": 0, "reach": 0, "charm": 0, "city": 0}, "explanation": "老相机维修经验", "tag_suggestions": []string{"补充修过的机型。"}}
	})
	withAPIConsoleSession(t, func(h http.Handler, listed *http.Cookie) {
		ctx := t.Context()
		login := serverRequest(ctx, h, "POST", "/api/auth/login", `{"email":"newcomer@example.test","password":"time-trading-demo"}`, nil)
		if login.Code != 200 {
			t.Fatal(login.Body)
		}
		unlisted := login.Result().Cookies()[0]
		for _, owner := range []*http.Cookie{nil, unlisted, listed} {
			resp := serverRequest(ctx, h, "POST", "/api/home/inspirations", `{"side":"sell"}`, owner)
			var batch inspiration.Batch
			if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &batch) != nil || batch.HasListed != (owner == listed) || len(batch.Items) != 20 {
				t.Fatal(resp.Body)
			}
			if !strings.HasPrefix(batch.Items[0].Text, "skills") || !strings.HasPrefix(batch.Items[2].Text, "preferences") || !strings.HasPrefix(batch.Items[3].Text, "valuation_or_tags") {
				t.Fatal(batch.Items[:4])
			}
			if resp := serverRequest(ctx, h, "POST", "/api/home/inspirations", `{"side":"sell","recent":["skills第1条建议"]}`, owner); resp.Code != 502 {
				t.Fatal("repeated suggestion", resp.Body)
			}
		}
		for _, tc := range []struct {
			owner *http.Cookie
			raw   string
			want  string
		}{
			{nil, `{"text":"做了五年产品经理，一小时能卖多少钱"}`, "五年产品经理"},
			{unlisted, `{"text":"这周末很空，想赚点外快"}`, ""},
			{unlisted, `{"text":"这周末很空，想赚点外快","supplement":"我会修老相机"}`, "修老相机"},
		} {
			resp := serverRequest(ctx, h, "POST", "/api/listing/intake", tc.raw, tc.owner)
			var out inspiration.Intake
			if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &out) != nil || !strings.Contains(tc.raw, out.Text) {
				t.Fatal(resp.Body)
			}
			if tc.want == "" {
				if len(out.SuggestedTags) != 0 || out.Question == "" {
					t.Fatal(out)
				}
			} else if !slices.Equal(out.SuggestedTags, []string{tc.want}) || out.Question != "" {
				t.Fatal(out)
			}
		}
		quote := serverRequest(ctx, h, "POST", "/api/listing/valuation", `{"tags":["修老相机"]}`, unlisted)
		if quote.Code != 200 || !strings.Contains(quote.Body.String(), "20000") {
			t.Fatal(quote.Body)
		}
		requireLLMError(t, serverRequest(ctx, h, "POST", "/api/listing/intake", `{"text":"编造"}`, nil), 502, "llm_invalid_response")
		requireLLMError(t, serverRequest(ctx, h, "POST", "/api/listing/intake", `{"text":"我的特长"}`, listed), 409, "already_listed")
		requireLLMError(t, serverRequest(ctx, h, "POST", "/api/listing/valuation", `{"tags":[]}`, nil), 400, "invalid_listing_tags")
		requireLLMError(t, serverRequest(ctx, h, "GET", "/api/listing", "", unlisted), 404, "listing_not_found")
		requireLLMError(t, serverRequest(ctx, h, "POST", "/api/home/inspirations", `{"side":"sell","user_id":1}`, unlisted), 400, "invalid_request")
		requireLLMError(t, serverRequest(ctx, h, "POST", "/api/home/inspirations", `{"side":"buy"}`, &http.Cookie{Name: "session_id", Value: "expired"}), 401, "unauthorized")
	})
}

func TestHomeBuyRejectsMismatchedTarget(t *testing.T) {
	useHomeModel(t, func(json.RawMessage) any {
		return map[string]any{
			"online":   "线上约一小时练面试",
			"offline":  "在上海散步一小时聊聊创业",
			"directed": []map[string]any{{"user_id": 900001, "text": "约一小时练摄影"}, {"user_id": 900002, "text": "约一小时练球"}},
		}
	})
	withAPIConsoleSession(t, func(h http.Handler, _ *http.Cookie) {
		resp := serverRequest(t.Context(), h, "POST", "/api/home/inspirations", `{"side":"buy"}`, nil)
		requireLLMError(t, resp, 502, "llm_invalid_response")
	})
}
