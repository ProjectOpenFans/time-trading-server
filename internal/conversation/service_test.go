package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
)

func conversationDB(t *testing.T) (*Service, *sql.DB, Actor) {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var id int64
	err = db.QueryRow("INSERT INTO users (email,password_hash,created_at,updated_at) VALUES ('buyer@example.test','test',1,1) RETURNING id").Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return NewService(db), db, Actor{UserID: id}
}

func openChat(t *testing.T, service *Service, actor Actor, scene string) Detail {
	t.Helper()
	d, _, err := service.Create(t.Context(), actor, scene)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func draftCard(t *testing.T, cards []Card) buyrequest.BuyRequest {
	t.Helper()
	var draft buyrequest.BuyRequest
	if len(cards) != 1 || cards[0].Type != BuyRequest || json.Unmarshal(cards[0].Data, &draft) != nil || draft.ID == 0 {
		t.Fatalf("expected one bound draft, got %v", cards)
	}
	return draft
}

func TestIndependentConversationsAndPaging(t *testing.T) {
	service, _, actor := conversationDB(t)
	ctx := t.Context()
	first := openChat(t, service, actor, BuyRequest)
	second := openChat(t, service, actor, BuyRequest)
	listing := openChat(t, service, actor, TimeListing)
	if draftCard(t, first.PinnedCards).ID == draftCard(t, second.PinnedCards).ID || len(listing.PinnedCards) != 0 {
		t.Fatal("scene bindings are not independent")
	}
	id := first.Conversation.ID
	var ids []int64
	for n := range 23 {
		result, err := service.Send(ctx, actor, id, SendInput{ClientMessageID: fmt.Sprint(n), Text: fmt.Sprint("问题", n)})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, result.Message.ID)
	}
	page, err := service.List(ctx, actor, ListFilter{Scene: BuyRequest, Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].LastMessagePreview != "问题22" || page.Next == nil {
		t.Fatalf("first list page: %+v, %v", page, err)
	}
	page, err = service.List(ctx, actor, ListFilter{Scene: BuyRequest, Limit: 1, After: page.Next})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != second.Conversation.ID || page.Next != nil {
		t.Fatalf("second page: %+v %v", page, err)
	}
	d, err := service.Get(ctx, actor, id)
	if err != nil || !d.Messages.HasMore || len(d.Messages.Items) != DefaultLimit || d.Messages.Items[0].ID != ids[3] ||
		d.Messages.Items[19].ID != ids[22] || d.SelfParticipantID != first.SelfParticipantID {
		t.Fatalf("detail: %+v %v", d, err)
	}
	older, err := service.Messages(ctx, actor, id, MessageFilter{BeforeID: ids[3], Limit: 3})
	if err != nil || older.HasMore || len(older.Items) != 3 || older.Items[0].ID != ids[0] || older.Items[2].ID != ids[2] {
		t.Fatalf("older: %+v %v", older, err)
	}
	newer, err := service.Messages(ctx, actor, id, MessageFilter{AfterID: ids[0], Limit: 2})
	if err != nil || !newer.HasMore || len(newer.Items) != 2 || newer.Items[0].ID != ids[1] || newer.Items[1].ID != ids[2] {
		t.Fatalf("newer: %+v %v", newer, err)
	}
}

func TestConcurrentSendAndAtomicBrokerReply(t *testing.T) {
	service, db, actor := conversationDB(t)
	ctx := t.Context()
	requests := buyrequest.NewService(db, calendar.NewService(db))
	d := openChat(t, service, actor, BuyRequest)
	id := d.Conversation.ID
	input := SendInput{ClientMessageID: "budget", Text: "预算 200 元"}
	const workers = 8
	var sends [workers]SendResult
	var failures [workers]error
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range workers {
		wg.Go(func() { <-start; sends[i], failures[i] = service.Send(ctx, actor, id, input) })
	}
	close(start)
	wg.Wait()
	original := sends[0].Message.ID
	for i, sent := range sends {
		if failures[i] != nil || original == 0 || sent.Message.ID != original || sent.Reply != nil || sent.Message.Cards == nil {
			t.Fatalf("send %d: %+v %v", i, sent, failures[i])
		}
	}
	_, err := service.Send(ctx, actor, id, SendInput{ClientMessageID: input.ClientMessageID, Text: "改成其他内容"})
	if !errors.Is(err, ErrMessageConflict) {
		t.Fatal(err)
	}

	patch := buyrequest.Patch{ExpectedTotalPriceCents: buyrequest.Set(new(int64(20000)))}
	_, err = service.Reply(ctx, id, original, func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
		_, err := requests.UpdateConversationDraft(ctx, tx, id, patch)
		return ReplyContent{}, err
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid reply: %v", err)
	}
	failed, err := service.Get(ctx, actor, id)
	if err != nil || len(failed.Messages.Items) != 1 || draftCard(t, failed.PinnedCards).ExpectedTotalPriceCents != nil {
		t.Fatalf("partial reply committed: %+v %v", failed, err)
	}

	var applied atomic.Int32
	var replies [workers]Message
	build := func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
		applied.Add(1)
		draft, err := requests.UpdateConversationDraft(ctx, tx, id, patch)
		if err != nil {
			return ReplyContent{}, err
		}
		raw, err := json.Marshal(draft)
		return ReplyContent{Text: "已写入草稿", Cards: []Card{{Type: BuyRequest, Data: raw}}}, err
	}
	for i := range workers {
		wg.Go(func() { replies[i], failures[i] = service.Reply(ctx, id, original, build) })
	}
	wg.Wait()
	for i, reply := range replies {
		if failures[i] != nil || reply.ID != replies[0].ID || reply.ReplyToID == nil || *reply.ReplyToID != original ||
			reply.SenderParticipantID == d.SelfParticipantID || applied.Load() != 1 {
			t.Fatalf("reply %d: %+v %v, applied %d", i, reply, failures[i], applied.Load())
		}
	}
	draftID := draftCard(t, d.PinnedCards).ID
	_, err = requests.Update(ctx, buyrequest.Owner{UserID: actor.UserID}, draftID, buyrequest.Patch{ExpectedTotalPriceCents: buyrequest.Set(new(int64(30000)))})
	if err != nil {
		t.Fatal(err)
	}
	replay, err := service.Send(ctx, actor, id, input)
	if err != nil || replay.Reply == nil || replay.Reply.ID != replies[0].ID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	current, history := draftCard(t, replay.PinnedCards), draftCard(t, replay.Reply.Cards)
	if current.ExpectedTotalPriceCents == nil || *current.ExpectedTotalPriceCents != 30000 ||
		history.ExpectedTotalPriceCents == nil || *history.ExpectedTotalPriceCents != 20000 {
		t.Fatal(current, history)
	}
	if err := requests.Delete(ctx, buyrequest.Owner{UserID: actor.UserID}, draftID); err != nil {
		t.Fatal(err)
	}
	deleted, err := service.Get(ctx, actor, id)
	if err != nil || len(deleted.PinnedCards) != 0 || len(deleted.Messages.Items) != 2 || len(deleted.Messages.Items[1].Cards) != 1 {
		t.Fatalf("after deletion: %+v %v", deleted, err)
	}
}

