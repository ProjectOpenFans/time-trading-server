package agent

import (
	"os"
	"testing"

	"time-trading-server/internal/discovery"
	"time-trading-server/internal/llm"
)

func TestProductValuationLive(t *testing.T) {
	if os.Getenv("HOME_BROKER_LIVE") != "1" {
		t.Skip("set HOME_BROKER_LIVE=1 to use the configured model")
	}
	model, err := llm.NewClient(os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_API_KEY"), os.Getenv("LLM_MODEL"))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := LoadCatalog(NewRegistry(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	client := NewRuntime(catalog, model).ForActor(Actor{})
	t.Run("confirmed_tags", func(t *testing.T) {
		q, err := client.ValueTags(t.Context(), []string{"产品经理5年", "伦敦留学", "开过一家咖啡店"}, "")
		if err != nil || q.SuggestedHourlyRateCents != 49000 || q.Explanation == "" || len(q.TagSuggestions) > 3 {
			t.Fatal(q, err)
		}
		t.Log(q.SuggestedHourlyRateCents, q.Explanation)
	})
	t.Run("open_request", func(t *testing.T) {
		in := NeedValuationInput{Request: "买90分钟，和PE转创业的人聊聊"}
		result, err := client.NeedValuation(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		q, err := result.Quote(in)
		if err != nil || q.IndependentHourlyRateCents != 55000 || q.SuggestedHourlyRateCents != 55000 {
			t.Fatal(q, result.Scores, err)
		}
		t.Log(q, result.Scores)
	})
	t.Run("local_hobby", func(t *testing.T) {
		candidates := []discovery.ValuationCandidate{
			{UserID: 1, City: "上海", Tags: []string{"投行董事总经理", "网球3.0"}, Bio: "周末打网球", HourlyRateCents: new(int64(100000))},
			{UserID: 2, City: "上海", Tags: []string{"在读研究生", "网球3.0"}, Bio: "周末约球", HourlyRateCents: new(int64(20000))},
			{UserID: 3, City: "北京", Tags: []string{"网球3.0"}, Bio: "周末约球", HourlyRateCents: new(int64(90000))},
		}
		in := NeedValuationInput{Request: "在上海找网球3.0的搭子对拉一小时，只要同水平。", OfflineCity: new("上海"), Candidates: &candidates}
		result, err := client.NeedValuation(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		q, err := result.Quote(in)
		if err != nil || q.Basis != "full" || q.SuggestedHourlyRateCents <= 0 || q.SuggestedHourlyRateCents >= 60000 {
			t.Fatal(q, err)
		}
		if result.Matches == nil {
			t.Fatal("missing candidate judgements")
		}
		for _, match := range *result.Matches {
			if match.Fit == "full" && match.Basis != "hobby" {
				t.Fatal(match)
			}
		}
		t.Log(q, *result.Matches)
	})
}
