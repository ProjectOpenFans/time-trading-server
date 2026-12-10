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

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
)

func publishOpen(f *fixture, windows []calendar.Slot, topic, private string) {
	f.t.Helper()
	draft, _, err := f.requests.Create(f.t.Context(), buyrequest.Owner{UserID: 1}, buyrequest.Patch{
		Title: buyrequest.Set(topic), Details: buyrequest.Set(topic), MeetingMode: buyrequest.Set("online"),
		ExpectedTotalPriceCents: buyrequest.Set(new(int64(60000))), TimeWindows: buyrequest.Set(windows), PrivateNotes: buyrequest.Set(private),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.requestID = draft.ID
	f.publish()
}

func listSeller(f *fixture, id int64, slot *calendar.Slot) {
	f.t.Helper()
	f.exec(`INSERT INTO users(id,email,password_hash,created_at,updated_at) VALUES(?,?,'h',0,0) ON CONFLICT(id) DO NOTHING`, id, fmt.Sprintf("s%d@test", id))
	f.exec(`INSERT INTO profiles(user_id,handle,nickname,gender,city,created_at,updated_at) VALUES(?,?,?,'female','上海',0,0) ON CONFLICT(user_id) DO NOTHING`, id, fmt.Sprintf("SK%d", id), fmt.Sprintf("摄影师%d", id))
	f.exec(`INSERT INTO seller_listings(user_id,first_listed_at,updated_at,bio,expected_hourly_rate_cents,trading_preferences) VALUES(?,?,?,'周末拍街头人像',80000,'["SELL_PRIVATE"]')`, id, f.now().UnixMicro(), f.now().UnixMicro())
	f.exec("INSERT INTO listing_tags(user_id,position,tag) VALUES(?,0,'街头人像')", id)
	if slot != nil {
		if _, err := f.cal.Create(f.t.Context(), id, calendar.AvailabilityInput{Slot: *slot}); err != nil {
			f.t.Fatal(err)
		}
	}
}

func scanNext(t *testing.T, f *fixture, want bool) {
	t.Helper()
	worked, err := f.ProcessMatching(t.Context())
	if err != nil || worked != want {
		t.Fatalf("scan worked=%t, want %t, err=%v", worked, want, err)
	}
}

func modelInput(r llm.Request) (map[string]json.RawMessage, error) {
	var message struct{ Content string }
	if err := json.Unmarshal(r.Messages[len(r.Messages)-1], &message); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	err := json.Unmarshal([]byte(message.Content), &fields)
	return fields, err
}

func TestOpenMatchingConcurrentAgreements(t *testing.T) {
	const privateWhat = "安排在请假日更合适"
	const privateWhy = "只想找熟人陪拍"
	var ranks, gates, angles, accepts atomic.Int32
	ready := make(chan struct{})
	client := model(func(ctx context.Context, r llm.Request) (llm.Result, error) {
		fields, err := modelInput(r)
		if err != nil {
			return llm.Result{}, err
		}
		raw, _ := json.Marshal(fields)
		has := func(s string) bool { return strings.Contains(string(raw), s) }
		if fields["side"] == nil && len(r.Tools) != 0 {
			t.Error("matching scene offered tools")
		}
		switch {
		case fields["side"] != nil:
			in := input(t, r)
			if has("GATE_INTERNAL") || has("RANK_INTERNAL") || has(privateWhat) || has(privateWhy) || (in.Side == Seller && has("BUY_PRIVATE")) || (in.Side == Buyer && has("SELL_PRIVATE")) {
				t.Error("private matching data reached a broker")
			}
			if in.Brief == nil || in.Brief.Request.Kind != "开放委托" || len(in.Brief.Request.Windows) != 2 || len(in.Brief.Slots) != 1 {
				return llm.Result{}, fmt.Errorf("missing open request windows")
			}
			wantExcerpts := []string{"街头人像"}
			if in.Brief.Seller.Name == "小林" {
				wantExcerpts = nil
			}
			if !slices.Equal(in.Brief.PublicExcerpts, wantExcerpts) {
				t.Errorf("%s broker received excerpts %q, want %q", in.Side, in.Brief.PublicExcerpts, wantExcerpts)
			}
			if in.Side == Buyer {
				return answer(propose(in.Brief.Slots[0].StartAt))
			}
			if accepts.Add(1) == 5 {
				close(ready)
			}
			select {
			case <-ready:
				return answer(accept())
			case <-ctx.Done():
				return llm.Result{}, ctx.Err()
			}
		case fields["candidates"] != nil:
			iteration := ranks.Add(1)
			if !has("BUY_PRIVATE") || !has("SELL_PRIVATE") || !has(privateWhat) || !has(privateWhy) || has("GATE_INTERNAL") {
				t.Error("wrong ranking materials")
			}
			var pool []struct{ Key, PriceNote string }
			var entries []map[string]string
			if err := json.Unmarshal(fields["candidates"], &pool); err != nil {
				return llm.Result{}, err
			}
			if len(pool) != 6 || !has("可买45分钟") {
				t.Errorf("expected six candidates and budget conversion")
			}
			for _, c := range pool {
				entries = append(entries, map[string]string{"key": c.Key, "reason": "RANK_INTERNAL", "tier": "首选"})
			}
			if iteration == 1 {
				entries[0]["key"] = entries[1]["key"]
			}
			return answer(map[string]any{"reading": "RANK_INTERNAL", "ranking": entries})
		case fields["slots"] != nil:
			gates.Add(1)
			if !has("BUY_PRIVATE") || !has("SELL_PRIVATE") || fields["slots"] == nil {
				t.Error("missing gate materials")
			}
			lead := "街头人像"
			if strings.Contains(string(fields["seller"]), "小林") {
				lead = "SELL_PRIVATE"
			}
			return answer(map[string]any{"reading": "GATE_INTERNAL", "pass": true, "lead": lead})
		default:
			angles.Add(1)
			if !has("BUY_PRIVATE") || !has("SELL_PRIVATE") || has("GATE_INTERNAL") || fields["slots"] != nil {
				t.Error("incorrect platform angle materials")
			}
			if fields["lead"] == nil {
				return answer(map[string]any{"open": false})
			}
			if string(fields["lead"]) != `"街头人像"` {
				t.Error("invalid lead reached angle")
			}
			return answer(map[string]any{"open": true, "what": privateWhat, "why": privateWhy, "basis": []string{"街头人像", "周末拍街头人像", privateWhy}})
		}
	})
	f := newFixture(t, "", "SELL_PRIVATE", client)
	f.slot.StartAt = f.slot.StartAt.Add(48 * time.Hour)
	f.slot.EndAt = f.slot.EndAt.Add(48 * time.Hour)
	if _, err := f.cal.Create(t.Context(), 2, calendar.AvailabilityInput{Slot: f.slot}); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE seller_listings SET expected_hourly_rate_cents=80000 WHERE user_id=2")
	for id := int64(4); id <= 8; id++ {
		listSeller(f, id, &f.slot)
	}
	listSeller(f, 1, &f.slot)
	first := calendar.Slot{StartAt: f.now().Add(time.Hour), EndAt: f.now().Add(2 * time.Hour)}
	publishOpen(f, []calendar.Slot{first, f.slot}, "一起讨论摄影", "BUY_PRIVATE")
	scanNext(t, f, true)
	if gates.Load() != 6 || angles.Load() != 6 || ranks.Load() != 2 || f.number("SELECT count(*) FROM a2a_jobs") != 5 || f.number("SELECT count(*) FROM matching_candidates WHERE seller_id=2 AND what='' AND why=''") != 1 {
		t.Fatal("incorrect pipeline", gates.Load(), angles.Load(), ranks.Load())
	}
	if f.number(`SELECT count(*) FROM matching_candidates WHERE public_excerpts='["街头人像","周末拍街头人像"]'`) != 5 {
		t.Fatal("matching stored unverified or incomplete excerpts")
	}
	f.exec("UPDATE seller_listings SET bio='工作日可约' WHERE user_id BETWEEN 4 AND 8")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	results := make(chan error, 5)
	for range 5 {
		go func() {
			worked, err := f.ProcessNext(ctx)
			if err == nil && !worked {
				err = fmt.Errorf("no pair to negotiate")
			}
			results <- err
		}()
	}
	for range 5 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	d := f.detail()
	if len(d.Bookings) != 5 || d.Matching.SlotsUsed != 5 || !d.Matching.Open || f.number("SELECT count(*) FROM matching_candidates WHERE state='full'") != 0 || f.number("SELECT count(*) FROM a2a_jobs") != 0 {
		t.Fatal("concurrent results", d)
	}
	var sellers []int64
	for _, card := range d.Bookings {
		b, err := f.bookings.Get(ctx, 1, card.ID)
		if err != nil || b.Version != 1 || slices.Contains(sellers, b.SellerID) {
			t.Fatal(b, err)
		}
		sellers = append(sellers, b.SellerID)
	}
	for _, card := range d.Bookings[:3] {
		b, err := f.bookings.Get(ctx, 1, card.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.bookings.Cancel(ctx, 1, b.ID, b.Version); err != nil {
			t.Fatal(err)
		}
	}
	scanNext(t, f, false)
	if f.detail().Matching.SlotsUsed != 2 || f.number("SELECT count(*) FROM a2a_jobs") != 0 {
		t.Fatal("cancellation launched another negotiation")
	}
	final := f.slot.StartAt.Add(-24 * time.Hour)
	f.now = func() time.Time { return final }
	scanNext(t, f, true)
	if f.number("SELECT count(*) FROM a2a_jobs") != 1 || gates.Load() != 7 || ranks.Load() != 2 {
		t.Fatal("last sweep did not schedule the remaining eligible seller")
	}
}

func TestOpenMatchingRecoversFailedAndUnstartedCandidates(t *testing.T) {
	var calls atomic.Int32
	var recoverGate atomic.Bool
	f := newFixture(t, "", "", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
		in, err := modelInput(r)
		if err != nil {
			return llm.Result{}, err
		}
		switch {
		case in["slots"] != nil:
			calls.Add(1)
			if strings.Contains(string(in["seller"]), "小林") && !recoverGate.Load() {
				return answer(map[string]any{"pass": "invalid"})
			}
			if strings.Contains(string(in["seller_private"]), "本月不接") {
				return answer(map[string]any{"reading": "已更新的卖家条件", "pass": false, "block": "碰线"})
			}
			return answer(map[string]any{"reading": "可谈", "pass": true})
		case in["candidates"] != nil:
			t.Error("called rank with at most five passed sellers")
			return llm.Result{}, agent.ErrInvalidOutput
		case in["side"] != nil:
			turn := input(t, r)
			if turn.Side == Buyer {
				return answer(propose(turn.Brief.Slots[0].StartAt))
			}
			return answer(accept())
		default:
			return answer(map[string]any{"open": false})
		}
	}))
	start := f.now()
	slot := calendar.Slot{StartAt: start.Add(72 * time.Hour), EndAt: start.Add(74 * time.Hour)}
	for id := int64(4); id <= 8; id++ {
		listSeller(f, id, nil)
	}
	publishOpen(f, []calendar.Slot{slot}, "一起拍照", "")
	scanNext(t, f, true)
	if calls.Load() != 0 || f.number("SELECT count(*) FROM a2a_jobs") != 0 {
		t.Fatal("initial scan negotiated without a common slot")
	}
	for _, id := range []int64{2, 4, 5, 6, 7, 8} {
		if _, err := f.cal.Create(t.Context(), id, calendar.AvailabilityInput{Slot: slot}); err != nil {
			t.Fatal(err)
		}
	}
	f.now = func() time.Time { return start.Add(24 * time.Hour) }
	scanNext(t, f, true)
	if calls.Load() != 7 || f.number("SELECT count(*) FROM a2a_jobs") != 5 {
		t.Fatal("one broken gate obstructed the other sellers")
	}
	for range 3 {
		f.run()
	}
	if f.number("SELECT count(*) FROM matching_candidates WHERE state='passed'") != 2 || f.number("SELECT count(*) FROM a2a_jobs") != 0 {
		t.Fatal("unstarted pairs lost after capacity filled")
	}
	b, err := f.bookings.Get(t.Context(), 1, f.detail().Bookings[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.bookings.Cancel(t.Context(), 1, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE seller_listings SET trading_preferences='["本月不接"]' WHERE user_id=8`)
	scanNext(t, f, false)
	f.now = func() time.Time { return start.Add(48 * time.Hour) }
	recoverGate.Store(true)
	scanNext(t, f, true)
	if calls.Load() != 9 || f.number("SELECT count(*) FROM a2a_jobs WHERE seller_id IN (2,7)") != 2 || f.number("SELECT count(*) FROM matching_candidates WHERE seller_id=8 AND state='blocked'") != 1 {
		t.Fatal("rescan lost a retryable candidate or ignored updated preferences", calls.Load())
	}
	first, err := f.claim(t.Context())
	if err != nil || first.id == 0 {
		t.Fatal(first, err)
	}
	second, err := f.claim(t.Context())
	if err != nil || second.id == 0 {
		t.Fatal(second, err)
	}
	for _, card := range f.detail().Bookings {
		if card.Status == "negotiating" {
			b, err := f.bookings.Get(t.Context(), 1, card.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.bookings.Cancel(t.Context(), 1, b.ID, b.Version); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	c, rejection := propose(formatTime(slot.StartAt)).Contract.contract(Buyer, []calendar.Slot{slot})
	if rejection != "" {
		t.Fatal(rejection)
	}
	if changed, err := f.agree(t.Context(), first, c, nil); err != nil || changed != nil {
		t.Fatal(changed, err)
	}
	if _, err := f.agree(t.Context(), second, c, nil); !errors.Is(err, errSuperseded) {
		t.Fatal("second agreement exceeded the release limit at scan start", err)
	}
	if d := f.detail(); d.Matching.Open || d.Matching.SlotsUsed != 2 || f.number("SELECT count(*) FROM matching_candidates WHERE state='full'") != 1 {
		t.Fatal(d)
	}
}
