package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
)

func TestOpenMatchingRescanAndNewListing(t *testing.T) {
	var gates atomic.Int32
	var ranked []int
	f := newFixture(t, "", "", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
		in, err := modelInput(r)
		if err != nil {
			return llm.Result{}, err
		}
		switch {
		case in["slots"] != nil:
			gates.Add(1)
			return answer(map[string]any{"reading": "可以谈", "pass": true})
		case in["side"] != nil:
			return answer(turnOutput{Assessment: "没有谈成", Choice: "no_deal", NoDealReason: "条件还没谈定。"})
		case in["candidates"] != nil:
			var rows []struct {
				Key    string
				Seller publicPerson
			}
			if err := json.Unmarshal(in["candidates"], &rows); err != nil {
				return llm.Result{}, err
			}
			ranked = append(ranked, len(rows))
			slices.SortFunc(rows, func(a, b struct {
				Key    string
				Seller publicPerson
			}) int {
				return strings.Compare(b.Seller.Name, a.Seller.Name)
			})
			var output []map[string]string
			for _, row := range rows {
				entry := map[string]string{"key": row.Key, "tier": "首选", "reason": "符合主题"}
				if row.Seller.Name == "摄影师15" || row.Seller.Name == "摄影师14" {
					output = append([]map[string]string{entry}, output...)
				} else {
					output = append(output, entry)
				}
			}
			return answer(map[string]any{"reading": "比较人选", "ranking": output})
		default:
			return answer(map[string]any{"open": false})
		}
	}))
	start := f.now()
	slot := calendar.Slot{StartAt: start.Add(72 * time.Hour), EndAt: start.Add(74 * time.Hour)}
	if _, err := f.cal.Create(t.Context(), 2, calendar.AvailabilityInput{Slot: slot}); err != nil {
		t.Fatal(err)
	}
	for id := int64(4); id <= 13; id++ {
		listSeller(f, id, &slot)
	}
	listSeller(f, 14, nil)
	publishOpen(f, []calendar.Slot{slot}, "找人聊摄影", "")
	if f.number("SELECT count(*) FROM matching_scans WHERE buy_request_id=?", f.requestID) != 3 {
		t.Fatal("expected initial, 24-hour and final scans")
	}
	scanNext(t, f, true)
	for range 5 {
		f.run()
	}
	if f.number("SELECT count(*) FROM matching_candidates WHERE state='declined'") != 5 || !f.detail().Matching.Open {
		t.Fatal("one pair closed the open request")
	}
	if _, err := f.cal.Create(t.Context(), 14, calendar.AvailabilityInput{Slot: slot}); err != nil {
		t.Fatal(err)
	}
	day := start.Add(24 * time.Hour)
	f.now = func() time.Time { return day }
	listSeller(f, 15, &slot)
	scanNext(t, f, true)
	if !slices.Equal(ranked, []int{11, 8}) || gates.Load() != 13 || f.number("SELECT count(*) FROM a2a_jobs WHERE seller_id IN (14,15)") != 2 {
		t.Fatal(ranked, gates.Load())
	}
	scanNext(t, f, true)
	if f.number("SELECT count(*) FROM a2a_jobs") != 5 || gates.Load() != 13 {
		t.Fatal("forward and reverse duplicated a negotiation")
	}
	listSeller(f, 16, &slot)
	scanNext(t, f, true)
	if len(ranked) != 2 || gates.Load() != 14 || f.number("SELECT count(*) FROM a2a_jobs WHERE seller_id=16") != 1 {
		t.Fatal("reverse scan must use only gate and angle")
	}
	scanNext(t, f, false)
	var claimed []job
	for range 5 {
		j, err := f.claim(t.Context())
		if err != nil || j.id == 0 {
			t.Fatal(j, err)
		}
		claimed = append(claimed, j)
	}
	if extra, err := f.claim(t.Context()); err != nil || extra.id != 0 {
		t.Fatal("sixth concurrent pair", extra, err)
	}
	if err := f.end(t.Context(), claimed[0], Declined, nil); err != nil {
		t.Fatal(err)
	}
	if next, err := f.claim(t.Context()); err != nil || next.id == 0 {
		t.Fatal("reverse candidate not dispatched", next, err)
	}
}

