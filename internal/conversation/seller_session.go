package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

func sellerSessionCutoff(now time.Time) int64 {
	return now.Add(-24 * time.Hour).UnixMicro()
}

func finishSellerSession(ctx context.Context, tx *sql.Tx, id, userID int64, message Message) error {
	raw, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO seller_save_receipts (conversation_id, user_id, client_action_id, saved_at, message)
		VALUES (?, ?, ?, ?, ?)`, id, userID, message.ClientActionID, message.CreatedAt.UnixMicro(), string(raw)); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM conversations WHERE id=?", id)
	return err
}

func replaySellerSave(ctx context.Context, tx *sql.Tx, userID, id int64, in ActionInput) (ActionResult, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT message FROM seller_save_receipts
		WHERE conversation_id=? AND user_id=? AND client_action_id=? AND saved_at > ?`, id, userID, in.ClientActionID, sellerSessionCutoff(time.Now())).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ActionResult{}, ErrNotFound
	}
	if err != nil {
		return ActionResult{}, err
	}
	if err := decodeFields(in.Data, &struct{}{}); err != nil {
		return ActionResult{}, ErrActionConflict
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return ActionResult{}, err
	}
	return ActionResult{m, []Card{}}, nil
}

func PruneSellerSessions(ctx context.Context, db *sql.DB, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cutoff := sellerSessionCutoff(now)
	if _, err := tx.ExecContext(ctx, "DELETE FROM conversations WHERE scene='time_listing' AND last_activity_at<=?", cutoff); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM seller_save_receipts WHERE saved_at<=?", cutoff); err != nil {
		return err
	}
	return tx.Commit()
}
