package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/sqlite"
	"time-trading-server/internal/trademanagement"
)

type fixture struct {
	*Worker
	t         *testing.T
	requests  *buyrequest.Service
	cal       *calendar.Service
	slot      calendar.Slot
	requestID int64
}

func newFixture(t *testing.T, buyerNote, sellerNote string, client agent.Completer) *fixture {
	t.Helper()
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "trades.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Date(2030, 1, 7, 2, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	cal := calendar.NewServiceWithClock(db, clock)
	svc := booking.NewServiceWithClock(db, cal, clock)
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, clock))
	if err != nil {
		t.Fatal(err)
	}
	w := NewWorker(db, agent.NewRuntime(catalog, client), svc)
	w.now = clock
	f := &fixture{Worker: w, t: t, requests: buyrequest.NewServiceWithClock(db, cal, clock), cal: cal, slot: calendar.Slot{StartAt: now.Add(24 * time.Hour), EndAt: now.Add(26 * time.Hour)}}
	_, err = db.Exec(`INSERT INTO users(id,email,password_hash,created_at,updated_at) VALUES(1,'a','h',0,0),(2,'b','h',0,0),(3,'c','h',0,0);
 INSERT INTO profiles(user_id,handle,nickname,gender,city,created_at,updated_at) VALUES(1,'BUY1','小周','female','上海',0,0),(2,'SEL2','小林','male','上海',0,0);
 INSERT INTO seller_listings(user_id,first_listed_at,updated_at,expected_hourly_rate_cents,trading_preferences) VALUES(2,0,0,10000,json_array(?))`, sellerNote)
	if err != nil {
		t.Fatal(err)
	}
	_, err = cal.Create(ctx, 2, calendar.AvailabilityInput{Slot: f.slot})
	if err != nil {
		t.Fatal(err)
	}
	draft, _, err := f.requests.Create(ctx, buyrequest.Owner{UserID: 1}, buyrequest.Patch{TargetUserID: buyrequest.Set(new(int64(2))), Title: buyrequest.Set("作品集点评"), Details: buyrequest.Set("请线上逐张点评三张摄影作品，最后给出一份调整建议。"), MeetingMode: buyrequest.Set("online"), DurationMinutes: buyrequest.Set(new(int64(25))), HourlyRateCents: buyrequest.Set(new(int64(10000))), PrivateNotes: buyrequest.Set(buyerNote), TimeWindows: buyrequest.Set([]calendar.Slot{f.slot})})
	if err != nil {
		t.Fatal(err)
	}
	f.requestID = draft.ID
	return f
}
func (f *fixture) publish() {
	f.t.Helper()
	_, err := f.requests.Publish(f.t.Context(), buyrequest.Owner{UserID: 1}, f.requestID)
	if err != nil {
		f.t.Fatal(err)
	}
}
func (f *fixture) run() {
	f.t.Helper()
	worked, err := f.ProcessNext(f.t.Context())
	if !worked || err != nil {
		f.t.Fatal(worked, err)
	}
}
func (f *fixture) number(query string, args ...any) int64 {
	f.t.Helper()
	var n int64
	if err := f.db.QueryRow(query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}
func (f *fixture) detail() trademanagement.Detail {
	f.t.Helper()
	d, err := trademanagement.NewWithClock(f.db, f.now).Detail(f.t.Context(), 1, f.requestID)
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}
func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

type model func(context.Context, llm.Request) (llm.Result, error)

func (m model) Complete(ctx context.Context, r llm.Request) (llm.Result, error) { return m(ctx, r) }
func input(t *testing.T, r llm.Request) turnInput {
	t.Helper()
	if len(r.Tools) != 1 || r.Tools[0].Function.Name != "read_skill" {
		t.Fatalf("unexpected tools: %v", r.Tools)
	}
	var msg struct{ Content string }
	if err := json.Unmarshal(r.Messages[len(r.Messages)-1], &msg); err != nil {
		t.Fatal(err)
	}
	var turn turnInput
	if err := json.Unmarshal([]byte(msg.Content), &turn); err != nil {
		t.Fatal(err)
	}
	return turn
}
func answer(v any) (llm.Result, error) {
	content, err := json.Marshal(v)
	if err != nil {
		return llm.Result{}, err
	}
	msg, err := json.Marshal(map[string]string{"role": "assistant", "content": string(content)})
	return llm.Result{Choices: []llm.Choice{{Message: msg, FinishReason: llm.FinishStop}}}, err
}
func propose(at string) turnOutput {
	return turnOutput{Assessment: "仅本人经纪人可见", Choice: "propose", Message: "可在上海图书馆点评三张作品，到场后逐张讨论构图。", Contract: &proposal{StartAt: at, Title: "三张照片逐张点评", Details: "逐张点评三张摄影作品，现场列出三项改进建议。", DurationMinutes: 25, HourlyRateCents: new(int64(10000)), LocationMode: "offline", LocationAddress: "上海图书馆前台"}}
}
func accept() turnOutput {
	return turnOutput{Assessment: "仅本人经纪人可见", Choice: "accept", Message: "同意这份合同，按约定的时间和地点见。"}
}
func TestPublishedRequestToUnsignedAgreement(t *testing.T) {
	var seen []Side
	var f *fixture
	f = newFixture(t, "买方内部备注", "卖方内部倾向", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
		in := input(t, r)
		seen = append(seen, in.Side)
		all := string(mustJSON(t, r.Messages))
		if strings.Contains(all, "发布后的私聊") || in.Side == Seller && (strings.Contains(all, "买方内部备注") || strings.Contains(all, "买家选片对话") || strings.Contains(all, "仅本人经纪人可见")) || in.Side == Buyer && strings.Contains(all, "卖方内部倾向") {
			t.Fatal("crossed a private boundary", in.Side)
		}
		if in.Side == Buyer {
			if !strings.Contains(string(mustJSON(t, in.Brief.ClientPrivate)), "买家选片对话") || !strings.Contains(string(mustJSON(t, in.Brief.ClientPrivate)), "买方内部备注") {
				t.Fatal("missing buyer materials")
			}
			return answer(propose(in.Brief.Slots[0].StartAt))
		}
		if !strings.Contains(string(mustJSON(t, in.Brief.ClientPrivate)), "卖方内部倾向") || in.CounterpartyMessage != propose("").Message {
			t.Fatal("missing seller materials or public message")
		}
		return answer(accept())
	}))
	f.exec(`INSERT INTO conversations(id,scene,title,created_at,last_activity_at) VALUES(10,'buy_request','下单',0,0);
 INSERT INTO conversation_participants(id,conversation_id,position,kind,user_id) VALUES(10,10,1,'user',1);
 INSERT INTO buy_request_conversations(conversation_id,buy_request_id) VALUES(10,?);
 INSERT INTO conversation_messages(conversation_id,sender_participant_id,client_message_id,text,cards,created_at) VALUES(10,10,'before','买家选片对话','[]',0)`, f.requestID)
	f.publish()
	f.exec(`INSERT INTO conversation_messages(conversation_id,sender_participant_id,client_message_id,text,cards,created_at) VALUES(10,10,'after','发布后的私聊','[]',0)`)
	f.exec("DELETE FROM conversations WHERE id=10")
	if f.number("SELECT count(*) FROM bookings") != 0 || f.number("SELECT count(*) FROM a2a_jobs") != 1 {
		t.Fatal("unexpected publication side effects")
	}
	f.run()
	if fmt.Sprint(seen) != "[buyer seller]" || f.number("SELECT count(*) FROM a2a_jobs") != 0 || f.number("SELECT count(*) FROM booking_conversations") != 2 {
		t.Fatal(seen)
	}
	id := f.number("SELECT id FROM bookings")
	b, err := f.bookings.Get(t.Context(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	v := b.Versions[0]
	if b.BuyerAccepted || b.SellerAccepted || v.ProposedBy != booking.Broker || v.Terms.Title != "三张照片逐张点评" || v.Terms.Details != propose("").Contract.Details || v.Terms.TotalPriceCents != 4167 || v.Terms.Location == nil || *v.Terms.Location != "上海图书馆前台" {
		t.Fatal(v)
	}
	a, err := f.bookings.Transcript(t.Context(), 1, id)
	if err != nil {
		t.Fatal(err)
	}
	other, err := f.bookings.Transcript(t.Context(), 2, id)
	if err != nil || len(a) != 2 || string(mustJSON(t, other)) != string(mustJSON(t, a)) || strings.Contains(string(mustJSON(t, a)), "仅本人") {
		t.Fatal(a, err)
	}
	if _, err = f.bookings.Transcript(t.Context(), 3, id); !errors.Is(err, booking.ErrNotFound) {
		t.Fatal(err)
	}
	terms := v.Terms.VersionInput
	terms.Title = "三张照片与改进清单"
	b, err = f.bookings.Propose(t.Context(), 2, id, b.Version, 1, terms)
	if err != nil || b.Versions[1].Terms.TotalPriceCents != 4167 {
		t.Fatal(b, err)
	}
	b, err = f.bookings.Sign(t.Context(), 1, id, b.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	b, err = f.bookings.ConfirmPayment(t.Context(), 1, id, b.Version)
	if err != nil || b.Status != booking.Paid {
		t.Fatal(b, err)
	}
}
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestNegotiationCorrectionsAndSingleAttempt(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		calls        int
	}{
		{"no slots", "no_match", 0}, {"declined without skill", "no_deal", 1}, {"provider fails after proposal", "a2a_failed", 2}, {"persistent provider error", "a2a_failed", 1}, {"invalid action", "a2a_failed", 3}, {"last turn", "no_deal", 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			f := newFixture(t, "", "", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
				calls++
				in := input(t, r)
				switch tc.name {
				case "invalid action":
					return answer(turnOutput{Assessment: "无", Choice: "accept", Message: "没有提案"})
				case "provider fails after proposal":
					if calls == 2 {
						return llm.Result{}, errors.New("provider unavailable")
					}
					if in.Side == Buyer {
						return answer(propose(in.Brief.Slots[0].StartAt))
					}
					return answer(accept())
				case "persistent provider error":
					return llm.Result{}, errors.New("provider unavailable")
				case "last turn":
					if in.Turn.Number < 8 {
						return answer(turnOutput{Assessment: "无", Choice: "reply", Message: "能否具体说明交付内容？"})
					}
					if in.Side == Buyer {
						return answer(propose(formatTime(time.Date(2030, 1, 8, 2, 0, 0, 0, time.UTC))))
					}
				}
				return answer(turnOutput{Assessment: "无", Choice: "no_deal", NoDealReason: "本人私下理由"})
			}))
			f.publish()
			if tc.name == "no slots" {
				if err := f.cal.SetDateOverride(t.Context(), 2, calendar.DateOverride{Slot: f.slot, State: calendar.Unavailable}); err != nil {
					t.Fatal(err)
				}
			}
			f.run()
			if worked, err := f.ProcessNext(t.Context()); worked || err != nil || calls != tc.calls || f.number("SELECT count(*) FROM a2a_jobs") != 0 {
				t.Fatal("unexpected repeat attempt", calls, worked, err)
			}
			d := f.detail()
			if d.Outcome == nil || d.Outcome.Reason != tc.reason || d.Outcome.Blocker == nil || d.Outcome.Suggestion == nil || !d.Actions.CanReissue || strings.Contains(string(mustJSON(t, d)), "本人私下理由") {
				t.Fatal(d)
			}
		})
	}
}
func TestAcceptRefreshesCalendarAndRejectsObsoleteTasks(t *testing.T) {
	for _, mode := range []string{"refresh", "no slots", "stop", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			var f *fixture
			calls := 0
			f = newFixture(t, "", "", model(func(ctx context.Context, r llm.Request) (llm.Result, error) {
				in := input(t, r)
				calls++
				switch calls {
				case 1:
					return answer(propose(in.Brief.Slots[0].StartAt))
				case 2:
					switch mode {
					case "refresh", "no slots":
						slot := f.slot
						if mode == "refresh" {
							slot.EndAt = slot.StartAt.Add(30 * time.Minute)
						}
						if err := f.cal.SetDateOverride(ctx, 2, calendar.DateOverride{Slot: slot, State: calendar.Unavailable}); err != nil {
							t.Fatal(err)
						}
					case "stop":
						d := f.detail()
						_, err := trademanagement.NewWithClock(f.db, f.now).CancelRequest(ctx, 1, f.requestID, d.BuyRequest.Revision, []int64{})
						if err != nil {
							t.Fatal(err)
						}
					case "deadline":
						f.now = func() time.Time { return f.slot.EndAt }
					}
				case 3:
					if in.Side != Seller || in.Turn.Number != 1 || in.Brief == nil || in.Brief.Slots[0].StartAt != formatTime(f.slot.StartAt.Add(30*time.Minute)) {
						t.Fatal(in)
					}
					return answer(propose(in.Brief.Slots[0].StartAt))
				case 4:
					if in.Side != Buyer || in.Brief == nil || in.CurrentContract.StartAt != formatTime(f.slot.StartAt.Add(30*time.Minute)) {
						t.Fatal(in)
					}
				}
				return answer(accept())
			}))
			f.publish()
			f.run()
			n := f.number("SELECT count(*) FROM bookings")
			if mode == "refresh" {
				if n != 1 || calls != 4 || f.number("SELECT count(*) FROM booking_broker_messages") != 3 {
					t.Fatal(n, calls)
				}
			} else if n != 0 || calls != 2 {
				t.Fatal(n, calls)
			}
		})
	}
}
func TestConcurrentClaimsAndLeaseRecovery(t *testing.T) {
	f := newFixture(t, "", "", model(func(context.Context, llm.Request) (llm.Result, error) {
		t.Error("restarted a negotiation after its claim expired")
		return llm.Result{}, errors.New("unexpected model call")
	}))
	f.publish()
	type claimResult struct {
		j job
		e error
	}
	results := make(chan claimResult, 2)
	for range 2 {
		go func() { j, e := f.claim(t.Context()); results <- claimResult{j, e} }()
	}
	var held job
	for range 2 {
		r := <-results
		if r.e != nil {
			t.Fatal(r.e)
		}
		if r.j.id != 0 {
			if held.id != 0 {
				t.Fatal("double claim")
			}
			held = r.j
		}
	}
	if held.id == 0 {
		t.Fatal("missing claim")
	}
	at := f.now().Add(attemptTimeout + time.Minute)
	f.now = func() time.Time { return at }
	if worked, err := f.ProcessNext(t.Context()); !worked || err != nil {
		t.Fatal(worked, err)
	}
	if _, err := f.agree(t.Context(), held, Contract{Slot: f.slot}, nil); !errors.Is(err, errSuperseded) {
		t.Fatal("old claim", err)
	}
	if d := f.detail(); len(d.Bookings) != 0 || d.Outcome == nil || d.Outcome.Reason != "a2a_failed" {
		t.Fatal(d)
	}
}
func TestTranscriptFailureRollsBackAgreement(t *testing.T) {
	f := newFixture(t, "", "", nil)
	f.publish()
	j, err := f.claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	c, why := propose(formatTime(f.slot.StartAt)).Contract.contract(Buyer, []calendar.Slot{f.slot})
	if why != "" {
		t.Fatal(why)
	}
	f.exec("CREATE TRIGGER reject_transcript BEFORE INSERT ON booking_broker_messages BEGIN SELECT RAISE(ABORT,'failed message write'); END")
	_, err = f.agree(t.Context(), j, c, []Turn{{Side: Seller, Number: 1, Choice: Accept, Message: "同意", At: f.now()}})
	if err == nil || f.number("SELECT count(*) FROM bookings") != 0 || f.number("SELECT count(*) FROM booking_contract_versions") != 0 || f.number("SELECT count(*) FROM a2a_jobs") != 1 {
		t.Fatal(err)
	}
}

