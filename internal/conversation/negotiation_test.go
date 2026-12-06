package conversation

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/llm"
)

func TestPrivateContractSuggestionRequiresExplicitPublication(t *testing.T) {
	f := newTradeFixture(t)
	ctx := t.Context()
	room := f.b.Detail(f.buyer.UserID).NegotiationConversationID
	other := f.b.Detail(f.seller.UserID).NegotiationConversationID
	if _, err := f.chats.Send(ctx, f.seller, other, SendInput{ClientMessageID: "peer", Text: "另一方的私密想法"}); err != nil {
		t.Fatal(err)
	}
	turns := 0
	connectModel(t, f.chats, func(_ context.Context, req llm.Request) (llm.Result, error) {
		turns++
		var snapshot struct {
			Role     string
			Contract booking.Contract
			Draft    booking.ContractTerms `json:"private_draft"`
		}
		var last struct{ Content string }
		if err := json.Unmarshal(req.Messages[len(req.Messages)-2], &last); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(last.Content), &snapshot); err != nil {
			t.Fatal(err)
		}
		if snapshot.Role != "buyer" || snapshot.Contract.CurrentVersionNo != 1 || snapshot.Draft.Title != "只有我能看到的标题" || len(req.Tools) != 0 {
			t.Fatalf("unexpected agent input: %+v, tools %d", snapshot, len(req.Tools))
		}
		for _, raw := range req.Messages {
			if strings.Contains(string(raw), "另一方的私密想法") || strings.Contains(string(raw), "private_notes") {
				t.Fatal("private context crossed room boundary")
			}
		}
		return modelAnswer(`{"reply":"建议改为线下见面。","changes":{"meeting_mode":"offline","location":"西门"}}`), nil
	})
	in := SendInput{ClientMessageID: "suggest", Text: "约在线下西门见面", DraftContext: &DraftContext{1, booking.DraftChanges{"title": json.RawMessage(`"只有我能看到的标题"`)}}}
	got, err := f.chats.Send(ctx, f.buyer, room, in)
	if err != nil || got.Reply == nil || got.Reply.ReplyToID == nil || *got.Reply.ReplyToID != got.Message.ID || len(got.Reply.Cards) != 1 || got.Reply.Cards[0].Type != draftPatch {
		t.Fatal(got, err)
	}
	var patch DraftContext
	if err := json.Unmarshal(got.Reply.Cards[0].Data, &patch); err != nil || patch.BaseVersionNo != 1 || len(patch.Changes) != 2 {
		t.Fatal(patch, err)
	}
	before, err := f.bookings.Get(ctx, f.seller.UserID, f.b.ID)
	if err != nil || before.Version != f.b.Version || len(before.Versions) != 1 || before.Versions[0].Terms.Location != nil {
		t.Fatal(before, err)
	}
	private, err := f.chats.Get(ctx, f.seller, other)
	if err != nil || len(private.Messages.Items) != 1 || private.Messages.Items[0].Text != "另一方的私密想法" {
		t.Fatal(private, err)
	}
	terms, err := in.DraftContext.terms(before.Detail(f.buyer.UserID))
	if err != nil {
		t.Fatal(err)
	}
	proposed, err := terms.WithChanges(patch.Changes)
	if err != nil {
		t.Fatal(err)
	}
	published, err := f.bookings.Propose(ctx, f.buyer.UserID, f.b.ID, before.Version, 1, proposed.VersionInput)
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []Actor{f.buyer, f.seller} {
		b, err := f.bookings.Get(ctx, who.UserID, f.b.ID)
		if err != nil || b.Version != published.Version || len(b.Versions) != 2 || !reflect.DeepEqual(b.Versions[1].Terms, proposed) {
			t.Fatal(b, err)
		}
	}
	duplicate, err := f.chats.Send(ctx, f.buyer, room, in)
	if err != nil || turns != 1 || duplicate.Reply == nil || duplicate.Reply.ID != got.Reply.ID {
		t.Fatal(duplicate, err, turns)
	}
	in.DraftContext.Changes["title"] = json.RawMessage(`"另一标题"`)
	if _, err = f.chats.Send(ctx, f.buyer, room, in); !errors.Is(err, ErrMessageConflict) {
		t.Fatal(err)
	}
	in.ClientMessageID = "stale"
	if _, err = f.chats.Send(ctx, f.buyer, room, in); !errors.Is(err, booking.ErrVersionConflict) {
		t.Fatal(err)
	}
}

