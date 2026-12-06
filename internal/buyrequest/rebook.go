package buyrequest

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"time-trading-server/internal/booking"
)

var ErrRebookDraftDeleted = errors.New("rebook draft was deleted")

func (s *Service) Rebook(ctx context.Context, actor, id int64, key string) (int64, bool, error) {
	if strings.TrimSpace(key) == "" {
		return 0, false, ErrInvalidRequest
	}
	var draftID int64
	var created bool
	err := booking.WithCurrent(ctx, s.db, s.now, func(conn *sql.Conn, now time.Time) error {
		var buyer int64
		var paid, ended bool
		err := conn.QueryRowContext(ctx, `SELECT r.buyer_id,b.paid_at IS NOT NULL,b.ended_at IS NOT NULL FROM bookings b JOIN buy_requests r ON r.id=b.buy_request_id
            WHERE b.id=? AND (b.seller_id=? OR r.buyer_id=?)`, id, actor, actor).Scan(&buyer, &paid, &ended)
		if errors.Is(err, sql.ErrNoRows) {
			return booking.ErrNotFound
		}
		if err != nil {
			return err
		}
		if buyer != actor {
			return booking.ErrForbidden
		}
		if !paid || !ended {
			return booking.ErrInvalidBookingState
		}
		var prior *int64
		err = conn.QueryRowContext(ctx, "SELECT buy_request_id FROM buy_request_rebook_receipts WHERE source_booking_id=? AND client_request_id=?", id, key).Scan(&prior)
		if err == nil {
			if prior == nil {
				return ErrRebookDraftDeleted
			}
			draftID = *prior
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		err = conn.QueryRowContext(ctx, `INSERT INTO buy_requests
            (buyer_id,target_user_id,title,details,duration_minutes,hourly_rate_cents,expected_total_price_cents,meeting_mode,location,attachments,created_at,updated_at)
            SELECT ?,b.seller_id,v.title,v.details,(v.end_at-v.start_at)/60,v.hourly_rate_cents,v.total_price_cents,v.meeting_mode,v.location,v.attachments,?,?
            FROM bookings b JOIN booking_contract_versions v ON v.booking_id=b.id AND v.version_no=b.final_version_no WHERE b.id=? RETURNING id`, buyer, now.Unix(), now.Unix(), id).Scan(&draftID)
		if err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, "INSERT INTO buy_request_rebook_receipts(source_booking_id,client_request_id,buy_request_id) VALUES(?,?,?)", id, key, draftID)
		created = err == nil
		return err
	})
	return draftID, created, err
}
