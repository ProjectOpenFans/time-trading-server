package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/statechange"
)

const messageColumns = "id, sender_participant_id, coalesce(client_message_id, ''), coalesce(client_action_id, ''), text, cards, reply_to_id, created_at, draft_context"
const visibleMessage = "(client_message_id IS NOT NULL OR client_action_id IS NOT NULL OR reply_to_id IS NOT NULL)"

func scanMessage(row scanner) (Message, error) {
	var m Message
	var cards, draft []byte
	var created int64
	if err := row.Scan(&m.ID, &m.SenderParticipantID, &m.ClientMessageID, &m.ClientActionID, &m.Text, &cards, &m.ReplyToID, &created, &draft); err != nil {
		return Message{}, err
	}
	if draft != nil {
		if err := json.Unmarshal(draft, &m.draft); err != nil {
			return Message{}, err
		}
	}
	m.CreatedAt = time.UnixMicro(created).UTC()
	if err := json.Unmarshal(cards, &m.Cards); err != nil {
		return Message{}, err
	}
	return m, nil
}

type MessageFilter struct {
	BeforeID int64
	AfterID  *int64
	Limit    int
}

func readMessages(ctx context.Context, tx *sql.Tx, id int64, f MessageFilter) (MessagePage, error) {
	query := "SELECT " + messageColumns + " FROM conversation_messages WHERE conversation_id = ? AND " + visibleMessage
	args := []any{id}
	if f.BeforeID > 0 {
		query += " AND id < ?"
		args = append(args, f.BeforeID)
	}
	if f.AfterID != nil {
		query += " AND id > ? ORDER BY id ASC"
		args = append(args, f.AfterID)
	} else {
		query += " ORDER BY id DESC"
	}
	rows, err := tx.QueryContext(ctx, query+" LIMIT ?", append(args, f.Limit+1)...)
	if err != nil {
		return MessagePage{}, err
	}
	defer rows.Close()
	page := MessagePage{Items: []Message{}}
	for rows.Next() {
		if len(page.Items) == f.Limit {
			page.HasMore = true
			break
		}
		m, err := scanMessage(rows)
		if err != nil {
			return MessagePage{}, err
		}
		page.Items = append(page.Items, m)
	}
	if f.AfterID == nil {
		slices.Reverse(page.Items)
	}
	return page, rows.Err()
}

func (s *Service) Messages(ctx context.Context, actor Actor, id int64, f MessageFilter) (MessagePage, error) {
	if f.BeforeID < 0 || (f.AfterID != nil && (*f.AfterID < 0 || f.BeforeID > 0)) || f.Limit < 1 || f.Limit > MaxLimit {
		return MessagePage{}, ErrInvalid
	}
	at := s.now()
	if err := booking.ProcessDeadlines(ctx, s.db, at); err != nil {
		return MessagePage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return MessagePage{}, err
	}
	defer tx.Rollback()
	_, scene, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return MessagePage{}, err
	}
	page, err := readMessages(ctx, tx, id, f)
	if err != nil {
		return MessagePage{}, err
	}
	if tradeScene(scene) {
		room, err := s.readRoom(ctx, tx, id, at)
		if err != nil {
			return MessagePage{}, err
		}
		page.Room = &room
	}
	return commit(tx, page)
}

func lockConversation(ctx context.Context, tx *sql.Tx, id int64) error {
	_, err := tx.ExecContext(ctx, "UPDATE conversations SET last_activity_at = last_activity_at WHERE id = ?", id)
	return err
}

type messageOrigin struct {
	draft                              string
	messageID, actionID, actionRequest string
	replyTo                            *int64
}

