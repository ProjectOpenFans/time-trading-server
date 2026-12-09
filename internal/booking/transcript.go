package booking

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type BrokerMessage struct {
	RoundNo int       `json:"round_no"`
	Side    Role      `json:"side"`
	At      time.Time `json:"at"`
	Summary string    `json:"summary"`
	Message string    `json:"message"`
}

func (s *Service) Transcript(ctx context.Context, actor, id int64) ([]BrokerMessage, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var allowed int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM bookings b JOIN buy_requests r ON r.id=b.buy_request_id WHERE b.id=? AND (r.buyer_id=? OR b.seller_id=?)`, id, actor, actor).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	messages, err := ReadBrokerMessages(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return messages, tx.Commit()
}

func ReadBrokerMessages(ctx context.Context, tx *sql.Tx, id int64) ([]BrokerMessage, error) {
	rows, err := tx.QueryContext(ctx, `SELECT round_no,side,said_at,summary,message FROM booking_broker_messages WHERE booking_id=? ORDER BY round_no,side`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []BrokerMessage{}
	for rows.Next() {
		var m BrokerMessage
		var at int64
		if err := rows.Scan(&m.RoundNo, &m.Side, &at, &m.Summary, &m.Message); err != nil {
			return nil, err
		}
		m.At = time.UnixMicro(at).UTC()
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return messages, nil
}

func ReadNegotiatedSeller(ctx context.Context, tx *sql.Tx, d Detail) (SellerBrief, error) {
	var brief SellerBrief
	var prefs []byte
	err := tx.QueryRowContext(ctx, "SELECT original_seller_rate,CASE WHEN seller_id=? THEN original_seller_preferences ELSE '[]' END FROM bookings WHERE id=?", d.RoleUserID(), d.ID).Scan(&brief.Rate, &prefs)
	if err == nil {
		err = json.Unmarshal(prefs, &brief.Preferences)
	}
	return brief, err
}
