package discussion

import (
	"context"
	"database/sql"
	"time"
)

const Scene = "discussion"
const Title = "双方讨论"

type writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func Create(ctx context.Context, tx writer, buyer, seller int64, now time.Time) (int64, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO conversations(scene,title,created_at,last_activity_at) VALUES(?,?,?,?)`, Scene, Title, now.UnixMicro(), now.UnixMicro())
	if err != nil {
		return 0, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_participants(conversation_id,position,kind,user_id) VALUES(?,1,'user',?),(?,2,'user',?)`, id, buyer, id, seller)
	return id, err
}
