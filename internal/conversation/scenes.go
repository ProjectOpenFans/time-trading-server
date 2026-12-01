package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"time-trading-server/internal/buyrequest"
)

const (
	BuyRequest  = "buy_request"
	TimeListing = "time_listing"
	Discussion  = "discussion"
)

type scene struct {
	title string
	open  func(context.Context, *sql.Tx, int64, int64, string) error
	cards func(context.Context, *sql.Tx, int64, Participant) ([]Card, error)
	claim func(context.Context, *sql.Tx, int64, int64, string) error
}

var scenes = map[string]scene{
	BuyRequest:  {title: "发布求购", open: buyrequest.CreateConversationDraft, cards: buyRequestCards, claim: buyrequest.ClaimConversationDraft},
	TimeListing: {title: "上架我的时间", cards: sellerCards},
	Discussion:  {title: "双方讨论"},
}

func buyRequestCards(ctx context.Context, tx *sql.Tx, id int64, viewer Participant) ([]Card, error) {
	draft, err := buyrequest.ConversationDraft(ctx, tx, id, viewer.UserID, viewer.guestHash)
	if errors.Is(err, buyrequest.ErrNotFound) {
		return []Card{}, nil
	}
	if err != nil {
		return nil, err
	}
	editor, err := buyrequest.ReadEditor(ctx, tx, id, draft, time.Now())
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(editor)
	if err != nil {
		return nil, err
	}
	return []Card{{Type: BuyRequest, Data: data}}, nil
}

func (s scene) pinnedCards(ctx context.Context, tx *sql.Tx, id int64, viewer Participant) ([]Card, error) {
	if s.cards == nil {
		return []Card{}, nil
	}
	return s.cards(ctx, tx, id, viewer)
}
