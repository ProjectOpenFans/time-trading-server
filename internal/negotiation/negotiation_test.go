package negotiation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func at(clock string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", "2026-12-05 "+clock, beijing)
	if err != nil {
		panic(err)
	}
	return t
}

func saturdayAfternoon() calendar.Slot {
	return calendar.Slot{StartAt: at("14:00"), EndAt: at("17:00")}
}

func streetPortrait() Case {
	return Case{
		Now:           time.Date(2026, 12, 2, 18, 31, 0, 0, beijing),
		Request:       json.RawMessage(`{"type":"定向委托","title":"请周远带我练一次街头人像"}`),
		Buyer:         json.RawMessage(`{"nickname":"小林"}`),
		Seller:        json.RawMessage(`{"nickname":"周远","hourly_rate_cents":80000}`),
		Slots:         []calendar.Slot{saturdayAfternoon()},
		BuyerPrivate:  json.RawMessage(`{"私密底线":"总价最多1100"}`),
		SellerPrivate: json.RawMessage(`{"卖家亲口交代过的话":"低于700不接"}`),
	}
}

func proposeJSON(rate int64, start string) string {
	return fmt.Sprintf(`{"assessment":"内部判断%d","choice":"propose","message":"按每小时%d元来。","contract":{"title":"周远带练街头人像","details":"带拍90分钟","duration_minutes":90,"hourly_rate_cents":%d,"start_at":%q,"location_mode":"offline","location_address":"断桥"}}`,
		rate, rate/100, rate, start)
}

const (
	acceptJSON = `{"assessment":"可以接","choice":"accept","message":"这一版我们接受。"}`
	noDealJSON = `{"assessment":"谈不拢","choice":"no_deal","no_deal_reason":"价格差距无法弥合"}`
	startAt    = "2026-12-05T14:00:00+08:00"
)

type scripted struct {
	output string
	skills []string
	err    error
}

type observedRun struct {
	side    Side
	history int
	raw     string
	input   turnInput
}

type brokers struct {
	t       *testing.T
	replies map[Side][]scripted
	runs    []observedRun
}

func (b *brokers) run(_ context.Context, side Side, history []json.RawMessage, input string) (BrokerReply, error) {
	b.t.Helper()
	var in turnInput
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		b.t.Fatal(err)
	}
	b.runs = append(b.runs, observedRun{side, len(history), input, in})
	if len(b.replies[side]) == 0 {
		b.t.Fatalf("unexpected %s run %d", side, len(b.runs))
	}
	next := b.replies[side][0]
	b.replies[side] = b.replies[side][1:]
	if next.err != nil {
		return BrokerReply{}, next.err
	}
	return BrokerReply{
		Output:      json.RawMessage(next.output),
		NewMessages: []json.RawMessage{json.RawMessage(input), json.RawMessage(next.output)},
		SkillsRead:  next.skills,
	}, nil
}

func (b *brokers) of(side Side) []observedRun {
	var runs []observedRun
	for _, run := range b.runs {
		if run.side == side {
			runs = append(runs, run)
		}
	}
	return runs
}