func TestNegotiationFailureRetryAndConcurrentTransitions(t *testing.T) {
	for _, transition := range []string{"retry", "version", "payment"} {
		t.Run(transition, func(t *testing.T) {
			f := newTradeFixture(t)
			ctx := t.Context()
			room := f.b.Detail(f.buyer.UserID).NegotiationConversationID
			in := SendInput{ClientMessageID: "q", Text: "想问一下这份合同", DraftContext: &DraftContext{1, booking.DraftChanges{}}}
			if transition == "payment" {
				f.finalize(t)
				in.DraftContext = nil
			}
			connectModel(t, f.chats, func(context.Context, llm.Request) (llm.Result, error) {
				if transition == "retry" {
					return modelAnswer(`{"reply":"地点建议","changes":{"location":"线上合同中的地址"}}`), nil
				}
				return llm.Result{}, errors.New("upstream unavailable")
			})
			saved, err := f.chats.Send(ctx, f.buyer, room, in)
			if err != nil || saved.Message.ID == 0 || saved.Reply != nil {
				t.Fatal(saved, err)
			}
			calls := 0
			connectModel(t, f.chats, func(context.Context, llm.Request) (llm.Result, error) {
				calls++
				switch transition {
				case "version":
					terms := f.b.Versions[0].Terms.VersionInput
					terms.Title = "对方已发布的新标题"
					if _, err := f.bookings.Propose(ctx, f.seller.UserID, f.b.ID, f.b.Version, 1, terms); err != nil {
						t.Fatal(err)
					}
				case "payment":
					if _, err := f.bookings.ConfirmPayment(ctx, f.buyer.UserID, f.b.ID, f.b.Version); err != nil {
						t.Fatal(err)
					}
				}
				return modelAnswer(`{"reply":"你可以考虑这个标题。","changes":{"title":"延迟到达的建议"}}`), nil
			})
			if duplicate, err := f.chats.Send(ctx, f.buyer, room, in); err != nil || duplicate.Reply != nil || calls != 0 {
				t.Fatal(duplicate, calls, err)
			}
			result, err := f.chats.Retry(ctx, f.buyer, room, saved.Message.ID)
			if calls != 1 {
				t.Fatal(calls, err)
			}
			switch transition {
			case "retry":
				if err != nil || result.Reply == nil || len(result.Reply.Cards) != 1 {
					t.Fatal(result, err)
				}
				again, err := f.chats.Retry(ctx, f.buyer, room, saved.Message.ID)
				if err != nil || again.Reply.ID != result.Reply.ID || calls != 1 {
					t.Fatal(again, err)
				}
			case "version":
				if !errors.Is(err, ErrRetrySuperseded) {
					t.Fatal(result, err)
				}
			case "payment":
				if !errors.Is(err, ErrReadOnly) {
					t.Fatal(result, err)
				}
			}
			if transition != "retry" {
				d, err := f.chats.Get(ctx, f.buyer, room)
				if err != nil || len(d.Messages.Items) != 1 {
					t.Fatal(d, err)
				}
			}
		})
	}
}

func TestNegotiationFinalContractAllowsOnlyQuestions(t *testing.T) {
	f := newTradeFixture(t)
	f.finalize(t)
	id := f.b.Detail(f.seller.UserID).NegotiationConversationID
	question := SendInput{ClientMessageID: "signed", Text: "付款时间还能改吗？"}
	called := 0
	connectModel(t, f.chats, func(context.Context, llm.Request) (llm.Result, error) {
		called++
		if called == 1 {
			return modelAnswer(`{"reply":"可以在付款截止前完成支付。"}`), nil
		}
		return modelAnswer(`{"reply":"修改建议","changes":{"title":"新标题"}}`), nil
	})
	r, err := f.chats.Send(t.Context(), f.seller, id, question)
	if err != nil || r.Reply == nil || r.Reply.Text != "可以在付款截止前完成支付。" || len(r.Reply.Cards) != 0 {
		t.Fatal(r, err)
	}
	question.ClientMessageID = "edit"
	question.DraftContext = &DraftContext{1, booking.DraftChanges{}}
	if _, err := f.chats.Send(t.Context(), f.seller, id, question); !errors.Is(err, booking.ErrInvalidBookingState) || called != 1 {
		t.Fatal(err, called)
	}
	question.DraftContext = nil
	r, err = f.chats.Send(t.Context(), f.seller, id, question)
	if err != nil || r.Reply == nil || len(r.Reply.Cards) != 0 || called != 2 {
		t.Fatal(r, err)
	}
}
