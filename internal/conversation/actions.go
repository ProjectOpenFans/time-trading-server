package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"time-trading-server/internal/buyrequest"
)

var ErrActionConflict = errors.New("client action ID already used for a different action")

type ActionInput struct {
	ClientActionID string          `json:"client_action_id"`
	Action         string          `json:"action"`
	Data           json.RawMessage `json:"data"`
}

type ActionResult struct {
	Message     Message `json:"message"`
	PinnedCards []Card  `json:"pinned_cards"`
}

type actionOutcome struct {
	Action string `json:"action"`
	Result string `json:"result"`
	After  any    `json:"after"`
}

func makeCard(kind string, data any) (Card, error) {
	raw, err := json.Marshal(data)
	return Card{Type: kind, Data: raw}, err
}

func decodeFields(data json.RawMessage, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if len(data) == 0 || data[0] != '{' || decoder.Decode(dst) != nil {
		return ErrInvalid
	}
	return nil
}

func (in ActionInput) canonical() (string, error) {
	if strings.TrimSpace(in.ClientActionID) == "" || strings.TrimSpace(in.Action) == "" {
		return "", ErrInvalid
	}
	if !json.Valid(in.Data) {
		return "", ErrInvalid
	}
	var fields map[string]any
	decoder := json.NewDecoder(bytes.NewReader(in.Data))
	decoder.UseNumber()
	if err := decoder.Decode(&fields); err != nil || fields == nil {
		return "", ErrInvalid
	}
	raw, err := json.Marshal([]any{in.Action, fields})
	return string(raw), err
}

func (s *Service) Act(ctx context.Context, actor Actor, id int64, in ActionInput) (ActionResult, error) {
	request, err := in.canonical()
	if err != nil {
		return ActionResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ActionResult{}, err
	}
	defer tx.Rollback()
	if err := lockConversation(ctx, tx, id); err != nil {
		return ActionResult{}, err
	}
	self, scene, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return ActionResult{}, err
	}
	var previous string
	err = tx.QueryRowContext(ctx, `SELECT action_request FROM conversation_messages WHERE sender_participant_id=? AND client_action_id=?`, self.ID, in.ClientActionID).Scan(&previous)
	var m Message
	switch {
	case errors.Is(err, sql.ErrNoRows):
		result, err := s.applyAction(ctx, tx, id, scene, self, in)
		if err != nil {
			return ActionResult{}, err
		}
		card, err := makeCard("action_result", result)
		if err != nil {
			return ActionResult{}, err
		}
		m, err = insertMessage(ctx, tx, id, self.ID, messageOrigin{actionID: in.ClientActionID, actionRequest: request}, ReplyContent{Cards: []Card{card}})
		if err != nil {
			return ActionResult{}, err
		}
	case err != nil:
		return ActionResult{}, err
	case request != previous:
		return ActionResult{}, ErrActionConflict
	default:
		m, err = scanMessage(tx.QueryRowContext(ctx, "SELECT "+messageColumns+" FROM conversation_messages WHERE sender_participant_id=? AND client_action_id=?", self.ID, in.ClientActionID))
		if err != nil {
			return ActionResult{}, err
		}
	}
	cards, err := scenes[scene].pinnedCards(ctx, tx, id, self)
	if err != nil {
		return ActionResult{}, err
	}
	return commit(tx, ActionResult{m, cards})
}

func (s *Service) applyAction(ctx context.Context, tx *sql.Tx, id int64, scene string, self Participant, in ActionInput) (actionOutcome, error) {
	out := actionOutcome{Action: in.Action, Result: "updated"}
	if scene != BuyRequest || in.Action != "edit_draft" {
		return out, ErrInvalid
	}
	if _, err := buyrequest.ConversationDraft(ctx, tx, id, self.UserID, self.guestHash); err != nil {
		return out, err
	}
	var patch buyrequest.Patch
	if err := decodeFields(in.Data, &patch); err != nil {
		return out, err
	}
	draft, err := s.requests.UpdateConversationDraft(ctx, tx, id, patch)
	out.After = draft
	return out, err
}
