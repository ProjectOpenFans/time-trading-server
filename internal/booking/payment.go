package booking

import (
	"context"
	"database/sql"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
)

const overdue = `status = 'awaiting_payment' AND payment_due_at <= ?`

func ExpirePayments(ctx context.Context, db *sql.DB, now time.Time) error {
	var anyDue bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM bookings WHERE "+overdue+")", now.UnixMicro()).Scan(&anyDue)
	if err != nil || !anyDue {
		return err
	}
	return sqlite.WithWrite(ctx, db, func(conn *sql.Conn) error { return expireDuePayments(ctx, conn, now) })
}

func expireDuePayments(ctx context.Context, conn *sql.Conn, now time.Time) error {
	rows, err := conn.QueryContext(ctx, `UPDATE bookings
			SET status = 'cancelled', payment_due_at = NULL, version = version + 1, cancelled_by='system',cancel_reason='payment_expired',ended_at=?,updated_at=?
			WHERE `+overdue+` RETURNING id`, now.Unix(), now.Unix(), now.UnixMicro())
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := calendar.DeleteBookingEvents(ctx, conn, id); err != nil {
			return err
		}
	}
	return nil
}
