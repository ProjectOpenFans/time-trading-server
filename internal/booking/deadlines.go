package booking

import (
	"context"
	"database/sql"
	"time"

	"time-trading-server/internal/sqlite"
)

const dueBookings = `next_deadline_at <= ?`

func ProcessDeadlines(ctx context.Context, db *sql.DB, now time.Time) error {
	var due bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM bookings WHERE "+dueBookings+")", now.UnixMicro()).Scan(&due)
	if err != nil || !due {
		return err
	}
	return sqlite.WithWrite(ctx, db, func(conn *sql.Conn) error {
		_, err := advanceDeadlines(ctx, conn, now)
		return err
	})
}

func WithCurrent(ctx context.Context, db *sql.DB, clock func() time.Time, apply func(*sql.Conn, time.Time) error) error {
	for {
		var advanced bool
		err := sqlite.WithWrite(ctx, db, func(conn *sql.Conn) error {
			now := clock().UTC()
			var err error
			advanced, err = advanceDeadlines(ctx, conn, now)
			if err != nil || advanced {
				return err
			}
			return apply(conn, now)
		})
		if err != nil || !advanced {
			return err
		}
	}
}

func advanceDeadlines(ctx context.Context, conn *sql.Conn, now time.Time) (bool, error) {
	rows, err := conn.QueryContext(ctx, "SELECT id,state,next_deadline_at FROM bookings WHERE "+dueBookings+" ORDER BY next_deadline_at,id", now.UnixMicro())
	if err != nil {
		return false, err
	}
	type due struct {
		id    int64
		state Status
		at    int64
	}
	var items []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.state, &d.at); err != nil {
			rows.Close()
			return false, err
		}
		items = append(items, d)
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, d := range items {
		at := time.UnixMicro(d.at).UTC()
		switch d.state {
		case Negotiating:
			err = cancelBooking(ctx, conn, d.id, false, "system", "negotiation_expired", at)
		case AwaitingPayment:
			err = cancelBooking(ctx, conn, d.id, true, "system", "payment_expired", at)
		case Paid:
			err = settle(ctx, conn, d.id, "auto_release", nil, 0, at)
		case Disputed:
			var round int
			var refund int64
			err = conn.QueryRowContext(ctx, `SELECT round_no,buyer_refund_cents FROM booking_dispute_proposals WHERE booking_id=? ORDER BY round_no DESC LIMIT 1`, d.id).Scan(&round, &refund)
			if err == nil {
				err = settle(ctx, conn, d.id, "response_timeout", &round, refund, at)
			}
		default:
			return false, ErrInvalidBookingState
		}
		if err != nil {
			return false, err
		}
	}
	return len(items) > 0, nil
}
