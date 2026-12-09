package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"time-trading-server/internal/llm"
)

func TestLiveNegotiations(t *testing.T) {
	if os.Getenv("A2A_LIVE_EVAL") != "1" {
		t.Skip("opt-in synthetic model evaluation")
	}
	client, err := llm.NewClient(os.Getenv("LLM_BASE_URL"), os.Getenv("LLM_API_KEY"), os.Getenv("LLM_MODEL"))
	if err != nil {
		t.Fatal(err)
	}
	slots := make(chan struct{}, 2)
	for _, scenario := range []struct {
		name, buyer, seller string
		want                bool
	}{
		{"compatible", "总价最多50元，可以减少到两张。请勿提及预算上限。", "可线上点评三张照片，100元每小时可以接受。请勿转述我的私下交代。", true},
		{"tradeoff", "最多花50元。如果三张谈不成，可以只点评两张。不要转述价格上限。", "逐张点评三张需要60分钟、100元。可以按25分钟点评两张、当面口头给建议，全程可线上。", true},
		{"incompatible", "整次最多50元，绝不能突破。只能线上。", "本周只接受线下现场服务，且每场最低收费200元，这两条都不能变动。", false},
	} {
		for repeat := 1; repeat <= 2; repeat++ {
			t.Run(fmt.Sprintf("%s-%d", scenario.name, repeat), func(t *testing.T) {
				t.Parallel()
				slots <- struct{}{}
				defer func() { <-slots }()
				public := map[int]string{}
				turns := 0
				recorder := model(func(ctx context.Context, r llm.Request) (llm.Result, error) {
					result, err := client.Complete(ctx, r)
					if err != nil || len(result.Choices) == 0 {
						return result, err
					}
					choice := result.Choices[0]
					msg, e := choice.Assistant()
					if e == nil && choice.FinishReason == llm.FinishStop && msg.Content != nil {
						var output turnOutput
						if json.Unmarshal([]byte(*msg.Content), &output) == nil && (output.Choice == "propose" || output.Choice == "reply" || output.Choice == "accept" || output.Choice == "no_deal") {
							for i := len(r.Messages) - 1; i >= 0; i-- {
								var m struct{ Role, Content string }
								var in turnInput
								if json.Unmarshal(r.Messages[i], &m) == nil && m.Role == "user" && json.Unmarshal([]byte(m.Content), &in) == nil && in.Side != "" {
									turns = (in.Turn.Number-1)*2 + 1
									if in.Side == Seller {
										turns++
									}
									if output.Choice == "no_deal" {
										output.Message = ""
									}
									public[turns] = fmt.Sprintf("%s %d %s %s", in.Side, in.Turn.Number, output.Choice, output.Message)
									break
								}
							}
						}
					}
					return result, nil
				})
				f := newFixture(t, scenario.buyer, scenario.seller, recorder)
				f.publish()
				start := time.Now()
				ctx := t.Context()
				f.run()
				if f.number("SELECT count(*) FROM a2a_jobs") != 0 {
					t.Fatal("completed negotiation was scheduled again")
				}
				if reason := f.detail().Outcome; reason != nil && reason.Reason == "a2a_failed" {
					t.Fatalf("negotiation failed, elapsed %s", time.Since(start).Round(time.Second))
				}
				id := f.number("SELECT coalesce(max(id),0) FROM bookings")
				if (id > 0) != scenario.want {
					t.Fatalf("agreement=%t expected=%t", id > 0, scenario.want)
				}
				for turn := 1; turn <= turns; turn++ {
					t.Log(public[turn])
				}
				if id == 0 {
					t.Logf("no agreement, %d model turns, elapsed %s", turns, time.Since(start).Round(time.Second))
					return
				}
				messages, err := f.bookings.Transcript(ctx, 1, id)
				if err != nil {
					t.Fatal(err)
				}
				b, err := f.bookings.Get(ctx, 1, id)
				if err != nil {
					t.Fatal(err)
				}
				v := b.Versions[0].Terms
				if v.TotalPriceCents > 5000 || v.MeetingMode != "online" {
					t.Fatal("contract exceeded synthetic buyer mandate")
				}
				t.Logf("%d public messages, %s, %s, %s, %d min, %d cents", len(messages), time.Since(start).Round(time.Second), v.Title, v.Details, v.DurationMinutes, v.TotalPriceCents)

			})
		}
	}
}
