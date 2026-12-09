package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
	"time-trading-server/internal/sellerprofile"
)

type replyState struct {
	awaiting         string
	version          string
	selected         []selectedFile
	booking          *booking.Detail
	roomDraft        booking.RoomDraft
	roomFacts        map[string]any
	service          *Service
	at               time.Time
	viewer           Participant
	latestID         int64
	directEditAfter  int64
	cards            []Card
	snapshot         json.RawMessage
	laterBuyerFields map[string]bool
}

func (s *Service) readReplyState(ctx context.Context, tx *sql.Tx, actor Actor, id int64, at time.Time) (replyState, error) {
	state := replyState{service: s, at: at}
	self, scene, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return state, err
	}
	state.viewer = self
	if scene == Negotiation {
		d, err := s.negotiationDetail(ctx, tx, actor, id, at)
		if err != nil {
			return state, err
		}
		state.booking = &d
		state.roomDraft, err = booking.ReadRoomDraft(ctx, tx, d)
		if err != nil {
			return state, err
		}
		state.roomFacts, err = roomFacts(ctx, tx, d, state.roomDraft, "message", d.Contract.CurrentVersionNo, at)
		if err != nil {
			return state, err
		}
	}
	state.cards, err = s.pinnedCards(ctx, tx, scene, id, self, at)
	if err != nil {
		return state, err
	}
	state.version, err = turnVersion(state.cards)
	if err != nil {
		return state, err
	}
	for i := range state.cards {
		state.cards[i].Version = ""
	}
	state.latestID, state.directEditAfter, err = conversationProgress(ctx, tx, id)
	return state, err
}

func (state replyState) check(ctx context.Context, tx *sql.Tx, actor Actor, id int64) error {
	if state.booking != nil {
		var revision, latest, draftRevision int64
		err := tx.QueryRowContext(ctx, `SELECT revision,(SELECT max(id) FROM conversation_messages WHERE conversation_id=?1 AND event_version_no IS NULL),(SELECT draft_revision FROM booking_conversations WHERE conversation_id=?1) FROM bookings WHERE id=?2`, id, state.booking.ID).Scan(&revision, &latest, &draftRevision)
		if err != nil {
			return err
		}
		if revision != state.booking.Revision || latest != state.latestID || draftRevision != state.roomDraft.Revision {
			return ErrRetrySuperseded
		}
		return nil
	}
	current, err := state.service.readReplyState(ctx, tx, actor, id, state.at)
	if err != nil {
		return err
	}
	if current.latestID != state.latestID || current.directEditAfter != state.directEditAfter || current.viewer != state.viewer || len(current.cards) != len(state.cards) {
		return errReplyStateChanged
	}
	for i, card := range state.cards {
		if card.Type != current.cards[i].Type || !bytes.Equal(card.Data, current.cards[i].Data) {
			return errReplyStateChanged
		}
	}
	return nil
}

func laterBuyerFields(ctx context.Context, tx *sql.Tx, id, inputID int64) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, "SELECT action_request FROM conversation_messages WHERE conversation_id=? AND id>? AND action_request IS NOT NULL AND cards->>'$[0].data.result'!='failed' ORDER BY id", id, inputID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	fields := map[string]bool{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var request struct {
			Action string                     `json:"action"`
			Data   map[string]json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
		switch request.Action {
		case "confirm_pricing":
			fields[buyrequest.Rate] = true
			fields[buyrequest.Duration] = true
			fields[buyrequest.Total] = true
			fields["basis"] = true
		case "confirm_time":
			fields["time_windows"] = true
		case "edit_pricing", "edit_draft":
			for field := range request.Data {
				fields[field] = true
			}
		}
	}
	return fields, rows.Err()
}

type historyEntry struct {
	EventVersion *int            `json:"event_version_no,omitempty"`
	Action       json.RawMessage `json:"action_result,omitempty"`
	Cards        json.RawMessage `json:"cards,omitempty"`
	ID           int64           `json:"message_id"`
	Text         string          `json:"text,omitempty"`
	ReplyTo      *int64          `json:"reply_to_id,omitempty"`
	Update       json.RawMessage `json:"state_update,omitempty"`
}

func (entry historyEntry) message() (json.RawMessage, error) {
	content, err := json.Marshal(entry)
	if err != nil {
		return nil, err
	}
	role := "user"
	if entry.ReplyTo != nil || entry.EventVersion != nil {
		role = "assistant"
	}
	return json.Marshal(struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}{role, string(content)})
}

