package booking

import (
	"context"
	"database/sql"
	"time"
	"time-trading-server/internal/sqlite"
)

const dueBookings = `next_deadline_at <= ? AND state IN ('negotiating','awaiting_payment')`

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
		reason := "negotiation_expired"
		if d.state == AwaitingPayment {
			reason = "payment_expired"
		}
		if err := cancelBooking(ctx, conn, d.id, d.state == AwaitingPayment, "system", reason, time.UnixMicro(d.at)); err != nil {
			return false, err
		}
	}
	return len(items) > 0, nil
}