func insertMessage(ctx context.Context, tx *sql.Tx, id, sender int64, origin messageOrigin, content ReplyContent) (Message, error) {
	if content.Cards == nil {
		content.Cards = []Card{}
	}
	if strings.TrimSpace(content.Text) == "" && len(content.Cards) == 0 {
		return Message{}, ErrInvalid
	}
	for _, card := range content.Cards {
		data := bytes.TrimSpace(card.Data)
		if strings.TrimSpace(card.Type) == "" || len(data) == 0 || data[0] != '{' || !json.Valid(data) {
			return Message{}, ErrInvalid
		}
	}
	cards, err := json.Marshal(content.Cards)
	if err != nil {
		return Message{}, err
	}
	actor := statechange.User
	if origin.replyTo != nil {
		actor = statechange.Agent
	}
	update, err := content.StateUpdate.Encode(actor)
	if err != nil {
		return Message{}, err
	}
	now := time.Now().UnixMicro()
	row := tx.QueryRowContext(ctx, `INSERT INTO conversation_messages
		(conversation_id, sender_participant_id, client_message_id, client_action_id, action_request, text, cards, state_update, reply_to_id, created_at, draft_context)
		VALUES (?, ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), ?, ?, ?, ?, ?, nullif(?, '')) RETURNING `+messageColumns, id, sender, origin.messageID, origin.actionID, origin.actionRequest, content.Text, string(cards), update, origin.replyTo, now, origin.draft)
	m, err := scanMessage(row)
	if err != nil {
		return Message{}, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE conversations SET last_activity_at = max(last_activity_at, ?) WHERE id = ?", now, id)
	return m, err
}

type savedMessage struct {
	message Message
	scene   string
	created bool
}

func (s *Service) saveUserMessage(ctx context.Context, actor Actor, id int64, input SendInput) (savedMessage, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return savedMessage{}, err
	}
	defer tx.Rollback()
	if err := lockConversation(ctx, tx, id); err != nil {
		return savedMessage{}, err
	}
	self, sceneID, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return savedMessage{}, err
	}
	draft, err := input.DraftContext.canonical()
	if err != nil {
		return savedMessage{}, err
	}
	if input.DraftContext != nil && sceneID != Negotiation {
		return savedMessage{}, ErrInvalid
	}
	m, err := scanMessage(tx.QueryRowContext(ctx, "SELECT "+messageColumns+" FROM conversation_messages WHERE sender_participant_id = ? AND client_message_id = ?", self.ID, input.ClientMessageID))
	created := errors.Is(err, sql.ErrNoRows)
	if created {
		if err := s.requireWritable(ctx, tx, id); err != nil {
			return savedMessage{}, err
		}
		if input.DraftContext != nil {
			d, err := s.negotiationDetail(ctx, tx, actor, id, s.now())
			if err != nil {
				return savedMessage{}, err
			}
			terms, err := input.DraftContext.terms(d)
			if err != nil {
				return savedMessage{}, err
			}
			if err = terms.ResolveFiles(ctx, tx, actor.UserID, d.ID); err != nil {
				return savedMessage{}, err
			}
		}
		m, err = insertMessage(ctx, tx, id, self.ID, messageOrigin{messageID: input.ClientMessageID, draft: draft}, ReplyContent{Text: input.Text})
	}
	if err != nil {
		return savedMessage{}, err
	}
	previous, err := m.draft.canonical()
	if err != nil {
		return savedMessage{}, err
	}
	if m.Text != input.Text || previous != draft {
		return savedMessage{}, ErrMessageConflict
	}
	return commit(tx, savedMessage{message: m, scene: sceneID, created: created})
}

type replyMode int

const (
	initialReply replyMode = iota
	retryReply
)

func (s *Service) replyForInput(ctx context.Context, tx *sql.Tx, id, messageID int64, mode replyMode) (*Message, error) {
	m, err := scanMessage(tx.QueryRowContext(ctx, "SELECT "+messageColumns+" FROM conversation_messages WHERE conversation_id = ? AND reply_to_id = ?", id, messageID))
	if errors.Is(err, sql.ErrNoRows) {
		if mode == retryReply {
			if err := s.requireWritable(ctx, tx, id); err != nil {
				return nil, err
			}
			return nil, checkRetryCurrent(ctx, tx, id, messageID)
		}
		return nil, nil
	}
	return &m, err
}

func (s *Service) Send(ctx context.Context, actor Actor, id int64, input SendInput) (SendResult, error) {
	if strings.TrimSpace(input.ClientMessageID) == "" || strings.TrimSpace(input.Text) == "" {
		return SendResult{}, ErrInvalid
	}
	saved, err := s.saveUserMessage(ctx, actor, id, input)
	if err != nil {
		return SendResult{}, err
	}
	if saved.created {
		s.prepareAndReply(ctx, actor, id, saved.scene, saved.message, initialReply)
	}
	return s.sendResult(ctx, actor, id, saved.message, initialReply)
}

var errReplyStateChanged = errors.New("conversation changed while preparing reply")
var ErrRetrySuperseded = errors.New("conversation has progressed since this message")

