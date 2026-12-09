package conversation

import (
	"errors"
	"testing"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/testfixture"
	"time-trading-server/internal/testfixture/brokerdeal"
)

type tradeFixture struct {
	chats         *Service
	bookings      *booking.Service
	buyer, seller Actor
	b             booking.Booking
	now           time.Time
}

func newTradeFixture(t *testing.T) *tradeFixture {
	t.Helper()
	ctx := t.Context()
	chats, db, buyer := conversationDB(t)
	f := &tradeFixture{chats: chats, buyer: buyer, now: time.Now().UTC().Truncate(time.Minute)}
	chats.now = func() time.Time { return f.now }
	if err := db.QueryRow("INSERT INTO users(email,password_hash,created_at,updated_at) VALUES('seller@example.test','test',1,1) RETURNING id").Scan(&f.seller.UserID); err != nil {
		t.Fatal(err)
	}
	c := calendar.NewServiceWithClock(db, chats.now)
	f.bookings = booking.NewServiceWithClock(db, c, chats.now)
	req, err := testfixture.Publication(ctx, db, buyer.UserID, f.now)
	if err != nil {
		t.Fatal(err)
	}
	slot := calendar.Slot{StartAt: f.now.Add(72 * time.Hour), EndAt: f.now.Add(73 * time.Hour)}
	if _, err = c.Create(ctx, f.seller.UserID, calendar.AvailabilityInput{Slot: slot}); err != nil {
		t.Fatal(err)
	}
	f.b, err = brokerdeal.Record(ctx, db, f.bookings, f.now, buyer.UserID, f.seller.UserID, req, slot, "讨论主题", 6000)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *tradeFixture) finalize(t *testing.T) {
	t.Helper()
	for _, actor := range []Actor{f.buyer, f.seller} {
		var err error
		f.b, err = f.bookings.Sign(t.Context(), actor.UserID, f.b.ID, f.b.Version, 1)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestTradeRoomVisibilityAndArchiveBoundaries(t *testing.T) {
	f := newTradeFixture(t)
	ctx := t.Context()
	buyerRoom := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	sellerRoom := f.b.Detail(f.seller.UserID).NegotiationConversationID
	if buyerRoom == sellerRoom || sellerRoom == 0 || buyerRoom == 0 || f.b.ChatConversationID != nil {
		t.Fatal(f.b)
	}
	for _, side := range []struct {
		actor      Actor
		own, other int64
	}{{f.buyer, buyerRoom, sellerRoom}, {f.seller, sellerRoom, buyerRoom}} {
		page, err := f.chats.List(ctx, side.actor, ListFilter{Scene: Negotiation, Limit: 20})
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != side.own || page.Items[0].ReadOnly {
			t.Fatal(page, err)
		}
		if _, err = f.chats.Get(ctx, side.actor, side.other); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if _, err = f.chats.Send(ctx, side.actor, side.other, SendInput{ClientMessageID: "secret", Text: "隔离"}); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	if _, err := f.chats.Get(ctx, Actor{}, buyerRoom); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatal(err)
	}
	f.finalize(t)
	question := SendInput{ClientMessageID: "deadline", Text: "付款截止是何时？"}
	asked, err := f.chats.Send(ctx, f.buyer, buyerRoom, question)
	if err != nil {
		t.Fatal(err)
	}
	f.b, err = f.bookings.ConfirmPayment(ctx, f.buyer.UserID, f.b.ID, f.b.Version)
	if err != nil {
		t.Fatal(err)
	}
	shared := *f.b.ChatConversationID
	if replay, err := f.chats.Send(ctx, f.buyer, buyerRoom, question); err != nil || replay.Message.ID != asked.Message.ID {
		t.Fatal(replay, err)
	}
	if _, err = f.chats.Send(ctx, f.buyer, buyerRoom, SendInput{ClientMessageID: "archive", Text: "已支付"}); !errors.Is(err, ErrReadOnly) {
		t.Fatal(err)
	}
	for _, side := range []struct {
		a  Actor
		id int64
	}{{f.buyer, buyerRoom}, {f.seller, sellerRoom}} {
		p, err := f.chats.Messages(ctx, side.a, side.id, MessageFilter{AfterID: new(asked.Message.ID), Limit: 1})
		if err != nil || len(p.Items) != 0 || p.Room == nil || !p.Room.ReadOnly || p.Room.BookingRevision != f.b.Version {
			t.Fatal(p, err)
		}
	}
	if _, err = f.chats.MarkRead(ctx, f.buyer, shared, asked.Message.ID); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	f.b, err = f.bookings.Cancel(ctx, f.buyer.UserID, f.b.ID, f.b.Version)
	if err != nil {
		t.Fatal(err)
	}
	closes := *f.b.Detail(f.buyer.UserID).ChatClosesAt
	f.now = closes.Add(-time.Microsecond)
	input := SendInput{ClientMessageID: "last", Text: "退款收到了。"}
	last, err := f.chats.Send(ctx, f.seller, shared, input)
	if err != nil {
		t.Fatal(err)
	}
	f.now = closes
	if _, err = f.chats.Send(ctx, f.seller, shared, SendInput{ClientMessageID: "late", Text: "谢谢"}); !errors.Is(err, ErrReadOnly) {
		t.Fatal(err)
	}
	detail, err := f.chats.Get(ctx, f.buyer, shared)
	if err != nil || !detail.Conversation.ReadOnly || *detail.Conversation.ChatClosesAt != closes || *detail.Conversation.UnreadCount != 1 || detail.SelfLastReadMessageID != nil || len(detail.Messages.Items) != 1 {
		t.Fatal(detail, err)
	}
	if got, err := f.chats.MarkRead(ctx, f.buyer, shared, last.Message.ID); err != nil || got != last.Message.ID {
		t.Fatal(got, err)
	}
}

func TestUnpaidRoomExpiresWithoutDiscussion(t *testing.T) {
	f := newTradeFixture(t)
	id := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	f.now = f.b.LatestOffer.StartAt
	if _, err := f.chats.Send(t.Context(), f.buyer, id, SendInput{ClientMessageID: "expired", Text: "继续"}); !errors.Is(err, ErrReadOnly) {
		t.Fatal(err)
	}
	page, err := f.chats.Messages(t.Context(), f.buyer, id, MessageFilter{AfterID: new(int64(0)), Limit: 10})
	if err != nil || page.Room == nil || !page.Room.ReadOnly || page.Room.BookingStatus != "cancelled" || page.Room.ChatClosesAt != nil {
		t.Fatal(page, err)
	}
	chats, err := f.chats.List(t.Context(), f.buyer, ListFilter{Scene: Discussion, Limit: 10})
	if err != nil || len(chats.Items) != 0 {
		t.Fatal(chats, err)
	}
}

func TestRoomCreationRollsBackWithBookingAndPayment(t *testing.T) {
	f := newTradeFixture(t)
	ctx := t.Context()
	db := f.chats.db
	counts := func(rooms, bookings int) {
		t.Helper()
		var gotRooms, gotConversations, gotPeople, gotBookings int
		err := db.QueryRow(`SELECT (SELECT count(*) FROM booking_conversations),(SELECT count(*) FROM conversations),(SELECT count(*) FROM conversation_participants),(SELECT count(*) FROM bookings)`).Scan(&gotRooms, &gotConversations, &gotPeople, &gotBookings)
		if err != nil || gotRooms != rooms || gotConversations != rooms || gotPeople != rooms*2 || gotBookings != bookings {
			t.Fatal(gotRooms, gotConversations, gotPeople, gotBookings, err)
		}
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_room BEFORE INSERT ON booking_conversations WHEN NEW.room IN ('seller_agent','discussion') BEGIN SELECT RAISE(ABORT,'room unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	terms := f.b.LatestOffer.Terms
	if _, err := brokerdeal.Record(ctx, db, f.bookings, f.now, f.buyer.UserID, f.seller.UserID, f.b.BuyRequestID, terms.Slot, terms.Title, terms.PriceCents); err == nil {
		t.Fatal("created booking with a missing private room")
	}
	counts(2, 1)
	f.finalize(t)
	if _, err := f.bookings.ConfirmPayment(ctx, f.buyer.UserID, f.b.ID, f.b.Version); err == nil {
		t.Fatal("payment committed without discussion")
	}
	held, err := f.bookings.Get(ctx, f.buyer.UserID, f.b.ID)
	if err != nil || held.Status != booking.AwaitingPayment || held.Version != f.b.Version || held.ChatConversationID != nil {
		t.Fatal(held, err)
	}
	counts(2, 1)
	if _, err = db.Exec("DROP TRIGGER reject_room"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.bookings.ConfirmPayment(ctx, f.buyer.UserID, f.b.ID, f.b.Version); err != nil {
		t.Fatal(err)
	}
	counts(3, 1)
}
