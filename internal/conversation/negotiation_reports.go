package conversation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"time-trading-server/internal/booking"
)

type roomReport struct {
	room, booking, owner int64
	throughMessage       int64
	version, attempt     int
}

func roomVersionCard(bookingID int64, version int, event string, by booking.Role, terms booking.ContractTerms) (Card, error) {
	return makeCard("contract_version", map[string]any{"version_no": version, "event": event, "booking_id": bookingID, "proposed_by": by, "terms": roomTerms(terms)})
}

func (s *Service) claimRoomReport(ctx context.Context, now time.Time) (roomReport, error) {
	var job roomReport
	err := s.db.QueryRowContext(ctx, `SELECT j.conversation_id,j.booking_id,j.version_no,p.user_id,j.through_message_id
 FROM booking_room_reports j JOIN conversation_participants p ON p.conversation_id=j.conversation_id AND p.kind='user'
 WHERE j.ready_at<=? AND NOT EXISTS(SELECT 1 FROM booking_room_reports old WHERE old.conversation_id=j.conversation_id AND old.version_no<j.version_no)
 ORDER BY j.ready_at,j.booking_id,j.version_no,j.conversation_id LIMIT 1`, now.Unix()).Scan(&job.room, &job.booking, &job.version, &job.owner, &job.throughMessage)
	if errors.Is(err, sql.ErrNoRows) {
		return roomReport{}, nil
	}
	if err != nil {
		return roomReport{}, err
	}
	err = s.db.QueryRowContext(ctx, "UPDATE booking_room_reports SET attempts=attempts+1,ready_at=? WHERE conversation_id=? AND version_no=? AND ready_at<=? RETURNING attempts", now.Add(3*time.Minute).Unix(), job.room, job.version, now.Unix()).Scan(&job.attempt)
	if errors.Is(err, sql.ErrNoRows) {
		return roomReport{}, nil
	}
	return job, err
}

func (s *Service) reportContent(ctx context.Context, job roomReport) (ReplyContent, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ReplyContent{}, err
	}
	defer tx.Rollback()
	b, err := s.bookings.ReadDetail(ctx, tx, job.owner, job.booking, s.now())
	if err != nil {
		return ReplyContent{}, err
	}
	version := b.Contract.Versions[job.version-1]
	event := "new_version"
	if job.version == 1 {
		event = "first_version"
	} else if version.ProposedBy == b.Role {
		event = "sent_version"
	}
	card, err := roomVersionCard(job.booking, job.version, event, version.ProposedBy, version.Terms)
	if err != nil {
		return ReplyContent{}, err
	}
	content := ReplyContent{Cards: []Card{card}}
	if event == "sent_version" {
		content.Text = fmt.Sprintf("你发出了第 %d 版，发出时已签署这一版。", job.version)
		return content, tx.Commit()
	}
	facts, err := roomFacts(ctx, tx, b, booking.RoomDraft{}, event, job.version, version.CreatedAt)
	if err != nil {
		return content, err
	}
	history, err := readTurnHistory(ctx, tx, job.room, 0, &job.throughMessage, true)
	if err != nil {
		return content, err
	}
	if err = tx.Commit(); err != nil {
		return content, err
	}
	out, err := runRoomTurn(ctx, s.roomAgent, job.owner, history, facts, "请解读这一版合同。")
	content.Text = out.Reply
	return content, err
}

func (s *Service) ProcessRoomReport(ctx context.Context) (bool, error) {
	if s.roomAgent == nil {
		return false, nil
	}
	job, err := s.claimRoomReport(ctx, s.now())
	if err != nil || job.room == 0 {
		return false, err
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Minute)
	content, err := s.reportContent(call, job)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		_, retryErr := s.db.ExecContext(ctx, "UPDATE booking_room_reports SET ready_at=? WHERE conversation_id=? AND version_no=? AND attempts=?", s.now().Add(time.Duration(min(job.attempt, 10))*5*time.Second).Unix(), job.room, job.version, job.attempt)
		return true, errors.Join(err, retryErr)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return true, err
	}
	defer tx.Rollback()
	removed, err := tx.ExecContext(ctx, "DELETE FROM booking_room_reports WHERE conversation_id=? AND version_no=? AND attempts=?", job.room, job.version, job.attempt)
	if err != nil {
		return true, err
	}
	n, err := removed.RowsAffected()
	if err != nil || n == 0 {
		return true, err
	}
	var broker int64
	if err = tx.QueryRowContext(ctx, "SELECT id FROM conversation_participants WHERE conversation_id=? AND kind='broker'", job.room).Scan(&broker); err != nil {
		return true, err
	}
	if _, err = insertMessage(ctx, tx, job.room, broker, messageOrigin{eventVersion: &job.version}, content); err != nil {
		return true, err
	}
	return true, tx.Commit()
}

func (s *Service) RunRoomReports(ctx context.Context) {
	if s.roomAgent == nil {
		return
	}
	for ctx.Err() == nil {
		worked, err := s.ProcessRoomReport(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("negotiation report: %v", err)
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
