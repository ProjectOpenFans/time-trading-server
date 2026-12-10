package agent

import (
	"context"
	"encoding/json"
	"testing"

	"time-trading-server/internal/discovery"
	"time-trading-server/internal/llm"
)

func TestPersonAndNeedUseProductRateTable(t *testing.T) {
	scores := hourlyScores{Level: 3, Proof: 1, Scarcity: 1, Stakes: 2, Brand: 1, Charm: 1, City: -2}
	person := HourlyValuationOutput{Scores: &scores, Explanation: "可以请教产品工作。", TagSuggestions: []string{"补充负责的产品。"}}
	got, err := person.Quote("")
	if err != nil || got.SuggestedHourlyRateCents != 49000 || len(got.TagSuggestions) != 1 {
		t.Fatal(got, err)
	}
	scores.Scarcity = 2
	q, err := (NeedValuationOutput{Scores: &scores}).Quote(NeedValuationInput{})
	if err != nil || q.SuggestedHourlyRateCents != 55000 || q.IndependentHourlyRateCents != 55000 {
		t.Fatal(q, err)
	}
	scores.City = 0
	got, err = person.Quote("上海")
	if err != nil || got.SuggestedHourlyRateCents != 60000 {
		t.Fatal(got, err)
	}
	scores.City = -1
	if _, err := person.Quote("上海"); err == nil {
		t.Fatal("accepted an undefined city tier")
	}
	empty, err := (HourlyValuationOutput{}).Quote("")
	if err != nil || empty.SuggestedHourlyRateCents != 0 {
		t.Fatal(empty, err)
	}
}

func TestNeedCandidatePricing(t *testing.T) {
	neutral := hourlyScores{Level: 3, Proof: 1, Scarcity: 1, Stakes: 1, Brand: 1, Charm: 1}
	hobby := hourlyScores{Level: 1, Proof: 0, Scarcity: 0, Stakes: 2, Skills: 2, Brand: 1, Charm: 1}
	for _, tc := range []struct {
		name    string
		scores  hourlyScores
		rates   []int64
		matches string
		city    string
		want    int64
		basis   string
	}{
		{"hobby premium and lower asking price", hobby, []int64{100000, 20000}, `[{"user_id":1,"fit":"full","basis":"hobby"},{"user_id":2,"fit":"full","basis":"hobby"}]`, "", 30000, "full"},
		{"hobby below independent", neutral, []int64{20000}, `[{"user_id":1,"fit":"full","basis":"hobby"}]`, "", 20000, "full"},
		{"identity median ignores partial", neutral, []int64{100000, 70000, 5000}, `[{"user_id":1,"fit":"full","basis":"identity"},{"user_id":2,"fit":"full","basis":"identity"},{"user_id":3,"fit":"partial","basis":"identity"}]`, "", 85000, "full"},
		{"only partial geometric mean", neutral, []int64{80000, 100000}, `[{"user_id":1,"fit":"partial","basis":"identity"},{"user_id":2,"fit":"partial","basis":"identity"}]`, "", 60000, "partial"},
		{"out of town, missing price and invented id", neutral, []int64{0, 90000}, `[{"user_id":1,"fit":"full","basis":"identity"},{"user_id":2,"fit":"full","basis":"identity"},{"user_id":99,"fit":"full","basis":"identity"}]`, "上海市", 40000, "independent"},
		{"below five hundred rounds to tens", neutral, []int64{43500}, `[{"user_id":1,"fit":"full","basis":"identity"}]`, "", 44000, "full"},
		{"over five hundred rounds to fifties", neutral, []int64{52500}, `[{"user_id":1,"fit":"full","basis":"identity"}]`, "", 55000, "full"},
		{"highest representable rounded quote", neutral, []int64{9_223_372_036_854_775_800}, `[{"user_id":1,"fit":"full","basis":"identity"}]`, "", 9_223_372_036_854_775_000, "full"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var candidates []discovery.ValuationCandidate
			for i, rate := range tc.rates {
				c := discovery.ValuationCandidate{UserID: int64(i + 1), City: "上海"}
				if i == 1 {
					c.City = "北京"
				}
				if rate > 0 {
					c.HourlyRateCents = &rate
				}
				candidates = append(candidates, c)
			}
			output := NeedValuationOutput{Scores: &tc.scores}
			if err := json.Unmarshal([]byte(tc.matches), &output.Matches); err != nil {
				t.Fatal(err)
			}
			q, err := output.Quote(NeedValuationInput{City: new("上海"), Candidates: &candidates, OfflineCity: &tc.city})
			if err != nil || q.SuggestedHourlyRateCents != tc.want || q.Basis != tc.basis {
				t.Fatal(q, err)
			}
		})
	}
}

func TestValuationUsesExplicitGeography(t *testing.T) {
	scores := hourlyScores{Level: 3, Proof: 1, Scarcity: 2, Stakes: 2, Brand: 1, Charm: 1, City: 0}
	output := NeedValuationOutput{Scores: &scores, OfflineCity: new("上海")}
	in := NeedValuationInput{MeetingMode: new("online"), City: new("上海")}
	q, err := output.Quote(in)
	if err != nil || q.SuggestedHourlyRateCents != 55000 {
		t.Fatal(q, err)
	}
	in.MeetingMode = new("offline")
	in.OfflineCity = new("杭州")
	q, err = output.Quote(in)
	if err != nil || q.SuggestedHourlyRateCents != 50000 {
		t.Fatal(q, err)
	}
}

func TestNeedRetriesOneMalformedAssessment(t *testing.T) {
	calls := 0
	client := discoveryClient(t, func(context.Context, llm.Request) (llm.Result, error) {
		calls++
		if calls == 1 {
			return reply(llm.FinishStop, `{"request":"重复了输入"}`), nil
		}
		return reply(llm.FinishStop, `{"scores":{"level":3,"proof":1,"scarcity":2,"stakes":2,"skills":0,"brand":1,"reach":0,"charm":1,"city":-2}}`), nil
	})
	quote, err := client.ValueNeed(t.Context(), NeedValuationInput{Request: "约做过PE的人聊转行"})
	if err != nil || calls != 2 || quote.SuggestedHourlyRateCents != 55000 {
		t.Fatal(quote, calls, err)
	}
}