func TestAllowedActions(t *testing.T) {
	mine := &Contract{ProposedBy: Buyer}
	theirs := &Contract{ProposedBy: Seller}
	for _, tc := range []struct {
		name      string
		table     *Contract
		own, them int
		want      []Action
	}{
		{"empty table", nil, 7, 8, []Action{Propose, Reply, NoDeal}},
		{"their contract", theirs, 6, 6, []Action{Propose, Accept, Reply, NoDeal}},
		{"own contract", mine, 6, 6, []Action{Propose, Reply, NoDeal}},
		{"own last message with their contract", theirs, 0, 1, []Action{Propose, Accept, NoDeal}},
		{"own last message with empty table", nil, 0, 1, []Action{Propose, NoDeal}},
		{"own last message with own contract", mine, 0, 1, []Action{Propose, Reply, NoDeal}},
		{"counterparty finished with their contract", theirs, 0, 0, []Action{Accept, NoDeal}},
		{"counterparty finished with own contract", mine, 0, 0, []Action{NoDeal}},
		{"counterparty finished with empty table", nil, 0, 0, []Action{NoDeal}},
	} {
		if got := allowedActions(tc.table, Buyer, tc.own, tc.them); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestPrice(t *testing.T) {
	for _, tc := range []struct {
		name               string
		duration           int64
		rate, total        *int64
		wantRate, wantCost int64
		rejected           string
	}{
		{"rate only", 90, new(int64(80000)), nil, 80000, 120000, ""},
		{"rate rounds total to the cent", 50, new(int64(10000)), nil, 10000, 8333, ""},
		{"total only derives whole-yuan rate rounded down", 90, nil, new(int64(50000)), 33300, 49950, ""},
		{"consistent rate and total", 90, new(int64(60000)), new(int64(90000)), 60000, 90000, ""},
		{"inconsistent rate and total", 90, new(int64(60000)), new(int64(95000)), 0, 0, "对不上"},
		{"rate not whole yuan", 90, new(int64(60050)), nil, 0, 0, "100的整数倍"},
		{"neither given", 90, nil, nil, 0, 0, "至少给一个"},
		{"total too small for one yuan an hour", 600, nil, new(int64(500)), 0, 0, "折不出"},
		{"duration out of range", 0, new(int64(60000)), nil, 0, 0, "duration_minutes"},
	} {
		rate, total, rejection := price(tc.duration, tc.rate, tc.total)
		if tc.rejected != "" {
			if !strings.Contains(rejection, tc.rejected) {
				t.Errorf("%s: rejection %q, want it to mention %q", tc.name, rejection, tc.rejected)
			}
			continue
		}
		if rejection != "" || rate != tc.wantRate || total != tc.wantCost {
			t.Errorf("%s: got rate %d total %d rejection %q", tc.name, rate, total, rejection)
		}
	}
}

func TestProposalTimeAndPlace(t *testing.T) {
	slots := []calendar.Slot{saturdayAfternoon()}
	base := proposal{Title: "标题", Details: "详情", DurationMinutes: 90, HourlyRateCents: new(int64(60000)), LocationMode: "Offline ", LocationAddress: " 断桥 "}
	for _, tc := range []struct {
		name      string
		change    func(*proposal)
		wantStart string
		rejected  string
	}{
		{"beijing offset", func(p *proposal) { p.StartAt = "2026-12-05T14:00:00+08:00" }, "14:00", ""},
		{"missing zone means Beijing time", func(p *proposal) { p.StartAt = "2026-12-05 14:30" }, "14:30", ""},
		{"seconds are dropped", func(p *proposal) { p.StartAt = "2026-12-05T14:10:45+08:00" }, "14:10", ""},
		{"utc offset is converted", func(p *proposal) { p.StartAt = "2026-12-05T06:00:00Z" }, "14:00", ""},
		{"may end exactly when the slot ends", func(p *proposal) { p.StartAt = "2026-12-05T15:30:00+08:00" }, "15:30", ""},
		{"runs past the slot", func(p *proposal) { p.StartAt = "2026-12-05T16:00:00+08:00" }, "", "2026-12-05 周六 14:00到17:00"},
		{"starts before the slot", func(p *proposal) { p.StartAt = "2026-12-05T13:30:00+08:00" }, "", "没有完整落在"},
		{"unparseable start", func(p *proposal) { p.StartAt = "周六下午两点" }, "", "无法解析"},
		{"offline without address", func(p *proposal) { p.StartAt = startAt; p.LocationAddress = " " }, "", "location_address"},
		{"unknown location mode", func(p *proposal) { p.StartAt = startAt; p.LocationMode = "hybrid" }, "", "online或offline"},
	} {
		p := base
		tc.change(&p)
		contract, rejection := p.contract(Buyer, slots)
		if tc.rejected != "" {
			if !strings.Contains(rejection, tc.rejected) {
				t.Errorf("%s: rejection %q, want it to mention %q", tc.name, rejection, tc.rejected)
			}
			continue
		}
		if rejection != "" {
			t.Errorf("%s: unexpected rejection %q", tc.name, rejection)
			continue
		}
		if got := contract.StartAt.In(beijing).Format("15:04"); got != tc.wantStart {
			t.Errorf("%s: start %s, want %s", tc.name, got, tc.wantStart)
		}
		if contract.EndAt.Sub(contract.StartAt) != 90*time.Minute || contract.LocationMode != "offline" || contract.LocationAddress != "断桥" {
			t.Errorf("%s: unexpected contract %+v", tc.name, contract)
		}
	}
	online := base
	online.StartAt, online.LocationMode = startAt, "online"
	if contract, rejection := online.contract(Buyer, slots); rejection != "" || contract.LocationAddress != "" {
		t.Errorf("online contract kept address %q, rejection %q", contract.LocationAddress, rejection)
	}
}

func TestBuyerProposesAndSellerAccepts(t *testing.T) {
	b := &brokers{t: t, replies: map[Side][]scripted{
		Buyer:  {{output: `{"assessment":"买方内部判断","choice":"propose","message":"先按总价900元提一版。","contract":{"title":"周远带练街头人像","details":"带拍90分钟","duration_minutes":90,"total_price_cents":90000,"start_at":"2026-12-05T14:00:00+08:00","location_mode":"offline","location_address":"断桥"}}`}},
		Seller: {{output: acceptJSON}},
	}}
	result, err := Negotiator{Run: b.run}.Negotiate(context.Background(), streetPortrait())
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != Agreed || len(result.Turns) != 2 {
		t.Fatalf("outcome %s after %d turns", result.Outcome, len(result.Turns))
	}
	c := result.Contract
	if c.ProposedBy != Buyer || c.HourlyRateCents != 60000 || c.TotalPriceCents != 90000 || !c.EndAt.Equal(at("15:30")) {
		t.Fatalf("unexpected version 1: %+v", c)
	}
	buyer, seller := b.runs[0], b.runs[1]
	if buyer.history != 0 || buyer.input.Brief == nil || buyer.input.CurrentContract != nil || buyer.input.Changes != nil || buyer.input.CounterpartyMessage != "" {
		t.Fatalf("unexpected buyer opening input: %s", buyer.raw)
	}
	if got := buyer.input.Turn; got.Number != 1 || got.OwnTurnsLeft != 7 || got.CounterpartyTurnsLeft != 8 {
		t.Fatalf("unexpected buyer turn facts: %+v", got)
	}
	if got := seller.input.Turn; got.Number != 1 || got.OwnTurnsLeft != 7 || got.CounterpartyTurnsLeft != 7 || !slices.Equal(got.AllowedActions, []Action{Propose, Accept, Reply, NoDeal}) {
		t.Fatalf("unexpected seller turn facts: %+v", got)
	}
	if seller.history != 0 || seller.input.Brief == nil || seller.input.CounterpartyMessage != "先按总价900元提一版。" {
		t.Fatalf("unexpected seller input: %s", seller.raw)
	}
	table := seller.input.CurrentContract
	if table == nil || table.ProposedBy != "counterparty" || table.StartAt != startAt || table.EndAt != "2026-12-05T15:30:00+08:00" || table.TotalPriceCents != 90000 {
		t.Fatalf("unexpected contract shown to seller: %+v", table)
	}
	if seller.input.Changes == nil || len(*seller.input.Changes) != 0 {
		t.Fatalf("first contract must come with an empty change list: %s", seller.raw)
	}
	if slot := seller.input.Brief.Slots[0]; slot.Weekday != "周六" || slot.Minutes != 180 || seller.input.Brief.Now != "2026-12-02 18:31 周三" {
		t.Fatalf("unexpected brief: %s", seller.raw)
	}
	if strings.Contains(seller.raw, "1100") || strings.Contains(seller.raw, "买方内部判断") || strings.Contains(buyer.raw, "低于700") {
		t.Fatalf("private material crossed sides:\nbuyer: %s\nseller: %s", buyer.raw, seller.raw)
	}
	if result.Turns[0].Internal.Assessment != "买方内部判断" {
		t.Fatalf("assessment not kept for the buyer's own record: %+v", result.Turns[0].Internal)
	}
	public, err := json.Marshal(result.Turns)
	if err != nil || strings.Contains(string(public), "内部判断") {
		t.Fatalf("internal fields leaked into the public record: %s %v", public, err)
	}
}

func TestCounterOfferCarriesChangesAndHistory(t *testing.T) {
	b := &brokers{t: t, replies: map[Side][]scripted{
		Buyer:  {{output: proposeJSON(60000, startAt)}, {output: acceptJSON}},
		Seller: {{output: proposeJSON(80000, "2026-12-05T15:00:00+08:00")}},
	}}
	result, err := Negotiator{Run: b.run}.Negotiate(context.Background(), streetPortrait())
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != Agreed || result.Contract.ProposedBy != Seller || result.Contract.TotalPriceCents != 120000 {
		t.Fatalf("unexpected result: %s %+v", result.Outcome, result.Contract)
	}
	second := b.of(Buyer)[1]
	if second.history != 2 || second.input.Brief != nil || second.input.Turn.Number != 2 || second.input.Turn.OwnTurnsLeft != 6 || second.input.Turn.CounterpartyTurnsLeft != 7 {
		t.Fatalf("unexpected second buyer input: %s", second.raw)
	}
	want := []string{
		"hourly_rate_cents: 60000 → 80000",
		"total_price_cents: 90000 → 120000",
		"start_at: 2026-12-05T14:00:00+08:00 → 2026-12-05T15:00:00+08:00",
		"end_at: 2026-12-05T15:30:00+08:00 → 2026-12-05T16:30:00+08:00",
		"details: 没变",
		"title: 没变",
	}
	if second.input.Changes == nil || !slices.Equal(*second.input.Changes, want) {
		t.Fatalf("changes %v, want %v", second.input.Changes, want)
	}
}

func TestRejectedOutputRerunsTheSameTurn(t *testing.T) {
	unchanged := proposeJSON(60000, startAt)
	b := &brokers{t: t, replies: map[Side][]scripted{
		Buyer: {{output: proposeJSON(60000, startAt)}, {output: acceptJSON}},
		Seller: {
			{output: proposeJSON(70050, startAt)},
			{err: &OutputError{Detail: "output.choice is required"}},
			{output: proposeJSON(70000, startAt)},
		},
	}}
	result, err := Negotiator{Run: b.run}.Negotiate(context.Background(), streetPortrait())
	if err != nil {
		t.Fatal(err)
	}
	seller := b.of(Seller)
	if len(seller) != 3 || seller[0].history != 0 || seller[1].history != 0 || seller[2].history != 0 {
		t.Fatalf("reruns must reuse the history from before the turn: %+v", seller)
	}
	if seller[0].input.Rejection != "" || !strings.Contains(seller[1].input.Rejection, "70050") || !strings.Contains(seller[2].input.Rejection, "output.choice is required") {
		t.Fatalf("unexpected rejections: %q / %q", seller[1].input.Rejection, seller[2].input.Rejection)
	}
	if seller[2].input.Turn.Number != 1 || len(result.Turns[1].Internal.Rejections) != 2 {
		t.Fatalf("a rerun must stay the same turn: %+v", result.Turns[1])
	}
	if b.of(Buyer)[1].history != 2 {
		t.Fatalf("rejected runs must not enter history")
	}
	same := &brokers{t: t, replies: map[Side][]scripted{
		Buyer:  {{output: unchanged}},
		Seller: {{output: unchanged}, {output: acceptJSON}},
	}}
	if _, err := (Negotiator{Run: same.run}).Negotiate(context.Background(), streetPortrait()); err != nil {
		t.Fatal(err)
	}
	if rejection := same.of(Seller)[1].input.Rejection; !strings.Contains(rejection, "完全相同") {
		t.Fatalf("an unchanged contract must be refused, got %q", rejection)
	}
}

func TestTurnFailingAllRerunsRestartsTheNegotiationOnce(t *testing.T) {
	bad := scripted{output: `{"assessment":"x","choice":"accept"}`}
	b := &brokers{t: t, replies: map[Side][]scripted{Buyer: {bad, bad, bad, bad, bad, bad}}}
	_, err := Negotiator{Run: b.run}.Negotiate(context.Background(), streetPortrait())
	if !errors.Is(err, ErrRejected) || len(b.runs) != 6 {
		t.Fatalf("got %v after %d runs, want ErrRejected after two attempts of three runs", err, len(b.runs))
	}
	if !strings.Contains(b.runs[1].input.Rejection, "propose、reply、no_deal") || b.runs[3].input.Rejection != "" {
		t.Fatalf("unexpected rejections: %q / %q", b.runs[1].input.Rejection, b.runs[3].input.Rejection)
	}

	upstream := errors.New("upstream failure")
	retry := &brokers{t: t, replies: map[Side][]scripted{
		Buyer:  {{err: upstream}, {output: proposeJSON(60000, startAt)}},
		Seller: {{output: acceptJSON}},
	}}
	result, err := Negotiator{Run: retry.run}.Negotiate(context.Background(), streetPortrait())
	if err != nil || result.Outcome != Agreed || retry.runs[1].history != 0 || retry.runs[1].input.Brief == nil {
		t.Fatalf("a system error must restart from scratch once: %v %+v", err, result)
	}

	failing := &brokers{t: t, replies: map[Side][]scripted{Buyer: {{err: upstream}, {err: upstream}}}}
	if _, err := (Negotiator{Run: failing.run}).Negotiate(context.Background(), streetPortrait()); !errors.Is(err, upstream) || len(failing.runs) != 2 {
		t.Fatalf("got %v after %d runs", err, len(failing.runs))
	}
}

func TestNoDealRequiresPathResetWhileProposingIsPossible(t *testing.T) {
	b := &brokers{t: t, replies: map[Side][]scripted{
		Buyer:  {{output: proposeJSON(60000, startAt)}},
		Seller: {{output: noDealJSON}, {output: noDealJSON, skills: []string{pathResetSkill}}},
	}}
	result, err := Negotiator{Run: b.run}.Negotiate(context.Background(), streetPortrait())
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != Declined || result.Contract != nil {
		t.Fatalf("unexpected result: %+v", result)
	}
	if rejection := b.of(Seller)[1].input.Rejection; rejection != "请先读取a2a-path-reset，再决定是否判定谈不成。" {
		t.Fatalf("unexpected rejection %q", rejection)
	}
	last := result.Turns[1]
	if last.Message != "" || last.Internal.NoDealReason != "价格差距无法弥合" || !slices.Equal(last.Internal.SkillsRead, []string{pathResetSkill}) {
		t.Fatalf("unexpected final turn: %+v", last)
	}

	earlier := &brokers{t: t, replies: map[Side][]scripted{
		Buyer: {{output: proposeJSON(60000, startAt)}, {output: proposeJSON(65000, startAt)}},
		Seller: {
			{output: proposeJSON(80000, startAt), skills: []string{"a2a-term-reframing", pathResetSkill}},
			{output: noDealJSON},
		},
	}}
	if result, err := (Negotiator{Run: earlier.run}).Negotiate(context.Background(), streetPortrait()); err != nil || result.Outcome != Declined {
		t.Fatalf("a read from an earlier turn must count: %v %+v", err, result)
	}
}

func TestLastSpeakerCanOnlyAcceptOrEnd(t *testing.T) {
	b := &brokers{t: t, replies: map[Side][]scripted{
		Buyer:  {{output: proposeJSON(60000, startAt)}},
		Seller: {{output: proposeJSON(80000, startAt)}, {output: noDealJSON}},
	}}
	result, err := Negotiator{Run: b.run, TurnsPerSide: 1}.Negotiate(context.Background(), streetPortrait())
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != TurnsExhausted || len(result.Turns) != 2 {
		t.Fatalf("unexpected result: %+v", result)
	}
	seller := b.of(Seller)
	if !slices.Equal(seller[0].input.Turn.AllowedActions, []Action{Accept, NoDeal}) || seller[0].input.Turn.CounterpartyTurnsLeft != 0 {
		t.Fatalf("unexpected last turn facts: %+v", seller[0].input.Turn)
	}
	if !strings.Contains(seller[1].input.Rejection, "accept、no_deal") {
		t.Fatalf("unexpected rejection %q", seller[1].input.Rejection)
	}
}

func TestAcceptRechecksTheSlot(t *testing.T) {
	later := calendar.Slot{StartAt: at("18:00"), EndAt: at("20:00")}
	b := &brokers{t: t, replies: map[Side][]scripted{
		Buyer:  {{output: proposeJSON(60000, startAt)}, {output: acceptJSON}},
		Seller: {{output: acceptJSON}, {output: proposeJSON(60000, startAt)}, {output: proposeJSON(60000, "2026-12-05T18:00:00+08:00")}},
	}}
	checks := 0
	n := Negotiator{Run: b.run, Recheck: func(_ context.Context, slot calendar.Slot) (bool, []calendar.Slot, error) {
		checks++
		if slot.StartAt.Equal(at("14:00")) {
			return false, []calendar.Slot{later}, nil
		}
		return true, nil, nil
	}}
	result, err := n.Negotiate(context.Background(), streetPortrait())
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != Agreed || !result.Contract.StartAt.Equal(at("18:00")) || checks != 2 {
		t.Fatalf("unexpected result after %d checks: %+v", checks, result.Contract)
	}
	seller := b.of(Seller)
	if !strings.Contains(seller[1].input.Rejection, "2026-12-05 周六 18:00到20:00") || !strings.Contains(seller[2].input.Rejection, "没有完整落在") {
		t.Fatalf("unexpected rejections: %q / %q", seller[1].input.Rejection, seller[2].input.Rejection)
	}
}

func TestNoSlotsSkipsTheNegotiation(t *testing.T) {
	subject := streetPortrait()
	subject.Slots = nil
	b := &brokers{t: t}
	result, err := Negotiator{Run: b.run}.Negotiate(context.Background(), subject)
	if err != nil || result.Outcome != NoSlots || len(b.runs) != 0 {
		t.Fatalf("got %+v %v after %d runs", result, err, len(b.runs))
	}
}