func editorSnapshotCard(card Card) (Card, error) {
	switch card.Type {
	case BuyRequest:
		var editor buyrequest.Editor
		if err := json.Unmarshal(card.Data, &editor); err != nil {
			return Card{}, err
		}
		editor.TimeSelection.Target = nil
		return makeCard(card.Type, editor)
	case "seller_profile":
		var view struct {
			Current struct {
				sellerprofile.ProfileFields
				Attachments []files.File `json:"attachments"`
				Tags        []string     `json:"tags"`
			} `json:"current"`
			Preview json.RawMessage `json:"preview"`
			Pending json.RawMessage `json:"pending,omitempty"`
		}
		if err := json.Unmarshal(card.Data, &view); err != nil {
			return Card{}, err
		}
		return makeCard(card.Type, view)
	default:
		return Card{}, fmt.Errorf("unexpected editor card %q", card.Type)
	}
}

func readTurnHistory(ctx context.Context, tx *sql.Tx, id, inputID int64, through *int64, includeCards bool) ([]json.RawMessage, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,text,reply_to_id,event_version_no,state_update,CASE WHEN ? AND cards!='[]' THEN cards END,
		CASE WHEN client_action_id IS NOT NULL AND state_update IS NULL THEN json_remove(cards->'$[0].data','$.after') END FROM conversation_messages
		WHERE conversation_id=? AND id<>? AND (? IS NULL OR id<=?) AND (text!='' OR state_update IS NOT NULL OR client_action_id IS NOT NULL) ORDER BY id`, includeCards, id, inputID, through, through)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var history []json.RawMessage
	for rows.Next() {
		var entry historyEntry
		var update, cards, action []byte
		if err := rows.Scan(&entry.ID, &entry.Text, &entry.ReplyTo, &entry.EventVersion, &update, &cards, &action); err != nil {
			return nil, err
		}
		entry.Cards = cards
		entry.Action = action
		if entry.Text != "" || len(cards) > 0 || len(action) > 0 {
			message, err := entry.message()
			if err != nil {
				return nil, err
			}
			history = append(history, message)
		}
		if update != nil {
			message, err := (historyEntry{ID: entry.ID, Update: update}).message()
			if err != nil {
				return nil, err
			}
			history = append(history, message)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return history, nil
}

func (s *Service) readReplyInputs(ctx context.Context, actor Actor, id, inputID int64) (replyState, []json.RawMessage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return replyState{}, nil, err
	}
	defer tx.Rollback()
	state, err := s.readReplyState(ctx, tx, actor, id, s.now())
	if err != nil {
		return state, nil, err
	}
	if state.booking != nil {
		if state.latestID != inputID {
			return state, nil, ErrRetrySuperseded
		}
		if err := s.requireWritable(ctx, tx, id); err != nil {
			return state, nil, err
		}
	}
	history, err := readTurnHistory(ctx, tx, id, inputID, nil, state.booking != nil)
	if err != nil {
		return state, nil, err
	}
	if state.booking != nil {
		return state, history, tx.Commit()
	}
	var delayedID int64
	if state.latestID > inputID {
		delayedID = inputID
		if len(state.cards) > 0 && state.cards[0].Type == BuyRequest {
			state.laterBuyerFields, err = laterBuyerFields(ctx, tx, id, inputID)
			if err != nil {
				return state, nil, err
			}
		}
	}
	cards := make([]Card, len(state.cards))
	for i, card := range state.cards {
		cards[i], err = editorSnapshotCard(card)
		if err != nil {
			return state, nil, err
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT CASE WHEN editor_version=? THEN awaiting_confirmation END FROM conversation_messages
		WHERE conversation_id=? AND id<? ORDER BY id DESC LIMIT 1),'')`, state.version, id, inputID).Scan(&state.awaiting)
	if err != nil {
		return state, nil, err
	}
	state.selected, err = readSelectedFiles(ctx, tx, id, inputID)
	if err != nil {
		return state, nil, err
	}
	state.snapshot, err = json.Marshal(struct {
		Awaiting     string         `json:"awaiting_confirmation,omitempty"`
		Selected     []selectedFile `json:"selected_files,omitempty"`
		ServerTime   time.Time      `json:"server_time"`
		BeijingDates string         `json:"beijing_dates"`
		InputID      int64          `json:"responding_to_message_id,omitempty"`
		Cards        []Card         `json:"current_state"`
	}{state.awaiting, state.selected, state.at, calendar.BeijingDateReference(state.at), delayedID, cards})
	if err != nil {
		return state, nil, err
	}
	return state, history, tx.Commit()
}
