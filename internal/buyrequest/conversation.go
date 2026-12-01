package buyrequest

import (
	"context"
	"database/sql"
	"time"
)

const conversationRequest = "id = (SELECT buy_request_id FROM buy_request_conversations WHERE conversation_id = ?)"

func CreateConversationDraft(ctx context.Context, tx *sql.Tx, conversationID, buyerID int64, guestHash string) error {
	now := time.Now().Unix()
	var id int64
	err := tx.QueryRowContext(ctx, `INSERT INTO buy_requests (buyer_id, guest_hash, created_at, updated_at)
		VALUES (nullif(?, 0), nullif(?, ''), ?, ?) RETURNING id`, buyerID, guestHash, now, now).Scan(&id)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO buy_request_conversations (conversation_id, buy_request_id) VALUES (?, ?)", conversationID, id)
	return err
}

func ConversationDraft(ctx context.Context, tx *sql.Tx, conversationID, viewerID int64, guestHash string) (BuyRequest, error) {
	row := tx.QueryRowContext(ctx, "SELECT "+columns+" FROM buy_requests WHERE "+conversationRequest+
		" AND (buyer_id = ? OR guest_hash = ?)", conversationID, viewerID, guestHash)
	return readRequest(ctx, tx, row)
}

func (s *Service) UpdateConversationDraft(ctx context.Context, tx *sql.Tx, conversationID int64, patch Patch) (BuyRequest, error) {
	r, err := lockRequest(ctx, tx, s.now(), conversationRequest, conversationID)
	if err != nil {
		return BuyRequest{}, err
	}
	return editDraft(ctx, tx, r, patch)
}

func ClaimConversationDraft(ctx context.Context, tx *sql.Tx, conversationID, userID int64, guestHash string) error {
	_, err := tx.ExecContext(ctx, "UPDATE buy_requests SET buyer_id = ?, guest_hash = NULL WHERE "+conversationRequest+
		" AND guest_hash = ?", userID, conversationID, guestHash)
	return err
}
