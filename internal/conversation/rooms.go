package conversation

import (
	"context"
	"database/sql"
	"time"

	"time-trading-server/internal/auth"
)

type roomFields struct {
	closed               bool
	id, revision, closes *int64
	status               *string
}

func (f roomFields) state() RoomState {
	state := RoomState{ReadOnly: f.closed}
	if f.id != nil {
		state.BookingRoom = &BookingRoom{BookingID: *f.id, BookingRevision: *f.revision, BookingStatus: *f.status}
		if f.closes != nil {
			state.ChatClosesAt = new(time.UnixMicro(*f.closes).UTC())
		}
	}
	return state
}

func (s *Service) readRoom(ctx context.Context, tx *sql.Tx, id int64, at time.Time) (RoomState, error) {
	var f roomFields
	err := tx.QueryRowContext(ctx, "SELECT "+roomColumns+roomJoins+" WHERE c.id=?", at.UnixMicro(), id).Scan(&f.closed, &f.id, &f.revision, &f.status, &f.closes)
	if err != nil {
		return RoomState{}, err
	}
	return f.state(), nil
}

func (s *Service) MarkRead(ctx context.Context, actor Actor, id, messageID int64) (int64, error) {
	if actor.UserID == 0 {
		return 0, auth.ErrUnauthorized
	}
	if messageID <= 0 {
		return 0, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := lockConversation(ctx, tx, id); err != nil {
		return 0, err
	}
	self, scene, err := viewer(ctx, tx, actor, id)
	if err != nil {
		return 0, err
	}
	if scene != Discussion {
		return 0, ErrInvalid
	}
	var last int64
	err = tx.QueryRowContext(ctx, `UPDATE conversation_participants SET last_read_message_id=max(coalesce(last_read_message_id,0),?)
 WHERE id=? AND EXISTS(SELECT 1 FROM conversation_messages WHERE conversation_id=? AND id=? AND `+visibleMessage+`) RETURNING last_read_message_id`, messageID, self.ID, id, messageID).Scan(&last)
	if err == sql.ErrNoRows {
		return 0, ErrInvalid
	}
	if err != nil {
		return 0, err
	}
	return commit(tx, last)
}