func TestMatchingScheduleCoalescesAtCutoff(t *testing.T) {
	for _, tc := range []struct {
		hours int
		due   []int64
	}{{1, []int64{0}}, {24, []int64{0}}, {25, []int64{0, 1}}, {36, []int64{0, 12}}, {48, []int64{0, 24}}, {49, []int64{0, 24, 25}}, {72, []int64{0, 24, 48}}, {96, []int64{0, 24, 48}}} {
		t.Run(fmt.Sprint(tc.hours), func(t *testing.T) {
			f := newFixture(t, "", "", nil)
			start := f.now()
			from := start.Add(time.Duration(tc.hours) * time.Hour)
			publishOpen(f, []calendar.Slot{{StartAt: from, EndAt: from.Add(30 * time.Minute)}}, "一起读书", "")
			rows, err := f.db.Query("SELECT due_at FROM matching_scans WHERE buy_request_id=? ORDER BY due_at", f.requestID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var got []int64
			for rows.Next() {
				var due int64
				if err := rows.Scan(&due); err != nil {
					t.Fatal(err)
				}
				got = append(got, (due-start.Unix())/3600)
			}
			if err := rows.Err(); err != nil || !slices.Equal(got, tc.due) {
				t.Fatal(got, err)
			}
		})
	}
}

func TestMatchingLeaseRecoveryAndClosedPublication(t *testing.T) {
	f := newFixture(t, "", "", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
		in, err := modelInput(r)
		if err != nil {
			return llm.Result{}, err
		}
		if in["slots"] != nil {
			return answer(map[string]any{"reading": "可谈", "pass": true})
		}
		return answer(map[string]any{"open": false})
	}))
	publishOpen(f, []calendar.Slot{f.slot}, "聊摄影", "")
	stale, err := f.claimScan(t.Context())
	if err != nil || stale.id == 0 {
		t.Fatal(stale, err)
	}
	scanNext(t, f, false)
	at := f.now().Add(scanLease + time.Second)
	f.now = func() time.Time { return at }
	scanNext(t, f, true)
	if err := f.finishScan(t.Context(), stale, "failed", nil); !errors.Is(err, errSuperseded) {
		t.Fatal("stale scan committed", err)
	}
	j, err := f.claim(t.Context())
	if err != nil || j.id == 0 {
		t.Fatal(j, err)
	}
	f.exec("UPDATE buy_request_publications SET matching_closed_at=?,matching_close_reason='stopped' WHERE buy_request_id=?", at.Unix(), f.requestID)
	listSeller(f, 4, &f.slot)
	if _, err := f.agree(t.Context(), j, Contract{Slot: f.slot}, nil); !errors.Is(err, errSuperseded) {
		t.Fatal("late agreement committed", err)
	}
	if f.number("SELECT count(*) FROM bookings") != 0 || f.number("SELECT count(*) FROM matching_scans WHERE state='pending'") != 0 {
		t.Fatal("stopped request still finds people")
	}
}

