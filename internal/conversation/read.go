package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
)

type Cursor struct{ Activity, ID int64 }
type ListFilter struct {
	Scene string
	Limit int
	After *Cursor
}
type ListPage struct {
	Items []Summary
	Next  *Cursor
}

type scanner interface{ Scan(...any) error }

const roomJoins = ` FROM conversations c CROSS JOIN (SELECT ? AS now_us) clock
 LEFT JOIN booking_conversations link ON link.conversation_id=c.id
 LEFT JOIN bookings b ON b.id=link.booking_id
 LEFT JOIN booking_contract_versions v ON v.booking_id=b.id AND v.version_no=b.final_version_no `
const readOnly = `CASE c.scene
 WHEN 'booking_negotiation' THEN b.state NOT IN ('negotiating','awaiting_payment') OR b.next_deadline_at<=clock.now_us
 WHEN 'discussion' THEN coalesce(b.ended_at,b.next_deadline_at)+86400000000<=clock.now_us
 WHEN 'buy_request' THEN NOT EXISTS (SELECT 1 FROM buy_request_conversations link JOIN buy_requests r ON r.id=link.buy_request_id
 WHERE link.conversation_id=c.id AND NOT EXISTS (SELECT 1 FROM buy_request_publications p WHERE p.buy_request_id=r.id))
 ELSE 0 END`
const roomColumns = readOnly + `,b.id,b.revision,
 CASE WHEN b.state='paid' THEN CASE WHEN clock.now_us<v.start_at*1000000 THEN 'scheduled' WHEN clock.now_us<v.end_at*1000000 THEN 'in_progress' ELSE 'awaiting_release' END ELSE b.state END,
 CASE WHEN c.scene='discussion' THEN b.ended_at+86400000000 END`
const unreadColumn = `CASE WHEN c.scene='discussion' THEN
 (SELECT count(*) FROM conversation_messages m WHERE m.conversation_id=c.id AND m.sender_participant_id!=p.id AND m.client_message_id IS NOT NULL AND m.id>coalesce(p.last_read_message_id,0)) END`

func tradeScene(scene string) bool { return scene == Negotiation || scene == Discussion }

const activeSession = "(c.scene <> 'time_listing' OR c.last_activity_at > ?)"

const summaryColumns = `c.id, c.scene, c.title, c.created_at, c.last_activity_at,
	coalesce((SELECT target.avatar FROM buy_request_conversations link
		JOIN buy_requests r ON r.id = link.buy_request_id
		JOIN profiles target ON target.user_id = r.target_user_id
		WHERE c.scene = 'buy_request' AND link.conversation_id = c.id), ''),
	(SELECT m.text FROM conversation_messages m
		WHERE c.scene IN ('buy_request', 'time_listing') AND m.conversation_id = c.id AND m.client_message_id IS NOT NULL
		ORDER BY m.id LIMIT 1),
	coalesce((SELECT CASE WHEN m.text = '' THEN '[卡片]' ELSE substr(m.text, 1, 80) END FROM conversation_messages m
		WHERE m.conversation_id = c.id AND ` + visibleMessage + ` ORDER BY m.id DESC LIMIT 1), ''), ` + roomColumns + "," + unreadColumn

func firstMessageTitle(text string) string {
	const maxChars = 24
	text = strings.TrimSpace(text)
	count := 0
	for offset := range text {
		if count == maxChars {
			return text[:offset] + "…"
		}
		count++
	}
	return text
}

func scanSummary(row scanner) (Summary, error) {
	var s Summary
	var created, activity int64
	var firstMessage sql.NullString
	var f roomFields
	err := row.Scan(&s.ID, &s.Scene, &s.Title, &created, &activity,
		&s.TargetAvatar, &firstMessage, &s.LastMessagePreview, &f.closed, &f.id, &f.revision, &f.status, &f.closes, &s.UnreadCount)
	if err != nil {
		return Summary{}, err
	}
	s.RoomState = f.state()
	if firstMessage.Valid {
		s.Title = firstMessageTitle(firstMessage.String)
	}
	s.CreatedAt = time.UnixMicro(created).UTC()
	s.LastActivityAt = time.UnixMicro(activity).UTC()
	return s, nil
}

func (s *Service) requireWritable(ctx context.Context, tx *sql.Tx, id int64) error {
	var closed bool
	now := s.now()
	err := tx.QueryRowContext(ctx, "SELECT "+readOnly+roomJoins+" WHERE c.id=? AND "+activeSession, now.UnixMicro(), id, sellerSessionCutoff(now)).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if closed {
		return ErrReadOnly
	}
	return err
}

