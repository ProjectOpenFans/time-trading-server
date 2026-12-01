package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"

	"time-trading-server/internal/llm"
)

type replyState struct {
	viewer   Participant
	latestID int64
	cards    []Card
}

func readReplyState(ctx context.Context, tx *sql.Tx, actor Actor, id int64) (replyState, error) {
	var state replyState
	self, scene, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return state, err
	}
	state.viewer = self
	state.cards, err = scenes[scene].pinnedCards(ctx, tx, id, self)
	if err != nil {
		return state, err
	}
	err = tx.QueryRowContext(ctx, "SELECT coalesce(max(id),0) FROM conversation_messages WHERE conversation_id=?", id).Scan(&state.latestID)
	return state, err
}

func (state replyState) check(ctx context.Context, tx *sql.Tx, actor Actor, id int64) error {
	current, err := readReplyState(ctx, tx, actor, id)
	if err != nil {
		return err
	}
	if current.latestID != state.latestID || current.viewer != state.viewer || len(current.cards) != len(state.cards) {
		return errReplyStateChanged
	}
	for i, card := range state.cards {
		if card.Type != current.cards[i].Type || !bytes.Equal(card.Data, current.cards[i].Data) {
			return errReplyStateChanged
		}
	}
	return nil
}

func (s *Service) replyHistory(ctx context.Context, actor Actor, id, inputID int64) (replyState, []json.RawMessage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return replyState{}, nil, err
	}
	defer tx.Rollback()
	state, err := readReplyState(ctx, tx, actor, id)
	if err != nil {
		return state, nil, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+messageColumns+" FROM conversation_messages WHERE conversation_id=? AND id<>? ORDER BY id", id, inputID)
	if err != nil {
		return state, nil, err
	}
	defer rows.Close()
	var history []json.RawMessage
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return state, nil, err
		}
		role := "user"
		if m.ReplyToID != nil {
			role = "assistant"
		}
		content, err := json.Marshal(struct {
			ID      int64  `json:"message_id"`
			Text    string `json:"text,omitempty"`
			Cards   []Card `json:"cards,omitempty"`
			ReplyTo *int64 `json:"reply_to_id,omitempty"`
		}{m.ID, m.Text, m.Cards, m.ReplyToID})
		if err != nil {
			return state, nil, err
		}
		wire, err := json.Marshal(struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}{role, string(content)})
		if err != nil {
			return state, nil, err
		}
		history = append(history, wire)
	}
	if err := rows.Err(); err != nil {
		return state, nil, err
	}
	business, err := json.Marshal(struct {
		InputID int64  `json:"responding_to_message_id"`
		Cards   []Card `json:"current_state"`
	}{inputID, state.cards})
	if err != nil {
		return state, nil, err
	}
	history = append(history, llm.NewUserMessage(string(business)))
	return state, history, tx.Commit()
}
