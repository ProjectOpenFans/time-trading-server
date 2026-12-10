package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
)

func TestOpenExpiryUsesPublicFacts(t *testing.T) {
	for _, tc := range []struct {
		scenario, reason, block string
		gateCalls               int32
	}{
		{"calendar", "no_match", "空档", 0}, {"blocked", "no_match", "条件", 1},
		{"failed gate", "a2a_failed", "系统", 2}, {"failed angle", "a2a_failed", "系统", 1},
		{"different quotes", "no_deal", "总价", 1}, {"different durations", "no_deal", "协商", 1}, {"declined", "no_deal", "协商", 1},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			var gates atomic.Int32
			f := newFixture(t, "", "SELL_PRIVATE", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
				in, err := modelInput(r)
				if err != nil {
					return llm.Result{}, err
				}
				switch {
				case in["slots"] != nil:
					gates.Add(1)
					if tc.scenario == "blocked" {
						return answer(map[string]any{"reading": "GATE_INTERNAL", "block": "碰线", "pass": false})
					}
					if tc.scenario == "failed gate" {
						return answer(map[string]any{"pass": "broken"})
					}
					return answer(map[string]any{"reading": "GATE_INTERNAL", "pass": true})
				case in["side"] == nil:
					if tc.scenario == "failed angle" {
						return answer(map[string]any{"open": true})
					}
					return answer(map[string]any{"open": false})
				default:
					turn := input(t, r)
					if (tc.scenario == "different quotes" || tc.scenario == "different durations") && turn.Turn.Number == 1 {
						p := propose(turn.Brief.Slots[0].StartAt)
						if turn.Side == Seller {
							if tc.scenario == "different durations" {
								p.Contract.DurationMinutes = 45
							} else {
								p.Contract.HourlyRateCents = new(int64(20000))
							}
						}
						return answer(p)
					}
					return answer(turnOutput{Assessment: "A2A_PRIVATE", Choice: "no_deal", NoDealReason: "broker internal"})
				}
			}))
			slot := f.slot
			if tc.scenario == "calendar" {
				slot.StartAt = slot.StartAt.Add(-4 * time.Hour)
				slot.EndAt = slot.EndAt.Add(-4 * time.Hour)
			}
			publishOpen(f, []calendar.Slot{slot}, "线上交流", "BUY_PRIVATE")
			scanNext(t, f, true)
			if f.number("SELECT count(*) FROM a2a_jobs") != 0 {
				f.run()
			}
			d := f.detail()
			if d.Matching.Open || d.Matching.ClosedAt == nil || !d.Matching.ClosedAt.Equal(f.now()) {
				t.Fatal("initial-only request did not close when its work finished", d.Matching)
			}
			if d.Outcome == nil || d.Outcome.Reason != tc.reason || d.Outcome.Blocker == nil || d.Outcome.Suggestion == nil || !strings.Contains(*d.Outcome.Blocker, tc.block) || gates.Load() != tc.gateCalls {
				t.Fatal(d.Outcome, gates.Load())
			}
			output := *d.Outcome.Blocker + *d.Outcome.Suggestion
			if strings.Contains(output, "PRIVATE") || strings.Contains(output, "INTERNAL") || strings.Contains(output, "碰线") || (tc.scenario != "different quotes" && strings.Contains(output, "总价")) {
				t.Fatal("unsupported feedback", output)
			}
		})
	}
}

func TestMatchingRankRetryAndRecovery(t *testing.T) {
	var rankCalls, gates atomic.Int32
	f := newFixture(t, "", "", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
		in, err := modelInput(r)
		if err != nil {
			return llm.Result{}, err
		}
		switch {
		case in["slots"] != nil:
			gates.Add(1)
			return answer(map[string]any{"reading": "可谈", "pass": true})
		case in["candidates"] != nil:
			var entries []rankEntry
			if err := json.Unmarshal(in["candidates"], &entries); err != nil {
				return llm.Result{}, err
			}
			var rows []map[string]string
			for _, c := range entries {
				rows = append(rows, map[string]string{"key": c.Key, "tier": "可选", "reason": "能满足需求"})
			}
			switch rankCalls.Add(1) {
			case 1:
				rows = rows[1:]
			case 2:
				rows[0]["key"] = "unknown"
			}
			return answer(map[string]any{"reading": "比较完毕", "ranking": rows})
		default:
			return answer(map[string]any{"open": false})
		}
	}))
	start := f.now()
	slot := calendar.Slot{StartAt: start.Add(72 * time.Hour), EndAt: start.Add(74 * time.Hour)}
	if _, err := f.cal.Create(t.Context(), 2, calendar.AvailabilityInput{Slot: slot}); err != nil {
		t.Fatal(err)
	}
	for id := int64(4); id <= 8; id++ {
		listSeller(f, id, &slot)
	}
	publishOpen(f, []calendar.Slot{slot}, "读书交流", "")
	scanNext(t, f, true)
	if rankCalls.Load() != 2 || f.number("SELECT count(*) FROM a2a_jobs") != 0 || f.number("SELECT count(*) FROM matching_candidates WHERE state='passed'") != 6 {
		t.Fatal("invalid ranking was committed")
	}
	if !f.detail().Matching.Open || f.number("SELECT count(*) FROM matching_scans WHERE round='initial' AND state='failed'") != 1 {
		t.Fatal("initial rank failure ended a request with remaining scans")
	}
	f.now = func() time.Time { return start.Add(24 * time.Hour) }
	scanNext(t, f, true)
	if rankCalls.Load() != 3 || gates.Load() != 6 || f.number("SELECT count(*) FROM a2a_jobs") != 5 {
		t.Fatal("ranking did not recover from stored candidates")
	}
}