func TestOpenPublicationQueuesScanAndShutdownEndsDirectedTask(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := newFixture(t, "", "", model(func(context.Context, llm.Request) (llm.Result, error) {
		cancel()
		return llm.Result{}, context.Canceled
	}))
	owner := buyrequest.Owner{UserID: 1}
	open, _, err := f.requests.Create(t.Context(), owner, buyrequest.Patch{Title: buyrequest.Set("开放求购"), Details: buyrequest.Set("线上讨论作品"), MeetingMode: buyrequest.Set("online"), TimeWindows: buyrequest.Set([]calendar.Slot{f.slot}), ExpectedTotalPriceCents: buyrequest.Set(new(int64(49999)))})
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.requests.Publish(t.Context(), owner, open.ID)
	if err != nil || *r.ExpectedTotalPriceCents != 49999 || r.HourlyRateCents != nil || r.DurationMinutes != nil || f.number("SELECT count(*) FROM a2a_jobs") != 0 {
		t.Fatal(r, err)
	}
	f.publish()
	if _, err = f.ProcessNext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if n := f.number("SELECT count(*) FROM a2a_jobs"); n != 0 {
		t.Fatal(n)
	}
	if worked, err := f.ProcessNext(t.Context()); worked || err != nil {
		t.Fatal(worked, err)
	}
	if d := f.detail(); d.Outcome == nil || d.Outcome.Reason != "a2a_failed" {
		t.Fatal(d)
	}
}

