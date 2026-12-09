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

func finishSellerSession(ctx context.Context, tx *sql.Tx, id, userID int64, result SendResult) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO seller_save_receipts(conversation_id,user_id,saved_at,result) VALUES (?,?,?,?)`, id, userID, result.Reply.CreatedAt.UnixMicro(), string(raw)); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM conversations WHERE id=?", id)
	return err
}

func sellerReceipt(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, userID, id int64) (SendResult, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, "SELECT result FROM seller_save_receipts WHERE conversation_id=? AND user_id=? AND saved_at>?", id, userID, sellerSessionCutoff(time.Now())).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return SendResult{}, ErrNotFound
	}
	if err != nil {
		return SendResult{}, err
	}
	var result SendResult
	err = json.Unmarshal(raw, &result)
	return result, err
}

func replaySellerSave(ctx context.Context, tx *sql.Tx, userID, id int64, in ActionInput) (ActionResult, error) {
	result, err := sellerReceipt(ctx, tx, userID, id)
	if err != nil {
		return ActionResult{}, err
	}
	if result.Message.ClientActionID != in.ClientActionID {
		return ActionResult{}, ErrNotFound
	}
	if err := decodeFields(in.Data, &struct{}{}); err != nil {
		return ActionResult{}, ErrActionConflict
	}
	return result, nil
}

func replaySellerReply(ctx context.Context, tx *sql.Tx, actor Actor, id, messageID int64) (SendResult, error) {
	result, err := sellerReceipt(ctx, tx, actor.UserID, id)
	if err != nil {
		return SendResult{}, err
	}
	if result.Message.ID != messageID || result.Message.ClientMessageID == "" {
		return SendResult{}, ErrNotFound
	}
	return result, nil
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
