package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"time-trading-server/internal/booking/negotiation"
	"time-trading-server/internal/statechange"
)

var ErrActionConflict = errors.New("client action ID already used for a different action")

type ActionInput struct {
	ClientActionID string          `json:"client_action_id"`
	Action         string          `json:"action"`
	Data           json.RawMessage `json:"data"`
}

type ActionResult = SendResult

type actionOutcome struct {
	submitted json.RawMessage
	Bookings  []negotiation.Binding `json:"bookings,omitempty"`
	Action    string                `json:"action"`
	Result    string                `json:"result"`
	Issue     string                `json:"issue,omitempty"`
	After     any                   `json:"after,omitempty"`
	update    *statechange.Update
}

func makeCard(kind string, data any) (Card, error) {
	raw, err := json.Marshal(data)
	return Card{Type: kind, Data: raw}, err
}

func decodeFields(data json.RawMessage, dst any) error {
	data = bytes.TrimSpace(data)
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
	raw, err := json.Marshal(struct {
		Action string         `json:"action"`
		Data   map[string]any `json:"data"`
	}{in.Action, fields})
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
	if errors.Is(err, ErrNotFound) && in.Action == "save_seller_profile" && actor.UserID > 0 {
		return replaySellerSave(ctx, tx, actor.UserID, id, in)
	}
	if err != nil {
		return ActionResult{}, err
	}
	if tradeScene(scene) {
		return ActionResult{}, ErrInvalid
	}
	var previous string
	var previousID int64
	err = tx.QueryRowContext(ctx, `SELECT id,action_request FROM conversation_messages WHERE sender_participant_id=? AND client_action_id=? AND cards->>'$[0].data.result'!='failed'`, self.ID, in.ClientActionID).Scan(&previousID, &previous)
	if err == nil {
		if request != previous {
			return ActionResult{}, ErrActionConflict
		}
		return s.actionResult(ctx, tx, id, scene, self, previousID)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ActionResult{}, err
	}
	if err := s.requireWritable(ctx, tx, id); err != nil {
		return ActionResult{}, err
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT panel_operation"); err != nil {
		return ActionResult{}, err
	}
	out, businessErr := s.applyAction(ctx, tx, id, scene, self, in)
	if businessErr != nil {
		var handled bool
		out, handled = failedAction(in.Action, businessErr)
		if !handled {
			return ActionResult{}, businessErr
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO panel_operation"); err != nil {
			return ActionResult{}, err
		}
		err = tx.QueryRowContext(ctx, `SELECT id FROM conversation_messages WHERE sender_participant_id=? AND client_action_id=? AND action_request=? AND cards->>'$[0].data.result'='failed' AND cards->>'$[0].data.issue'=?`, self.ID, in.ClientActionID, request, out.Issue).Scan(&previousID)
		if err == nil {
			return s.actionResult(ctx, tx, id, scene, self, previousID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return ActionResult{}, err
		}

	}
	if _, err := tx.ExecContext(ctx, "RELEASE panel_operation"); err != nil {
		return ActionResult{}, err
	}
	card, err := makeCard("action_result", out)
	if err != nil {
		return ActionResult{}, err
	}
	m, err := insertMessage(ctx, tx, id, self.ID, messageOrigin{actionID: in.ClientActionID, actionRequest: request}, ReplyContent{Cards: []Card{card}, StateUpdate: out.update})
	if err != nil {
		return ActionResult{}, err
	}
	reply, err := insertBrokerReply(ctx, tx, id, m.ID, ReplyContent{Text: out.feedback()})
	if err != nil {
		return ActionResult{}, err
	}
	result := ActionResult{Message: m, Reply: &reply, PinnedCards: []Card{}}
	if out.Result == "saved" {
		err = finishSellerSession(ctx, tx, id, self.UserID, result)
	} else {
		result.PinnedCards, err = s.pinnedCards(ctx, tx, scene, id, self, s.now())
	}
	if err != nil {
		return ActionResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return ActionResult{}, err
	}
	out.submitted = in.Data
	return s.explainCommitted(ctx, actor, id, result, out), businessErr
}

func (s *Service) actionResult(ctx context.Context, tx *sql.Tx, id int64, scene string, self Participant, messageID int64) (ActionResult, error) {
	m, err := scanMessage(tx.QueryRowContext(ctx, "SELECT "+messageColumns+" FROM conversation_messages WHERE conversation_id=? AND id=?", id, messageID))
	if err != nil {
		return ActionResult{}, err
	}
	reply, err := s.replyForInput(ctx, tx, id, m.ID, initialReply)
	if err != nil {
		return ActionResult{}, err
	}
	cards, err := s.pinnedCards(ctx, tx, scene, id, self, s.now())
	if err != nil {
		return ActionResult{}, err
	}
	var out actionOutcome
	if err := json.Unmarshal(m.Cards[0].Data, &out); err != nil {
		return ActionResult{}, err
	}
	return ActionResult{Message: m, Reply: reply, PinnedCards: cards}, out.failure()
}

func (s *Service) applyAction(ctx context.Context, tx *sql.Tx, id int64, scene string, self Participant, in ActionInput) (actionOutcome, error) {
	if scene == TimeListing {
		return sellerAction(ctx, tx, id, self, in)
	}
	if scene != BuyRequest {
		return actionOutcome{}, ErrInvalid
	}
	return s.buyerAction(ctx, tx, id, self, in)
}