func TestReverseAndFinalScanUseTheirOwnWindows(t *testing.T) {
	var want []calendar.Slot
	sameWindows := func(got []calendar.Slot) bool {
		return slices.EqualFunc(got, want, func(window, expected calendar.Slot) bool {
			return window.StartAt.Format(time.RFC3339) == formatTime(expected.StartAt) && window.EndAt.Format(time.RFC3339) == formatTime(expected.EndAt)
		})
	}
	f := newFixture(t, "", "", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
		in, err := modelInput(r)
		if err != nil {
			return llm.Result{}, err
		}
		switch {
		case in["side"] != nil:
			turn := input(t, r)
			if turn.Brief == nil || !sameWindows(turn.Brief.Request.Windows) || len(turn.Brief.Slots) != len(want) {
				return llm.Result{}, errors.New("broker received windows outside the scan")
			}
			if turn.Side == Buyer {
				return answer(propose(turn.Brief.Slots[0].StartAt))
			}
			return answer(accept())
		case in["slots"] != nil:
			var req publicRequest
			if err := json.Unmarshal(in["request"], &req); err != nil {
				return llm.Result{}, err
			}
			if !sameWindows(req.Windows) {
				t.Errorf("gate windows %v, want %v", req.Windows, want)
			}
			return answer(map[string]any{"reading": "可谈", "pass": true})
		default:
			return answer(map[string]any{"open": false, "why": "卖家私密偏好", "basis": []string{"卖家私密偏好"}})
		}
	}))
	start := f.now()
	window := func(hours int) calendar.Slot {
		at := start.Add(time.Duration(hours) * time.Hour)
		return calendar.Slot{StartAt: at, EndAt: at.Add(time.Hour)}
	}
	near, mid, far := window(16), window(36), window(72)
	publishOpen(f, []calendar.Slot{near, mid, far}, "交流作品", "")
	scanNext(t, f, true)
	if f.number("SELECT count(*) FROM a2a_jobs") != 0 {
		t.Fatal("first scan found an unavailable seller")
	}
	f.now = func() time.Time { return start.Add(12 * time.Hour) }
	listSeller(f, 4, &near)
	for _, slot := range []calendar.Slot{mid, far} {
		if _, err := f.cal.Create(t.Context(), 4, calendar.AvailabilityInput{Slot: slot}); err != nil {
			t.Fatal(err)
		}
	}
	want = []calendar.Slot{mid, far}
	scanNext(t, f, true)
	j, err := f.claim(t.Context())
	if err != nil || j.seller != 4 || !slices.Equal(j.windows, want) || len(j.publicExcerpts) != 0 {
		t.Fatal(j, err)
	}
	revised, err := f.agree(t.Context(), j, Contract{Slot: near}, nil)
	if err != nil || !slices.Equal(revised, want) || f.number("SELECT count(*) FROM bookings") != 0 {
		t.Fatal("reverse scan accepted its excluded window", revised, err)
	}
	if err := f.end(t.Context(), j, Declined, nil); err != nil {
		t.Fatal(err)
	}
	f.now = func() time.Time { return start.Add(24 * time.Hour) }
	scanNext(t, f, true)
	cutoff := start.Add(48 * time.Hour)
	f.now = func() time.Time { return cutoff }
	listSeller(f, 5, &far)
	want = []calendar.Slot{far}
	scanNext(t, f, true)
	listSeller(f, 6, &far)
	if d := f.detail(); !d.Matching.Open || d.Matching.DeadlineAt == nil || !d.Matching.DeadlineAt.Equal(cutoff) ||
		f.number("SELECT count(*) FROM matching_scans WHERE round='reverse'") != 1 || f.number("SELECT count(*) FROM a2a_jobs") != 1 {
		t.Fatal(d.Matching)
	}
	f.now = func() time.Time { return cutoff.Add(time.Minute) }
	f.run()
	d := f.detail()
	if d.Matching.Open || d.Matching.ClosedAt == nil || !d.Matching.ClosedAt.Equal(f.now()) || len(d.Bookings) != 1 || d.Bookings[0].Counterparty.UserID != 5 {
		t.Fatal(d)
	}
	scanNext(t, f, false)
}

func TestInitialOnlyRequestCannotStartReverseWhileNegotiating(t *testing.T) {
	f := newFixture(t, "", "", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
		fields, err := modelInput(r)
		if err != nil {
			return llm.Result{}, err
		}
		if fields["slots"] != nil {
			return answer(map[string]any{"pass": true, "reading": "可以谈"})
		}
		return answer(map[string]any{"open": false})
	}))
	slot := calendar.Slot{StartAt: f.now().Add(2 * time.Hour), EndAt: f.now().Add(3 * time.Hour)}
	if _, err := f.cal.Create(t.Context(), 2, calendar.AvailabilityInput{Slot: slot}); err != nil {
		t.Fatal(err)
	}
	publishOpen(f, []calendar.Slot{slot}, "读书交流", "")
	scanNext(t, f, true)
	listSeller(f, 4, &slot)
	if d := f.detail(); !d.Matching.Open || d.Matching.DeadlineAt != nil || f.number("SELECT count(*) FROM matching_scans") != 1 {
		t.Fatal(d.Matching)
	}
	scanNext(t, f, false)
	j, err := f.claim(t.Context())
	if err != nil || j.seller != 2 {
		t.Fatal(j, err)
	}
	at := f.now().Add(time.Minute)
	f.now = func() time.Time { return at }
	if err = f.end(t.Context(), j, Declined, nil); err != nil {
		t.Fatal(err)
	}
	if d := f.detail(); d.Matching.Open || d.Matching.DeadlineAt == nil || !d.Matching.DeadlineAt.Equal(at) || !d.Matching.ClosedAt.Equal(at) {
		t.Fatal(d.Matching)
	}
}