func (s *Service) List(ctx context.Context, actor Actor, f ListFilter) (ListPage, error) {
	if f.Limit < 1 || f.Limit > MaxLimit || f.After != nil && f.After.ID <= 0 {
		return ListPage{}, ErrInvalid
	}
	if tradeScene(f.Scene) && actor.UserID == 0 {
		return ListPage{}, auth.ErrUnauthorized
	}
	now := s.now()
	if err := booking.ProcessDeadlines(ctx, s.db, now); err != nil {
		return ListPage{}, err
	}
	query := "SELECT " + summaryColumns + roomJoins + ` JOIN conversation_participants p ON p.conversation_id = c.id WHERE c.scene <> 'time_listing' AND ` + memberMatch
	args := []any{now.UnixMicro(), actor.UserID, actor.guestHashes()}
	if f.Scene != "" {
		if _, ok := scenes[f.Scene]; !ok {
			return ListPage{}, ErrInvalid
		}
		query += " AND c.scene = ?"
		args = append(args, f.Scene)
	}
	if f.After != nil {
		query += " AND (c.last_activity_at, c.id) < (?, ?)"
		args = append(args, f.After.Activity, f.After.ID)
	}
	query += " ORDER BY c.last_activity_at DESC, c.id DESC LIMIT ?"
	rows, err := s.db.QueryContext(ctx, query, append(args, f.Limit+1)...)
	if err != nil {
		return ListPage{}, err
	}
	defer rows.Close()
	page := ListPage{Items: []Summary{}}
	for rows.Next() {
		if len(page.Items) == f.Limit {
			last := page.Items[f.Limit-1]
			page.Next = &Cursor{Activity: last.LastActivityAt.UnixMicro(), ID: last.ID}
			break
		}
		item, err := scanSummary(rows)
		if err != nil {
			return ListPage{}, err
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

func viewer(ctx context.Context, tx *sql.Tx, actor Actor, id int64) (Participant, string, error) {
	var p Participant
	var sceneID string
	err := tx.QueryRowContext(ctx, `SELECT p.id, p.kind, coalesce(p.user_id, 0), coalesce(p.guest_hash, ''), c.scene
		FROM conversation_participants p JOIN conversations c ON c.id = p.conversation_id
		WHERE c.id = ? AND `+activeSession+" AND "+memberMatch, id, sellerSessionCutoff(time.Now()), actor.UserID, actor.guestHashes()).Scan(&p.ID, &p.Kind, &p.UserID, &p.guestHash, &sceneID)
	if errors.Is(err, sql.ErrNoRows) {
		if actor.UserID == 0 {
			var trade bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM booking_conversations WHERE conversation_id=?)", id).Scan(&trade); err != nil {
				return Participant{}, "", err
			}
			if trade {
				return Participant{}, "", auth.ErrUnauthorized
			}
		}
		return Participant{}, "", ErrNotFound
	}
	return p, sceneID, err
}

func participants(ctx context.Context, tx *sql.Tx, id int64) ([]Participant, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, kind, coalesce(user_id, 0) FROM conversation_participants WHERE conversation_id = ? ORDER BY position", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var people []Participant
	for rows.Next() {
		var p Participant
		if err := rows.Scan(&p.ID, &p.Kind, &p.UserID); err != nil {
			return nil, err
		}
		people = append(people, p)
	}
	return people, rows.Err()
}

func (s *Service) readDetail(ctx context.Context, tx *sql.Tx, actor Actor, id int64, at time.Time) (Detail, error) {
	self, sceneID, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return Detail{}, err
	}
	d := Detail{SelfParticipantID: self.ID}
	d.Conversation, err = scanSummary(tx.QueryRowContext(ctx, "SELECT "+summaryColumns+roomJoins+" JOIN conversation_participants p ON p.conversation_id=c.id WHERE c.id=? AND p.id=?", at.UnixMicro(), id, self.ID))
	if err != nil {
		return Detail{}, err
	}
	if sceneID == Discussion {
		d.ReadPosition = &ReadPosition{}
		if err := tx.QueryRowContext(ctx, "SELECT last_read_message_id FROM conversation_participants WHERE id=?", self.ID).Scan(&d.SelfLastReadMessageID); err != nil {
			return Detail{}, err
		}
	}
	d.Participants, err = participants(ctx, tx, id)
	if err != nil {
		return Detail{}, err
	}
	d.PinnedCards, err = s.pinnedCards(ctx, tx, sceneID, id, self, at)
	if err != nil {
		return Detail{}, err
	}
	d.Messages, err = readMessages(ctx, tx, id, MessageFilter{Limit: DefaultLimit})
	return d, err
}

func (s *Service) Get(ctx context.Context, actor Actor, id int64) (Detail, error) {
	at := s.now()
	if err := booking.ProcessDeadlines(ctx, s.db, at); err != nil {
		return Detail{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Detail{}, err
	}
	defer tx.Rollback()
	d, err := s.readDetail(ctx, tx, actor, id, at)
	if err != nil {
		return Detail{}, err
	}
	if err := tx.Commit(); err != nil {
		return Detail{}, err
	}
	return d, nil
}

func (s *Service) ExistingIDs(ctx context.Context, ids []int64) (map[int64]bool, error) {
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM conversations WHERE id IN (SELECT value FROM json_each(?))", string(raw))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	existing := make(map[int64]bool, len(ids))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		existing[id] = true
	}
	return existing, rows.Err()
}
