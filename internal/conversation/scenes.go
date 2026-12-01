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
	cards func(*Service, context.Context, *sql.Tx, int64, Participant, time.Time) ([]Card, error)
	claim func(context.Context, *sql.Tx, int64, int64, string) error
}

var scenes = map[string]scene{
	BuyRequest:  {title: "发布求购", open: buyrequest.CreateConversationDraft, cards: (*Service).buyRequestCards, claim: buyrequest.ClaimConversationDraft},
	TimeListing: {title: "上架我的时间", cards: (*Service).sellerCards},
	Discussion:  {title: "双方讨论"},
}

func (s *Service) buyRequestCards(ctx context.Context, tx *sql.Tx, id int64, viewer Participant, at time.Time) ([]Card, error) {
	draft, err := buyrequest.ConversationDraft(ctx, tx, id, viewer.UserID, viewer.guestHash)
	if errors.Is(err, buyrequest.ErrNotFound) {
		return []Card{}, nil
	}
	if err != nil {
		return nil, err
	}
	editor, err := s.requests.ReadEditor(ctx, tx, id, draft, at)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(editor)
	if err != nil {
		return nil, err
	}
	return []Card{{Type: BuyRequest, Data: data}}, nil
}

func (s *Service) pinnedCards(ctx context.Context, tx *sql.Tx, scene string, id int64, viewer Participant, at time.Time) ([]Card, error) {
	cards := scenes[scene].cards
	if cards == nil {
		return []Card{}, nil
	}
	return cards(s, ctx, tx, id, viewer, at)
}