func TestUnsignedV1ProtectsListingAndAllowsAnOverlappingNegotiation(t *testing.T) {
	f := newFixture(t, "", "", model(func(_ context.Context, r llm.Request) (llm.Result, error) {
		in := input(t, r)
		if in.Side == Buyer {
			return answer(propose(in.Brief.Slots[0].StartAt))
		}
		return answer(accept())
	}))
	f.publish()
	f.run()
	first := f.detail().Bookings[0]
	var bound *calendar.BoundBookingsError
	if err := f.cal.SetDateOverride(t.Context(), 2, calendar.DateOverride{Slot: f.slot, State: calendar.Unavailable}); !errors.As(err, &bound) {
		t.Fatal("unsigned contract lost its listing protection", err)
	}
	other := buyrequest.Owner{UserID: 3}
	second, _, err := f.requests.Create(t.Context(), other, buyrequest.Patch{
		TargetUserID: buyrequest.Set(new(int64(2))), Title: buyrequest.Set("另一份委托"), Details: buyrequest.Set("作品集点评"),
		TimeWindows: buyrequest.Set([]calendar.Slot{f.slot}), MeetingMode: buyrequest.Set("online"),
		DurationMinutes: buyrequest.Set(new(int64(25))), HourlyRateCents: buyrequest.Set(new(int64(10000))),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.requests.Publish(t.Context(), other, second.ID); err != nil {
		t.Fatal(err)
	}
	f.run()
	d, err := trademanagement.NewWithClock(f.db, f.now).Detail(t.Context(), other.UserID, second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Bookings) != 1 || d.Bookings[0].ID == first.ID || !d.Bookings[0].StartAt.Equal(first.StartAt) || f.number("SELECT count(*) FROM calendar_events") != 0 {
		t.Fatal(d)
	}
}
