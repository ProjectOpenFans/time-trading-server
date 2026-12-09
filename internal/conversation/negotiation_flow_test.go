package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
)

func currentRoomBooking(t *testing.T, f *tradeFixture) booking.Booking {
	t.Helper()
	b, err := f.bookings.Get(t.Context(), f.buyer.UserID, f.b.ID)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func privateRoomDraft(t *testing.T, f *tradeFixture, actor Actor) booking.RoomDraft {
	t.Helper()
	d, err := f.bookings.RoomDraft(t.Context(), actor.UserID, f.b.ID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func roomSnapshot(t *testing.T, req llm.Request) map[string]any {
	t.Helper()
	_, content := readModelMessage(t, req.Messages[len(req.Messages)-2])
	var facts map[string]any
	if err := json.Unmarshal([]byte(content), &facts); err != nil {
		t.Fatal(err)
	}
	return facts
}

func TestNegotiationOralPublicationAndPayment(t *testing.T) {
	f := newTradeFixture(t)
	ctx := t.Context()
	buyerRoom := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	sellerRoom := f.b.Detail(f.seller.UserID).NegotiationConversationID
	answer := ""
	connectModel(t, f.chats, func(_ context.Context, _ llm.Request) (llm.Result, error) { return modelAnswer(answer), nil })
	answer = `{"reply":"好，这就发。","changes":{"hourly_rate_cents":7300},"action":"send"}`
	res := sendTurn(t, f.chats, f.seller, sellerRoom, "publish", "把时价改成73，直接发给对方")
	b := currentRoomBooking(t, f)
	if len(b.Versions) != 2 || b.Versions[1].Terms.HourlyRateCents != 7300 || !b.SellerAccepted || b.BuyerAccepted || b.OffersUsed.Seller != 1 || len(privateRoomDraft(t, f, f.seller).Changes) != 0 {
		t.Fatal(b)
	}
	if res.Reply.Cards[len(res.Reply.Cards)-1].Type != "contract_version" {
		t.Fatal(res.Reply)
	}
	replay := sendTurn(t, f.chats, f.seller, sellerRoom, "publish", "把时价改成73，直接发给对方")
	if replay.Reply.ID != res.Reply.ID || currentRoomBooking(t, f).Version != b.Version {
		t.Fatal(replay)
	}
	var queued int
	if err := f.chats.db.QueryRow("SELECT count(*) FROM booking_room_reports WHERE conversation_id=? AND version_no=2", sellerRoom).Scan(&queued); err != nil || queued != 0 {
		t.Fatal(queued, err)
	}

	answer = `{"reply":"我来确认。","action":"accept"}`
	for i, text := range []string{"感觉可以", "我不想接受", "她问我是否接受", "如果我接受会怎样"} {
		r := sendTurn(t, f.chats, f.buyer, buyerRoom, fmt.Sprint("maybe", i), text)
		if len(r.Reply.Cards) > 0 || currentRoomBooking(t, f).Version != b.Version {
			t.Fatal(r.Reply)
		}
	}
	r := sendTurn(t, f.chats, f.buyer, buyerRoom, "accept", "那就接受吧")
	if len(r.Reply.Cards) != 1 || r.Reply.Cards[0].Type != "contract_payment_confirmation" {
		t.Fatal(r.Reply)
	}
	var modal struct {
		Revision int64 `json:"expected_revision"`
		Version  int   `json:"version_no"`
		Amount   int64 `json:"total_price_cents"`
	}
	if err := json.Unmarshal(r.Reply.Cards[0].Data, &modal); err != nil || modal.Revision != b.Version || modal.Version != 2 || modal.Amount != 7300 {
		t.Fatal(modal, err)
	}
	if after := currentRoomBooking(t, f); after.Status != booking.Negotiating || after.BuyerAccepted {
		t.Fatal(after)
	}
	signed, err := f.bookings.Sign(ctx, f.buyer.UserID, b.ID, modal.Revision, modal.Version)
	if err != nil || signed.Status != booking.AwaitingPayment || signed.ChatConversationID != nil {
		t.Fatal(signed, err)
	}
	retry, err := f.chats.Retry(ctx, f.buyer, buyerRoom, r.Message.ID)
	if err != nil || retry.Reply.ID != r.Reply.ID || currentRoomBooking(t, f).Status != booking.AwaitingPayment {
		t.Fatal(retry, err)
	}
	paid, err := f.bookings.ConfirmPayment(ctx, f.buyer.UserID, b.ID, signed.Version)
	if err != nil || paid.ChatConversationID == nil {
		t.Fatal(paid, err)
	}
}

func TestNegotiationPrivateEditDiscussionAndDirectAcceptance(t *testing.T) {
	f := newTradeFixture(t)
	room := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	answer := ""
	connectModel(t, f.chats, func(_ context.Context, _ llm.Request) (llm.Result, error) { return modelAnswer(answer), nil })
	answer = `{"reply":"我来改。","changes":{"hourly_rate_cents":5000}}`
	sendTurn(t, f.chats, f.buyer, room, "consult", "我再压到50她会接吗")
	if d := privateRoomDraft(t, f, f.buyer); d.Revision != 0 {
		t.Fatal(d)
	}
	sendTurn(t, f.chats, f.buyer, room, "edit", "就把时价改成50")
	if d := privateRoomDraft(t, f, f.buyer); string(d.Changes["hourly_rate_cents"]) != "5000" {
		t.Fatal(d)
	}
	answer = `{"reply":"好。","action":"accept"}`
	r := sendTurn(t, f.chats, f.buyer, room, "unclear", "我接受")
	if !strings.Contains(r.Reply.Text, "草稿") || currentRoomBooking(t, f).BuyerAccepted || len(r.Reply.Cards) > 0 {
		t.Fatal(r.Reply)
	}
	sendTurn(t, f.chats, f.buyer, room, "original", "我接受对方的原版")
	b := currentRoomBooking(t, f)
	if !b.BuyerAccepted || b.SellerAccepted || b.Versions[0].Terms.HourlyRateCents != 6000 || len(privateRoomDraft(t, f, f.buyer).Changes) > 0 {
		t.Fatal(b)
	}
	sellerRoom := b.Detail(f.seller.UserID).NegotiationConversationID
	r = sendTurn(t, f.chats, f.seller, sellerRoom, "accept", "我接受")
	if len(r.Reply.Cards) != 0 || currentRoomBooking(t, f).Status != booking.AwaitingPayment {
		t.Fatal(r.Reply)
	}
}

func TestNegotiationTotalRounding(t *testing.T) {
	for _, tt := range []struct {
		name, text, rule string
		rate             int64
		visible          []string
		send             bool
	}{
		{"cap", "45分钟，总价不超过100，直接发", "exact", 13300, []string{"99.75", "133.00"}, true},
		{"floor", "45分钟，总价至少100", "exact", 13400, []string{"100.50", "134.00"}, false},
		{"exact", "45分钟，总价正好100，直接发", "at_least", 6000, []string{"99.75", "100.50"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newTradeFixture(t)
			room := f.b.Detail(f.buyer.UserID).NegotiationConversationID
			action := ""
			if strings.Contains(tt.text, "发") {
				action = `,"action":"send"`
			}
			answer := fmt.Sprintf(`{"reply":"好。","changes":{"duration_minutes":45,"total_price_cents":10000},"total_price_rule":%q%s}`, tt.rule, action)
			connectModel(t, f.chats, func(_ context.Context, _ llm.Request) (llm.Result, error) { return modelAnswer(answer), nil })
			r := sendTurn(t, f.chats, f.buyer, room, "amount", tt.text)
			for _, s := range tt.visible {
				if !strings.Contains(r.Reply.Text, s) {
					t.Fatal(r.Reply.Text)
				}
			}
			b := currentRoomBooking(t, f)
			terms := b.Versions[len(b.Versions)-1].Terms
			if tt.send {
				if len(b.Versions) != 2 {
					t.Fatal(b)
				}
			} else {
				if len(b.Versions) != 1 {
					t.Fatal(b)
				}
				var err error
				terms, err = terms.WithChanges(privateRoomDraft(t, f, f.buyer).Changes)
				if err != nil {
					t.Fatal(err)
				}
			}
			if terms.HourlyRateCents != tt.rate || terms.DurationMinutes != 45 {
				t.Fatal(terms)
			}
		})
	}
}

func TestNegotiationCalendarAndPartialSend(t *testing.T) {
	f := newTradeFixture(t)
	ctx := t.Context()
	room := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	cal := calendar.NewServiceWithClock(f.chats.db, func() time.Time { return f.now })
	day := f.now.In(roomZone).AddDate(0, 0, 15)
	start := time.Date(day.Year(), day.Month(), day.Day(), 14, 0, 0, 0, roomZone)
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
	if _, err := cal.Create(ctx, f.seller.UserID, calendar.AvailabilityInput{Slot: slot}); err != nil {
		t.Fatal(err)
	}
	stage := 0
	connectModel(t, f.chats, func(_ context.Context, req llm.Request) (llm.Result, error) {
		facts := roomSnapshot(t, req)
		stage++
		switch stage {
		case 1:
			if strings.Contains(fmt.Sprint(facts["available_slots"]), start.Format("2006-01-02")) {
				t.Fatal(facts)
			}
			return modelAnswer(fmt.Sprintf(`{"reply":"我查一下。","requested_date":%q}`, start.Format(time.DateOnly))), nil
		case 2:
			if !strings.Contains(fmt.Sprint(facts["available_slots"]), start.Format(time.RFC3339)) || facts["queried_date"] != start.Format(time.DateOnly) {
				t.Fatal(facts)
			}
			return modelAnswer(fmt.Sprintf(`{"reply":"先改草稿。","changes":{"start_at":%q}}`, start.Format(time.RFC3339))), nil
		case 3:
			return modelAnswer(fmt.Sprintf(`{"reply":"准备发。","changes":{"start_at":%q,"hourly_rate_cents":9500},"action":"send"}`, start.Add(30*time.Minute).Format(time.RFC3339))), nil
		default:
			return modelAnswer(fmt.Sprintf(`{"reply":"好。","changes":{"start_at":%q}%s}`, start.AddDate(0, 0, 1).Format(time.RFC3339), map[bool]string{true: `,"action":"send"`}[stage == 5])), nil
		}
	})
	sendTurn(t, f.chats, f.buyer, room, "far", "把时间改到"+start.Format(time.DateOnly)+"下午两点")
	before := privateRoomDraft(t, f, f.buyer)
	if len(before.Changes) != 2 {
		t.Fatal(before)
	}
	r := sendTurn(t, f.chats, f.buyer, room, "partial", "改成两点半，时价95，直接发")
	d := privateRoomDraft(t, f, f.buyer)
	if len(r.Reply.Cards) != 2 || r.Reply.Cards[1].Type != "contract_time_picker" || string(d.Changes["hourly_rate_cents"]) != "9500" || string(d.Changes["start_at"]) != string(before.Changes["start_at"]) || len(currentRoomBooking(t, f).Versions) != 1 {
		t.Fatal(r.Reply, d)
	}
	sellerRoom := f.b.Detail(f.seller.UserID).NegotiationConversationID
	sendTurn(t, f.chats, f.seller, sellerRoom, "unlisted", "改到次日下午两点")
	next := calendar.Slot{StartAt: slot.StartAt.AddDate(0, 0, 1), EndAt: slot.EndAt.AddDate(0, 0, 1)}
	covered := func() bool {
		yes, err := cal.CoversAvailability(ctx, f.chats.db, f.seller.UserID, next)
		if err != nil {
			t.Fatal(err)
		}
		return yes
	}
	if covered() {
		t.Fatal("private edit opened public calendar")
	}
	sendTurn(t, f.chats, f.seller, sellerRoom, "publish", "就这样发出去")
	if !covered() || len(currentRoomBooking(t, f).Versions) != 2 || !privateRoomDraft(t, f, f.buyer).Stale {
		t.Fatal("seller publication did not open time or preserve buyer draft")
	}
}

func TestNegotiationUnusableDurationKeepsOnlyIndependentEdits(t *testing.T) {
	f := newTradeFixture(t)
	room := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	connectModel(t, f.chats, func(_ context.Context, _ llm.Request) (llm.Result, error) {
		return modelAnswer(`{"reply":"好。","changes":{"title":"速问","duration_minutes":2,"total_price_cents":1200},"action":"send"}`), nil
	})
	r := sendTurn(t, f.chats, f.buyer, room, "duration", "标题改成速问，约两分钟，总价12元，直接发")
	d := privateRoomDraft(t, f, f.buyer)
	if len(d.Changes) != 1 || string(d.Changes["title"]) != `"速问"` || len(r.Reply.Cards) != 2 || r.Reply.Cards[1].Type != "contract_time_picker" || currentRoomBooking(t, f).Version != f.b.Version {
		t.Fatal(d, r.Reply)
	}
}

func TestNegotiationReportDeliveryAndRetry(t *testing.T) {
	f := newTradeFixture(t)
	ctx := t.Context()
	buyerRoom := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	sellerRoom := f.b.Detail(f.seller.UserID).NegotiationConversationID
	if _, err := f.chats.Send(ctx, f.buyer, buyerRoom, SendInput{ClientMessageID: "before", Text: "新版请按我刚说的底线看"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.chats.Send(ctx, f.seller, sellerRoom, SendInput{ClientMessageID: "private", Text: "卖家的另一段私密交代"}); err != nil {
		t.Fatal(err)
	}
	terms := f.b.Versions[0].Terms.VersionInput
	terms.Title = "第二版公开标题"
	b, err := f.bookings.Propose(ctx, f.seller.UserID, f.b.ID, f.b.Version, 1, terms)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.chats.Send(ctx, f.buyer, buyerRoom, SendInput{ClientMessageID: "after", Text: "这条是新版发出后才说的"}); err != nil {
		t.Fatal(err)
	}
	failed := false
	connectModel(t, f.chats, func(_ context.Context, req llm.Request) (llm.Result, error) {
		facts := roomSnapshot(t, req)
		raw, err := json.Marshal(req.Messages)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "卖家的另一段私密交代") || strings.Contains(string(raw), "这条是新版发出后才说的") || (facts["event"] == "new_version") != strings.Contains(string(raw), "新版请按我刚说的底线看") {
			t.Fatal(string(raw))
		}
		if !failed {
			failed = true
			return llm.Result{}, errors.New("temporary model outage")
		}
		vs := facts["contract"].(map[string]any)["versions"].([]any)
		title := vs[len(vs)-1].(map[string]any)["terms"].(map[string]any)["title"]
		if facts["event"] == "first_version" && (len(vs) != 1 || title == terms.Title) {
			t.Fatal(facts)
		}
		if facts["event"] == "new_version" && (len(vs) != 2 || facts["role"] != "buyer" || facts["counterparty_accepted"] != true || facts["compare_changes"].(map[string]any)["title"] == nil) {
			t.Fatal(facts)
		}
		return modelAnswer(fmt.Sprintf(`{"reply":"%s %s 共%d版。"}`, facts["event"], facts["role"], len(vs))), nil
	})
	if worked, err := f.chats.ProcessRoomReport(ctx); !worked || err == nil {
		t.Fatal(worked, err)
	}
	restarted := NewService(f.chats.db)
	restarted.now = f.chats.now
	restarted.UseAgents(f.chats.roomAgent)
	f.now = f.now.Add(time.Minute)
	for i := 0; i < 4; i++ {
		if worked, err := restarted.ProcessRoomReport(ctx); err != nil || !worked {
			t.Fatal(i, worked, err)
		}
	}
	if worked, err := restarted.ProcessRoomReport(ctx); err != nil || worked {
		t.Fatal(worked, err)
	}
	for _, a := range []Actor{f.buyer, f.seller} {
		id := b.Detail(a.UserID).NegotiationConversationID
		for range 2 {
			page, err := restarted.Get(ctx, a, id)
			if err != nil {
				t.Fatal(page, err)
			}
			count := 0
			for _, m := range page.Messages.Items {
				if m.ClientMessageID != "" {
					continue
				}
				count++
				var card struct {
					Version int    `json:"version_no"`
					Event   string `json:"event"`
				}
				if len(m.Cards) != 1 || json.Unmarshal(m.Cards[0].Data, &card) != nil || card.Version != count {
					t.Fatal(m)
				}
				if card.Version == 2 {
					expected := "sent_version"
					if a.UserID == f.buyer.UserID {
						expected = "new_version"
					}
					if card.Event != expected {
						t.Fatal(card)
					}
				} else if card.Event != "first_version" || !strings.Contains(m.Text, string(b.Detail(a.UserID).Role)) {
					t.Fatal(card, m)
				}
			}
			if count != 2 {
				t.Fatal(count, page.Messages.Items)
			}
		}
	}
}

func TestNegotiationFactsKeepOriginalPrivateBriefs(t *testing.T) {
	f := newTradeFixture(t)
	ctx := t.Context()
	db := f.chats.db
	var reqID int64
	err := db.QueryRow(`INSERT INTO buy_requests(buyer_id,title,details,meeting_mode,hourly_rate_cents,duration_minutes,expected_total_price_cents,private_notes,created_at,updated_at) VALUES(?,'委托','需求','online',8600,60,8600,'买家私下上限',?,?) RETURNING id`, f.buyer.UserID, f.now.Unix(), f.now.Unix()).Scan(&reqID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO buy_request_time_windows(buy_request_id,start_at,end_at) VALUES(?,?,?)", reqID, f.b.LatestOffer.StartAt.Unix(), f.b.LatestOffer.EndAt.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO buy_request_publications(buy_request_id,published_at,updated_at) VALUES(?,?,?)", reqID, f.now.Unix(), f.now.Unix()); err != nil {
		t.Fatal(err)
	}
	var b booking.Booking
	err = booking.WithCurrent(ctx, db, func() time.Time { return f.now }, func(conn *sql.Conn, at time.Time) error {
		var e error
		b, e = f.bookings.CreateAgreement(ctx, conn, f.buyer.UserID, booking.Agreement{BuyRequestID: reqID, SellerID: f.seller.UserID, VersionInput: f.b.Versions[0].Terms.VersionInput, SellerBrief: booking.SellerBrief{Rate: new(int64(9700)), Preferences: []string{"卖家私下底线"}}, Transcript: []booking.BrokerMessage{{RoundNo: 1, Side: booking.Seller, At: at, Summary: "已沟通", Message: "这一轮的公开报价"}}}, at)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO profiles(user_id,handle,nickname,city,gender,created_at,updated_at) VALUES(?,'ROOMS','卖家','上海','female',1,1)", f.seller.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO seller_listings(user_id,first_listed_at,updated_at,expected_hourly_rate_cents,trading_preferences) VALUES(?,1,2,18700,'["此后修改的接单偏好"]')`, f.seller.UserID); err != nil {
		t.Fatal(err)
	}
	for _, side := range []struct {
		a          Actor
		own, other string
		mine, peer int64
	}{{f.buyer, "买家私下上限", "卖家私下底线", 8600, 9700}, {f.seller, "卖家私下底线", "买家私下上限", 9700, 8600}} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		facts, err := roomFacts(ctx, tx, b.Detail(side.a.UserID), booking.RoomDraft{}, "first_version", 1, f.now)
		tx.Rollback()
		if err != nil {
			t.Fatal(err)
		}
		mine := facts["mine"].(roomBackground)
		peer := facts["counterparty"].(map[string]any)["initial_hourly_rate_cents"].(*int64)
		raw, _ := json.Marshal(facts)
		if *mine.Rate != side.mine || *peer != side.peer || !slices.Contains(mine.Notes, side.own) || strings.Contains(string(raw), side.other) || strings.Contains(string(raw), "此后修改的接单偏好") || !strings.Contains(string(raw), "这一轮的公开报价") {
			t.Fatal(string(raw))
		}
	}
}

func TestNegotiationFollowUpDiscardAndVersionLimit(t *testing.T) {
	f := newTradeFixture(t)
	buyerRoom := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	sellerRoom := f.b.Detail(f.seller.UserID).NegotiationConversationID
	answer := `{"reply":"建议把时价改到55元。"}`
	connectModel(t, f.chats, func(_ context.Context, req llm.Request) (llm.Result, error) {
		_, text := readModelMessage(t, req.Messages[len(req.Messages)-1])
		if text == "就按你说的改" {
			raw, _ := json.Marshal(req.Messages)
			if !strings.Contains(string(raw), "建议把时价改到55元") {
				t.Fatal("missing prior recommendation")
			}
		}
		return modelAnswer(answer), nil
	})
	sendTurn(t, f.chats, f.buyer, buyerRoom, "advice", "你建议我报多少")
	answer = `{"reply":"把时价改为55元。","changes":{"hourly_rate_cents":5500}}`
	sendTurn(t, f.chats, f.buyer, buyerRoom, "adopt", "就按你说的改")
	if d := privateRoomDraft(t, f, f.buyer); string(d.Changes["hourly_rate_cents"]) != "5500" {
		t.Fatal(d)
	}
	answer = `{"reply":"好。","action":"discard"}`
	sendTurn(t, f.chats, f.buyer, buyerRoom, "discard", "放弃改动")
	if d := privateRoomDraft(t, f, f.buyer); len(d.Changes) != 0 {
		t.Fatal(d)
	}
	for i := 1; i <= 4; i++ {
		answer = fmt.Sprintf(`{"reply":"好。","changes":{"title":"主题%d"},"action":"send"}`, i)
		reply := sendTurn(t, f.chats, f.seller, sellerRoom, fmt.Sprint("send", i), fmt.Sprintf("标题改成「主题%d」，直接发出去", i))
		if i == 4 && !strings.Contains(reply.Reply.Text, "三次") {
			t.Fatal(reply.Reply)
		}
	}
	b := currentRoomBooking(t, f)
	if b.OffersUsed.Seller != 3 || len(b.Versions) != 4 || string(privateRoomDraft(t, f, f.seller).Changes["title"]) != `"主题4"` {
		t.Fatal(b)
	}
	answer = `{"reply":"好。","action":"accept"}`
	old := sendTurn(t, f.chats, f.buyer, buyerRoom, "old", "我接受第一版")
	if len(old.Reply.Cards) > 0 || !strings.Contains(old.Reply.Text, "第 4 版") || currentRoomBooking(t, f).BuyerAccepted {
		t.Fatal(old.Reply)
	}
}

func TestNegotiationSlowMessageCannotOverwriteManualDraft(t *testing.T) {
	f := newTradeFixture(t)
	ctx := t.Context()
	room := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	entered, release := make(chan struct{}), make(chan struct{})
	connectModel(t, f.chats, func(_ context.Context, req llm.Request) (llm.Result, error) {
		close(entered)
		<-release
		return modelAnswer(`{"reply":"好。","changes":{"title":"迟到的标题"},"action":"send"}`), nil
	})
	type result struct {
		msg SendResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		msg, err := f.chats.Send(ctx, f.buyer, room, SendInput{ClientMessageID: "slow", Text: "标题改成迟到的标题，直接发"})
		done <- result{msg, err}
	}()
	<-entered
	_, err := f.bookings.EditRoomDraft(ctx, f.buyer.UserID, f.b.ID, booking.DraftEdit{ExpectedRevision: new(int64(0)), BaseVersionNo: 1, Changes: booking.DraftChanges{"title": json.RawMessage(`"另一个设备刚保存"`)}})
	close(release)
	got := <-done
	if err != nil || got.err != nil || got.msg.Reply != nil {
		t.Fatal(err, got)
	}
	if _, err = f.chats.Retry(ctx, f.buyer, room, got.msg.Message.ID); !errors.Is(err, ErrRetrySuperseded) {
		t.Fatal(err)
	}
	if d := privateRoomDraft(t, f, f.buyer); string(d.Changes["title"]) != `"另一个设备刚保存"` || currentRoomBooking(t, f).Version != f.b.Version {
		t.Fatal(d)
	}
}

func TestNegotiationFailedReceiptRollsBackAndCanRetry(t *testing.T) {
	f := newTradeFixture(t)
	ctx := t.Context()
	room := f.b.Detail(f.seller.UserID).NegotiationConversationID
	connectModel(t, f.chats, func(_ context.Context, _ llm.Request) (llm.Result, error) {
		return modelAnswer(`{"reply":"好。","changes":{"title":"公开主题"},"action":"send"}`), nil
	})
	if _, err := f.chats.db.Exec(`CREATE TRIGGER fail_receipt BEFORE INSERT ON conversation_messages WHEN NEW.reply_to_id IS NOT NULL BEGIN SELECT RAISE(ABORT,'receipt failed'); END`); err != nil {
		t.Fatal(err)
	}
	msg, err := f.chats.Send(ctx, f.seller, room, SendInput{ClientMessageID: "retry-send", Text: "标题改成公开主题，发出去"})
	if err != nil || msg.Reply != nil || currentRoomBooking(t, f).Version != f.b.Version || privateRoomDraft(t, f, f.seller).Revision != 0 {
		t.Fatal(msg, err)
	}
	if _, err = f.chats.db.Exec("DROP TRIGGER fail_receipt"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		msg, err = f.chats.Retry(ctx, f.seller, room, msg.Message.ID)
		if err != nil || msg.Reply == nil || len(currentRoomBooking(t, f).Versions) != 2 {
			t.Fatal(msg, err)
		}
	}
}
