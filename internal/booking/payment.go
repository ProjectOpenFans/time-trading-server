package booking

import (
	"context"
	"database/sql"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
)

func ExpirePayments(ctx context.Context, db *sql.DB, now time.Time) error {
	const overdue = `status = 'awaiting_payment' AND payment_due_at <= ?`
	var anyDue bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM bookings WHERE "+overdue+")", now.UnixMicro()).Scan(&anyDue)
	if err != nil || !anyDue {
		return err
	}
	return sqlite.WithWrite(ctx, db, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `UPDATE bookings
			SET status = 'cancelled', payment_due_at = NULL, version = version + 1, updated_at = ?
			WHERE `+overdue+` RETURNING id`, now.Unix(), now.UnixMicro())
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
	})
}
