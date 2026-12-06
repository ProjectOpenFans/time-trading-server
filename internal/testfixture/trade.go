package testfixture

import (
	"context"
	"database/sql"
	"time"

	"time-trading-server/internal/conversation/bookingroom"
)

type Writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func Publication(ctx context.Context, db Writer, buyer int64, now time.Time) (int64, error) {
	result, err := db.ExecContext(ctx, `INSERT INTO buy_requests(buyer_id,title,details,meeting_mode,expected_total_price_cents,created_at,updated_at)
        VALUES (?,'交流','讨论约定主题','online',30000,?,?)`, buyer, now.Unix(), now.Unix())
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	start := now.Truncate(time.Minute).Add(time.Hour)
	deadline := start.AddDate(0, 1, 0).Unix()
	_, err = db.ExecContext(ctx, `INSERT INTO buy_request_time_windows(buy_request_id,start_at,end_at) VALUES(?,?,?)`, id, start.Unix(), deadline)
	if err != nil {
		return 0, err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO buy_request_publications(buy_request_id,published_at,matching_deadline_at,updated_at) VALUES(?,?,?,?)`, id, now.Unix(), deadline, now.Unix())
	return id, err
}

func Booking(ctx context.Context, db Writer, buyer, seller int64, id *int64, start, end, created time.Time, title string) (int64, error) {
	source, err := Publication(ctx, db, buyer, created)
	if err != nil {
		return 0, err
	}
	res, err := db.ExecContext(ctx, `INSERT INTO bookings(id,buy_request_id,seller_id,state,revision,next_deadline_at,created_at,updated_at)
        VALUES(?,?,?,'negotiating',1,?,?,?)`, id, source, seller, start.UnixMicro(), created.UnixMicro(), created.UnixMicro())
	if err != nil {
		return 0, err
	}
	bookingID, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO booking_contract_versions(booking_id,version_no,proposed_by,start_at,end_at,total_price_cents,hourly_rate_cents,title,details,meeting_mode,created_at)
        VALUES(?,1,'broker',?,?,?,6000,?,'讨论约定主题','online',?)`, bookingID, start.Unix(), end.Unix(), int64(end.Sub(start)/time.Minute)*100, title, created.UnixMicro())
	if err != nil {
		return 0, err
	}
	return bookingID, bookingroom.OpenNegotiations(ctx, db, bookingID, buyer, seller, created)
}

func AcceptBoth(ctx context.Context, db Writer, id int64, now time.Time) error {
	_, err := db.ExecContext(ctx, `INSERT INTO booking_contract_acceptances(booking_id,version_no,role,accepted_at) VALUES(?,1,'buyer',?),(?,1,'seller',?)`, id, now.UnixMicro(), id, now.UnixMicro())
	return err
}
