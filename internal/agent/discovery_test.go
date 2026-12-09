package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/discovery"
	"time-trading-server/internal/llm"
)

func discoveryClient(t *testing.T, model modelFunc) *Client {
	t.Helper()
	catalog, err := LoadCatalog(NewRegistry(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	return NewRuntime(catalog, model).ForActor(Actor{})
}

func TestDiscoveryCardEvidenceAndContractRetry(t *testing.T) {
	p := discovery.Person{ID: "9", City: "上海", Bio: "陪你看展", Nickname: "安娜", Tags: []string{"策展8年", "留学", "讲过40场", "带过200人"}}
	calls := 0
	var original string
	client := discoveryClient(t, func(_ context.Context, r llm.Request) (llm.Result, error) {
		calls++
		raw := contentOf(t, r.Messages[len(r.Messages)-1])
		var input DiscoveryCardInput
		if err := json.Unmarshal([]byte(raw), &input); err != nil || len(input.People) != 1 || !reflect.DeepEqual(p.Tags, input.People[0].Tags) || input.People[0].City != "上海" || len(input.Lanes) != 6 {
			t.Fatal(input, err)
		}
		if string(r.ExtraBody["temperature"]) != "0" || len(r.Tools) != 0 {
			t.Fatal(r)
		}
		row := `{"id":"9","identity":true,"facts":{"time":"8年","years":8,"scale":[],"cred":["奖"," 奖 "]},"second":false,"buy":2,"form":"do","target":{"who":"","goal":""},"look":30,"lane":"未分类"}`
		if calls == 1 {
			original = raw
			row = strings.Replace(row, `"buy":2`, `"buy":3`, 1)
		} else if raw != original {
			t.Fatal("input changed on retry")
		}
		return reply(llm.FinishStop, `{"scores":[`+row+`]}`), nil
	})
	got, err := client.ScoreCards(t.Context(), []discovery.Person{p})
	if err != nil || calls != 2 || got["9"] != (discovery.CardScore{Look: 24, Clear: 13, Lane: "其他"}) {
		t.Fatal(got, calls, err)
	}
	for _, tc := range []struct {
		identity, second bool
		duration         string
		scale, cred      []string
		want             int64
	}{
		{false, true, "8年", nil, []string{"奖"}, 5}, {true, false, "", nil, nil, 11}, {true, false, "", []string{"40场"}, nil, 18},
		{true, true, "", nil, nil, 24}, {true, false, "", nil, []string{"甲奖", "乙奖"}, 30},
	} {
		if got := lookScore(new(int64(50)), tc.identity, tc.second, tc.duration, tc.scale, tc.cred); got != tc.want {
			t.Fatal(tc, got)
		}
	}
	for _, tc := range []struct {
		buy             int64
		form, who, goal string
		want            int64
	}{{0, "", "", "", 0}, {1, "", "", "", 4}, {2, "other", "", "", 8}, {2, "do", "", "", 11}, {2, "talk", "初学者", "", 15}, {2, "do", "", "一份简历", 15}} {
		if got := clearScore(new(int64(-1)), tc.buy, tc.form, tc.who, tc.goal); got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestDiscoveryFitEvidenceProjectionAndBatchIDs(t *testing.T) {
	people := []discovery.Person{{ID: "1", Tags: []string{}}, {ID: "2", Tags: []string{}}, {ID: "3", Tags: []string{}}, {ID: "4", Tags: []string{}}}
	row := func(id, pairs string) string { return fmt.Sprintf(`{"id":"%s","pairs":[%s],"fit":12}`, id, pairs) }
	hobby := `{"kind":"同好","mine":"网球","theirs":"网球4.5","main":false}`
	main := `{"kind":"进阶","mine":"工程师","theirs":"资深工程师","main":true}`
	bad := `{"kind":"同行","mine":"职业","theirs":"职业","main":true}`
	blank := `{"kind":"互补","mine":" ","theirs":"项目","main":true}`
	entries := []string{row("1", bad+","+blank), row("2", hobby+","+hobby), row("3", main), row("4", hobby+","+strings.Replace(hobby, "网球", "羽毛球", 1))}
	invalid := false
	calls := 0
	viewer := discovery.Person{ID: "91", Nickname: "访客", Bio: "工程师", City: "香港", Tags: []string{"网球"}}
	client := discoveryClient(t, func(_ context.Context, r llm.Request) (llm.Result, error) {
		calls++
		input := contentOf(t, r.Messages[len(r.Messages)-1])
		if strings.Contains(input, "city") || strings.Contains(input, "香港") || strings.Contains(input, "91") || string(r.ExtraBody["temperature"]) != "0" {
			t.Fatal(input)
		}
		if invalid {
			entries[2] = entries[1]
		}
		return reply(llm.FinishStop, `{"scores":[`+strings.Join(entries, ",")+`]}`), nil
	})
	got, err := client.ScoreFits(t.Context(), viewer, people)
	if err != nil || !reflect.DeepEqual(got, map[string]int64{"1": 4, "2": 16, "3": 24, "4": 24}) {
		t.Fatal(got, err)
	}
	invalid = true
	got, err = client.ScoreFits(t.Context(), viewer, people)
	if !errors.Is(err, ErrInvalidOutput) || got != nil || calls != 3 {
		t.Fatalf("duplicate ID batch: %v %v, %d calls", got, err, calls)
	}
}

func TestDiscoveryScoringRetryLimits(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{{&llm.UpstreamError{StatusCode: 429}, 3}, {&llm.UpstreamError{StatusCode: 503}, 3}, {llm.ErrUpstream, 3}, {ErrOutputTruncated, 3}, {ErrInvalidOutput, 2}, {&llm.UpstreamError{StatusCode: 401}, 1}} {
		calls := 0
		_, err := retryScoring(t.Context(), []time.Duration{0, 0}, func() (int, error) { calls++; return 0, tc.err })
		if !errors.Is(err, tc.err) || calls != tc.want {
			t.Fatal(tc, calls, err)
		}
	}
}
