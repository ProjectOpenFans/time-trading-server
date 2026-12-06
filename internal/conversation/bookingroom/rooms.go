package bookingroom

import (
	"context"
	"database/sql"
	"time"
)

const Negotiation = "booking_negotiation"
const Discussion = "discussion"

type writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func OpenNegotiations(ctx context.Context, tx writer, booking, buyer, seller int64, now time.Time) error {
	if err := create(ctx, tx, booking, "buyer_agent", buyer, nil, now); err != nil {
		return err
	}
	return create(ctx, tx, booking, "seller_agent", seller, nil, now)
}

func OpenDiscussion(ctx context.Context, tx writer, booking, buyer, seller int64, now time.Time) error {
	return create(ctx, tx, booking, Discussion, buyer, &seller, now)
}

func create(ctx context.Context, tx writer, booking int64, room string, first int64, second *int64, now time.Time) error {
	scene, title, kind := Negotiation, "合同谈判", "broker"
	if room == Discussion {
		scene, title, kind = Discussion, "双方讨论", "user"
	}
	row, err := tx.ExecContext(ctx, `INSERT INTO conversations(scene,title,created_at,last_activity_at) VALUES(?,?,?,?)`, scene, title, now.UnixMicro(), now.UnixMicro())
	if err != nil {
		return err
	}
	id, err := row.LastInsertId()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_participants(conversation_id,position,kind,user_id) VALUES(?,1,'user',?),(?,2,?,?)`, id, first, id, kind, second)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO booking_conversations(booking_id,room,conversation_id) VALUES(?,?,?)`, booking, room, id)
	return err
}
