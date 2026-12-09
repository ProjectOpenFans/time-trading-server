package brokerdeal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/tradeprice"
)

func Record(ctx context.Context, db *sql.DB, svc *booking.Service, now time.Time, buyer, seller, id int64, slot calendar.Slot, title string, total int64, messages ...booking.BrokerMessage) (booking.Booking, error) {
	var b booking.Booking
	err := booking.WithCurrent(ctx, db, func() time.Time { return now }, func(conn *sql.Conn, at time.Time) error {
		in := booking.VersionInput{Slot: slot, Title: title, HourlyRateCents: tradeprice.Rate(int64(slot.EndAt.Sub(slot.StartAt)/time.Minute), total)}
		err := conn.QueryRowContext(ctx, `SELECT details,meeting_mode,nullif(location,'') FROM buy_requests WHERE id=? AND buyer_id=?`, id, buyer).Scan(&in.Details, &in.MeetingMode, &in.Location)
		if err == sql.ErrNoRows {
			return booking.ErrNotFound
		}
		if err != nil {
			return err
		}
		var brief booking.SellerBrief
		var prefs []byte
		err = conn.QueryRowContext(ctx, "SELECT expected_hourly_rate_cents,trading_preferences FROM seller_listings WHERE user_id=?", seller).Scan(&brief.Rate, &prefs)
		if err == nil {
			err = json.Unmarshal(prefs, &brief.Preferences)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		b, err = svc.CreateAgreement(ctx, conn, buyer, booking.Agreement{BuyRequestID: id, SellerID: seller, VersionInput: in, Transcript: messages, SellerBrief: brief}, at)
		return err
	})
	return b, err
}