func TestExpiredScanCannotDispatch(t *testing.T) {
	var unix atomic.Int64
	var deadline time.Time
	f := newFixture(t, "", "", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
		in, err := modelInput(r)
		if err != nil {
			return llm.Result{}, err
		}
		if in["slots"] != nil {
			return answer(map[string]any{"pass": true, "reading": "可谈"})
		}
		unix.Store(deadline.Unix())
		return answer(map[string]any{"open": false})
	}))
	deadline = f.slot.EndAt
	unix.Store(f.now().Unix())
	f.now = func() time.Time { return time.Unix(unix.Load(), 0) }
	publishOpen(f, []calendar.Slot{f.slot}, "聊摄影", "")
	scanNext(t, f, true)
	scanNext(t, f, false)
	if f.number("SELECT count(*) FROM a2a_jobs") != 0 || f.number("SELECT count(*) FROM bookings") != 0 {
		t.Fatal("accepted an expired matching result")
	}
}

func TestMatchingTiesAndPriceNotes(t *testing.T) {
	candidates := map[string]candidate{"a": {id: 1}, "b": {id: 2}, "c": {id: 3}, "d": {id: 4}}
	for _, keys := range []string{`["a","b","c","d"]`, `["a","b","b","d"]`, `["a","b","c","x"]`, `["a","b","c"]`} {
		var ids []string
		if err := json.Unmarshal([]byte(keys), &ids); err != nil {
			t.Fatal(err)
		}
		var rows []map[string]any
		for i, key := range ids {
			rows = append(rows, map[string]any{"key": key, "tier": "可选", "reason": "公开依据", "same_as_above": i == 2})
		}
		data, err := json.Marshal(map[string]any{"reading": "平台记录", "ranking": rows})
		if err != nil {
			t.Fatal(err)
		}
		var out agent.MatchingRankOutput
		if err = json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		ordered, err := rankingOrder(out, candidates)
		if keys != `["a","b","c","d"]` {
			if !errors.Is(err, agent.ErrInvalidOutput) {
				t.Fatal("invalid permutation accepted", keys)
			}
			continue
		}
		if err != nil || ordered[0].id != 1 || ordered[3].id != 4 || !slices.Contains([]int64{2, 3}, ordered[1].id) {
			t.Fatal(ordered, err)
		}
	}
	full := publicRequest{Duration: new(int64(25)), Rate: new(int64(10000)), Total: new(int64(4167))}
	for _, tc := range []struct {
		request publicRequest
		rate    int64
		want    string
	}{
		{full, 9000, "不高于"}, {full, 12000, "比买家的¥41.67多¥8.33"},
		{publicRequest{Total: new(int64(60000))}, 80000, "可买45分钟"}, {publicRequest{Total: new(int64(60100))}, 80000, "可买45分钟"},
		{publicRequest{Total: new(int64(9))}, 100, "可买5分钟"}, {publicRequest{Total: new(int64(8))}, 100, "不足5分钟"}, {publicRequest{Total: new(int64(7))}, 100, "不足5分钟"},
		{publicRequest{Total: new(int64(200_000_000))}, 100_000_000, "可买60分钟"},
		{publicRequest{Total: new(int64(200_000_000))}, 1_200_000_100, "需要协商时价"},
		{publicRequest{Duration: new(int64(120)), Rate: new(int64(100)), Total: new(int64(200))}, 9_223_372_036_854_775_800, "超过单份合同100万元"},
	} {
		if got := priceNote(tc.request, tc.rate); !strings.Contains(got, tc.want) {
			t.Errorf("unexpected price note %q", got)
		}
	}
}

func TestSharedExcerptsComeFromIndividualPublicFields(t *testing.T) {
	seller := publicPerson{Name: "小林", Bio: "周末去街拍", Tags: []string{"街头人像", "摄影"}}
	basis := []string{"只想找熟人", "最多能花八百", "周末去街拍\n街头人像", "街头人像\n摄影", "", "街头人像", "去街拍", " 街头人像 ", "小林"}
	want := []string{"街头人像", "去街拍", "小林"}
	if got := seller.verifiedExcerpts(basis); !slices.Equal(got, want) {
		t.Fatalf("verified excerpts = %q, want %q", got, want)
	}
}