func conversationProgress(ctx context.Context, tx *sql.Tx, id int64) (latestMessageID, directEditAfter int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT coalesce(max(id),0),
		coalesce((SELECT direct_edit_after_message_id FROM buy_request_conversations WHERE conversation_id=?1),0)
		FROM conversation_messages WHERE conversation_id=?1`, id).Scan(&latestMessageID, &directEditAfter)
	return
}

func checkRetryCurrent(ctx context.Context, tx *sql.Tx, id, messageID int64) error {
	latest, editedAfter, err := conversationProgress(ctx, tx, id)
	if err != nil {
		return err
	}
	if latest > messageID || editedAfter >= messageID {
		return ErrRetrySuperseded
	}
	var stale bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_messages m
  JOIN booking_conversations link ON link.conversation_id=m.conversation_id JOIN bookings b ON b.id=link.booking_id
  WHERE m.id=? AND m.draft_context IS NOT NULL AND (b.state!='negotiating' OR
  json_extract(m.draft_context,'$.base_version_no')!=(SELECT max(version_no) FROM booking_contract_versions WHERE booking_id=b.id)))`, messageID).Scan(&stale)
	if err != nil {
		return err
	}
	if stale {
		return ErrRetrySuperseded
	}
	return nil
}

func (s *Service) prepareAndReply(ctx context.Context, actor Actor, id int64, scene string, m Message, mode replyMode) {
	if s.PrepareReply == nil || scene == Discussion {
		return
	}
	for range 3 {
		apply, err := s.PrepareReply(ctx, scene, actor, id, m)
		if err == nil && apply != nil {
			_, err = s.reply(ctx, id, m.ID, apply, mode)
		}
		if errors.Is(err, errReplyStateChanged) {
			continue
		}
		if err != nil && !errors.Is(err, ErrRetrySuperseded) && !errors.Is(err, ErrReadOnly) {
			log.Printf("conversation %d reply to message %d: %v", id, m.ID, err)
		}
		return
	}
}

func (s *Service) Retry(ctx context.Context, actor Actor, id, messageID int64) (SendResult, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SendResult{}, err
	}
	defer tx.Rollback()
	self, scene, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return SendResult{}, err
	}
	if scene == Discussion {
		return SendResult{}, ErrInvalid
	}
	m, err := scanMessage(tx.QueryRowContext(ctx, "SELECT "+messageColumns+" FROM conversation_messages WHERE conversation_id=? AND sender_participant_id=? AND id=? AND client_message_id IS NOT NULL", id, self.ID, messageID))
	if errors.Is(err, sql.ErrNoRows) {
		return SendResult{}, ErrNotFound
	}
	if err != nil {
		return SendResult{}, err
	}
	reply, err := s.replyForInput(ctx, tx, id, m.ID, retryReply)
	if err != nil {
		return SendResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SendResult{}, err
	}
	if reply == nil {
		s.prepareAndReply(ctx, actor, id, scene, m, retryReply)
	}
	return s.sendResult(ctx, actor, id, m, retryReply)
}

func (s *Service) sendResult(ctx context.Context, actor Actor, id int64, m Message, mode replyMode) (SendResult, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SendResult{}, err
	}
	defer tx.Rollback()
	self, sceneID, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return SendResult{}, err
	}
	reply, err := s.replyForInput(ctx, tx, id, m.ID, mode)
	if err != nil {
		return SendResult{}, err
	}
	cards, err := s.pinnedCards(ctx, tx, sceneID, id, self, time.Now())
	if err != nil {
		return SendResult{}, err
	}
	return commit(tx, SendResult{Message: m, Reply: reply, PinnedCards: cards})
}

func (s *Service) Reply(ctx context.Context, id, messageID int64, apply ApplyReply) (Message, error) {
	return s.reply(ctx, id, messageID, apply, initialReply)
}

func (s *Service) reply(ctx context.Context, id, messageID int64, apply ApplyReply, mode replyMode) (Message, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Message{}, err
	}
	defer tx.Rollback()
	if err := lockConversation(ctx, tx, id); err != nil {
		return Message{}, err
	}
	var brokerID int64
	err = tx.QueryRowContext(ctx, `SELECT p.id FROM conversation_participants p JOIN conversation_messages m ON m.conversation_id = p.conversation_id
		WHERE p.conversation_id = ? AND p.kind = 'broker' AND m.id = ? AND m.client_message_id IS NOT NULL`, id, messageID).Scan(&brokerID)
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	if err != nil {
		return Message{}, err
	}
	existing, err := s.replyForInput(ctx, tx, id, messageID, mode)
	if err != nil {
		return Message{}, err
	}
	if existing != nil {
		return commit(tx, *existing)
	}
	if err := s.requireWritable(ctx, tx, id); err != nil {
		return Message{}, err
	}
	if apply == nil {
		return Message{}, ErrInvalid
	}
	content, err := apply(ctx, tx)
	if err != nil {
		return Message{}, err
	}
	m, err := insertMessage(ctx, tx, id, brokerID, messageOrigin{replyTo: &messageID}, content)
	if err != nil {
		return Message{}, err
	}
	return commit(tx, m)
}
