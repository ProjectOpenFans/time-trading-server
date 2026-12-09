package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/statechange"
)

const messageColumns = "id, sender_participant_id, coalesce(client_message_id, ''), coalesce(client_action_id, ''), text, cards, reply_to_id, created_at, draft_context, coalesce(editor_version, '')"

func scanMessage(row scanner) (Message, error) {
	var m Message
	var cards, draft []byte
	var created int64
	if err := row.Scan(&m.ID, &m.SenderParticipantID, &m.ClientMessageID, &m.ClientActionID, &m.Text, &cards, &m.ReplyToID, &created, &draft, &m.editorVersion); err != nil {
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
	query := "SELECT " + messageColumns + " FROM conversation_messages WHERE conversation_id = ?"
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
	version, draft                     string
	messageID, actionID, actionRequest string
	replyTo                            *int64
	eventVersion                       *int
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
		(conversation_id, sender_participant_id, client_message_id, client_action_id, action_request, text, cards, state_update, reply_to_id, created_at, draft_context, editor_version, awaiting_confirmation,event_version_no)
		VALUES (?, ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), ?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), nullif(?, ''), ?) RETURNING `+messageColumns, id, sender, origin.messageID, origin.actionID, origin.actionRequest, content.Text, string(cards), update, origin.replyTo, now, origin.draft, origin.version, content.awaiting, origin.eventVersion)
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
		var version string
		if sceneID == Negotiation {
			d, err := s.negotiationDetail(ctx, tx, actor, id, s.now())
			if err != nil {
				return savedMessage{}, err
			}
			stored, err := booking.ReadRoomDraft(ctx, tx, d)
			if err != nil {
				return savedMessage{}, err
			}
			if input.DraftContext != nil {
				terms, err := input.DraftContext.terms(d)
				if err != nil {
					return savedMessage{}, err
				}
				base := d.Contract.Versions[len(d.Contract.Versions)-1].Terms
				changes, err := booking.DraftDifference(base.VersionInput, terms.VersionInput)
				if err != nil {
					return savedMessage{}, err
				}
				if stored.Stale || stored.Revision > 0 && !reflect.DeepEqual(stored.Changes, changes) {
					return savedMessage{}, booking.ErrDraftConflict
				}
				stored, err = s.bookings.WriteRoomDraft(ctx, tx, d, booking.DraftEdit{ExpectedRevision: &stored.Revision, BaseVersionNo: input.DraftContext.BaseVersionNo, Changes: changes}, s.now())
				if err != nil {
					return savedMessage{}, err
				}
			}
			version = fmt.Sprintf("%d/%d", d.Revision, stored.Revision)
		}
		var cards []Card
		cards, err = editorSelection(ctx, tx, sceneID, self, id, input.FileIDs)
		if err != nil {
			return savedMessage{}, err
		}
		if sceneID == BuyRequest || sceneID == TimeListing {
			panel, err := s.pinnedCards(ctx, tx, sceneID, id, self, s.now())
			if err != nil {
				return savedMessage{}, err
			}
			version, err = turnVersion(panel)
			if err != nil {
				return savedMessage{}, err
			}
		}
		m, err = insertMessage(ctx, tx, id, self.ID, messageOrigin{messageID: input.ClientMessageID, draft: draft, version: version}, ReplyContent{Text: input.Text, Cards: cards})
		if err != nil {
			return savedMessage{}, err
		}
	}
	if err != nil {
		return savedMessage{}, err
	}
	previous, err := m.draft.canonical()
	if err != nil {
		return savedMessage{}, err
	}
	if m.Text != input.Text || previous != draft || !slices.Equal(input.FileIDs, m.selectedIDs()) {
		return savedMessage{}, ErrMessageConflict
	}
	return commit(tx, savedMessage{message: m, scene: sceneID, created: created})
}

type replyMode int

const (
	initialReply replyMode = iota
	retryReply
	explicitReply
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
	if errors.Is(err, ErrNotFound) && actor.UserID > 0 {
		r, err := sellerReceipt(ctx, s.db, actor.UserID, id)
		if err != nil {
			return SendResult{}, err
		}
		if r.Message.ClientMessageID != input.ClientMessageID {
			return SendResult{}, ErrNotFound
		}
		if r.Message.Text != input.Text || input.DraftContext != nil || !slices.Equal(r.Message.selectedIDs(), input.FileIDs) {
			return SendResult{}, ErrMessageConflict
		}
		return r, nil
	}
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
		FROM conversation_messages WHERE conversation_id=?1 AND event_version_no IS NULL`, id).Scan(&latestMessageID, &directEditAfter)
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
  WHERE m.id=? AND m.editor_version IS NOT NULL AND m.editor_version!=printf('%d/%d',b.revision,link.draft_revision))`, messageID).Scan(&stale)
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
	if errors.Is(err, ErrNotFound) {
		return replaySellerReply(ctx, tx, actor, id, messageID)
	}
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
	if errors.Is(err, ErrNotFound) {
		return replaySellerReply(ctx, tx, actor, id, m.ID)
	}
	if err != nil {
		return SendResult{}, err
	}
	reply, err := s.replyForInput(ctx, tx, id, m.ID, mode)
	if err != nil {
		return SendResult{}, err
	}
	cards, err := s.pinnedCards(ctx, tx, sceneID, id, self, s.now())
	if err != nil {
		return SendResult{}, err
	}
	result := SendResult{Message: m, Reply: reply, PinnedCards: cards}
	if reply == nil && (sceneID == BuyRequest || sceneID == TimeListing || sceneID == Negotiation) {
		result.Feedback = "消息已收到，经纪人暂时未能回复。可以重试这条消息。"
		if sceneID == Negotiation {
			err := checkRetryCurrent(ctx, tx, id, m.ID)
			if errors.Is(err, ErrRetrySuperseded) {
				result.Feedback = "合同或草稿已有更新，请核对最新内容再发一条消息。"
			} else if err != nil {
				return SendResult{}, err
			}
		}
	}
	return commit(tx, result)
}

func (s *Service) Reply(ctx context.Context, id, messageID int64, apply ApplyReply) (Message, error) {
	return s.reply(ctx, id, messageID, apply, explicitReply)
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
		if !errors.Is(err, ErrReadOnly) || mode != initialReply {
			return Message{}, err
		}
		_, scene, lookupErr := sourceParticipant(ctx, tx, id, messageID)
		if lookupErr != nil {
			return Message{}, lookupErr
		}
		if scene != BuyRequest {
			return Message{}, err
		}
		m, err := insertMessage(ctx, tx, id, brokerID, messageOrigin{replyTo: &messageID}, ReplyContent{Text: "这张买单已发出，沿用发出时的内容。"})
		if err != nil {
			return Message{}, err
		}
		return commit(tx, m)
	}
	if apply == nil {
		return Message{}, ErrInvalid
	}
	content, err := apply(ctx, tx)
	if err != nil {
		return Message{}, err
	}
	origin := messageOrigin{replyTo: &messageID}
	if content.awaiting != "" && content.outcome == nil {
		self, scene, readErr := sourceParticipant(ctx, tx, id, messageID)
		if readErr != nil {
			return Message{}, readErr
		}
		cards, readErr := s.pinnedCards(ctx, tx, scene, id, self, s.now())
		if readErr != nil {
			return Message{}, readErr
		}
		origin.version, err = turnVersion(cards)
		if err != nil {
			return Message{}, err
		}
	} else {
		content.awaiting = ""
	}
	m, err := insertMessage(ctx, tx, id, brokerID, origin, content)
	if err != nil {
		return Message{}, err
	}
	if content.outcome == nil {
		return commit(tx, m)
	}
	input, err := scanMessage(tx.QueryRowContext(ctx, "SELECT "+messageColumns+" FROM conversation_messages WHERE conversation_id=? AND id=?", id, messageID))
	if err != nil {
		return Message{}, err
	}
	self, scene, err := sourceParticipant(ctx, tx, id, messageID)
	if err != nil {
		return Message{}, err
	}
	result := SendResult{Message: input, Reply: &m, PinnedCards: []Card{}}
	if content.outcome.Result == "saved" {
		err = finishSellerSession(ctx, tx, id, self.UserID, result)
	} else {
		result.PinnedCards, err = s.pinnedCards(ctx, tx, scene, id, self, s.now())
	}
	if err != nil {
		return Message{}, err
	}
	if err := tx.Commit(); err != nil {
		return Message{}, err
	}
	result = s.explainCommitted(ctx, Actor{UserID: self.UserID}, id, result, *content.outcome)
	return *result.Reply, nil
}

func sourceParticipant(ctx context.Context, tx *sql.Tx, id, messageID int64) (Participant, string, error) {
	var self Participant
	var scene string
	err := tx.QueryRowContext(ctx, `SELECT p.id,coalesce(p.user_id,0),coalesce(p.guest_hash,''),c.scene FROM conversation_messages m JOIN conversation_participants p ON p.id=m.sender_participant_id
	JOIN conversations c ON c.id=m.conversation_id WHERE m.id=? AND c.id=?`, messageID, id).Scan(&self.ID, &self.UserID, &self.guestHash, &scene)
	return self, scene, err
}
