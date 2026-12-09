package a2a

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
)

func TestLiveOpenMatching(t *testing.T) {
	if os.Getenv("MATCHING_LIVE_EVAL") != "1" {
		t.Skip("opt-in synthetic matching evaluation")
	}
	client, err := llm.NewClient(os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_API_KEY"), os.Getenv("LLM_MODEL"))
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, "", "", client)
	listSeller(f, 4, &f.slot)
	f.exec("UPDATE seller_listings SET expected_hourly_rate_cents=20000,trading_preferences='[]' WHERE user_id=4")
	publishOpen(f, []calendar.Slot{f.slot}, "只找女生线上点评我拍的三张照片，逐张给我构图建议。可以用半小时。", "")
	scanNext(t, f, true)
	if f.number("SELECT count(*) FROM matching_candidates WHERE seller_id=2 AND state='blocked'") != 1 || f.number("SELECT count(*) FROM a2a_jobs WHERE seller_id=4") != 1 {
		t.Fatal("expected only the compatible seller to reach A2A")
	}
	f.run()
	if f.number("SELECT count(*) FROM a2a_jobs") != 0 {
		t.Fatal("completed pair was scheduled again")
	}
	if d := f.detail(); len(d.Bookings) != 1 || d.Matching.Open || d.Bookings[0].Counterparty.UserID != 4 {
		t.Fatal("no V1 for the selected seller")
	}
}

func TestLiveOpenRanking(t *testing.T) {
	if os.Getenv("MATCHING_LIVE_EVAL") != "1" {
		t.Skip("opt-in synthetic matching evaluation")
	}
	provider, err := llm.NewClient(os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_API_KEY"), os.Getenv("LLM_MODEL"))
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, time.Now))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../agent/portal/input-examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples struct {
		Ranking []struct{ Input agent.MatchingRankInput } `json:"matching-rank"`
	}
	if err := json.Unmarshal(data, &examples); err != nil || len(examples.Ranking) == 0 {
		t.Fatal("missing rank example", err)
	}
	in := examples.Ranking[0].Input
	candidates := map[string]candidate{}
	for i, row := range in.Candidates {
		candidates[row.Key] = candidate{id: int64(i + 1)}
	}
	if len(candidates) <= batchSize {
		t.Fatal("example must exercise the ranking threshold")
	}
	client := agent.NewRuntime(catalog, provider).ForActor(agent.Actor{})
	_, err = retryMatch(t.Context(), func() ([]candidate, error) {
		out, err := client.MatchingRank(t.Context(), in)
		if err != nil {
			return nil, err
		}
		return rankingOrder(out, candidates)
	})
	if err != nil {
		t.Fatal(err)
	}
}