func TestSynchronousReplyUsesCommittedUserMessage(t *testing.T) {
	service, db, actor := conversationDB(t)
	requests := buyrequest.NewService(db, calendar.NewService(db))
	ctx := t.Context()
	d := openChat(t, service, actor, BuyRequest)
	id := d.Conversation.ID
	var calls int
	service.PrepareReply = func(ctx context.Context, scene string, sender Actor, conversationID int64, m Message) (ApplyReply, error) {
		calls++
		history, err := service.Messages(ctx, sender, conversationID, MessageFilter{Limit: 1})
		if err != nil || scene != BuyRequest || len(history.Items) != 1 || history.Items[0].ID != m.ID {
			t.Fatalf("uncommitted input: %+v %v", history, err)
		}
		if m.Text == "稍后处理" {
			return nil, errors.New("test responder unavailable")
		}
		return func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
			_, err := requests.UpdateConversationDraft(ctx, tx, id, buyrequest.Patch{Title: buyrequest.Set("作品集交流")})
			return ReplyContent{Text: "已设置标题"}, err
		}, nil
	}
	input := SendInput{ClientMessageID: "title", Text: "标题是作品集交流"}
	for range 2 {
		r, err := service.Send(ctx, actor, id, input)
		if err != nil || r.Reply == nil || r.Reply.ReplyToID == nil || *r.Reply.ReplyToID != r.Message.ID ||
			draftCard(t, r.PinnedCards).Title != "作品集交流" || calls != 1 {
			t.Fatalf("synchronous send: %+v %v, calls=%d", r, err, calls)
		}
	}
	pending, err := service.Send(ctx, actor, id, SendInput{ClientMessageID: "later", Text: "稍后处理"})
	if err != nil || pending.Reply != nil || pending.Message.ID == 0 {
		t.Fatalf("failed responder lost input: %+v %v", pending, err)
	}
}

func TestMessageForeignKeysStayInConversation(t *testing.T) {
	service, db, actor := conversationDB(t)
	first := openChat(t, service, actor, TimeListing)
	second := openChat(t, service, actor, TimeListing)
	sent, err := service.Send(t.Context(), actor, first.Conversation.ID, SendInput{ClientMessageID: "one", Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct {
		sender        int64
		reply, client any
	}{
		{first.SelfParticipantID, nil, "cross-sender"},
		{second.Participants[1].ID, sent.Message.ID, nil},
	} {
		_, err := db.Exec(`INSERT INTO conversation_messages (conversation_id,sender_participant_id,text,cards,reply_to_id,client_message_id,created_at)
			VALUES (?,?,'hello','[]',?,?,1)`, second.Conversation.ID, pair.sender, pair.reply, pair.client)
		if err == nil {
			t.Fatalf("accepted cross-conversation message: %+v", pair)
		}
	}
}
