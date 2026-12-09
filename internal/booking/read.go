package booking

import (
	"context"
	"database/sql"
	"time"
)

const participantsJoin = " FROM bookings b JOIN buy_requests r ON r.id = b.buy_request_id "
const sharedConversationID = `(SELECT conversation_id FROM booking_conversations WHERE booking_id=b.id AND room='discussion')`
const summaryColumns = `b.id,b.buy_request_id,r.buyer_id,b.seller_id,b.state,b.revision,b.created_at,b.updated_at,CASE WHEN b.state='awaiting_payment' THEN b.next_deadline_at END,` + sharedConversationID + `,
    o.version_no,o.proposed_by,o.start_at,o.end_at,o.total_price_cents,o.title,o.created_at,
    (SELECT count(*) FROM booking_contract_versions v WHERE v.booking_id=b.id AND v.version_no<=o.version_no AND v.proposed_by='buyer'),
    (SELECT count(*) FROM booking_contract_versions v WHERE v.booking_id=b.id AND v.version_no<=o.version_no AND v.proposed_by='seller'),
    EXISTS(SELECT 1 FROM booking_contract_acceptances a WHERE a.booking_id=b.id AND a.version_no=o.version_no AND a.role='buyer'),
    EXISTS(SELECT 1 FROM booking_contract_acceptances a WHERE a.booking_id=b.id AND a.version_no=o.version_no AND a.role='seller')`

func scanSummary(row *sql.Rows) (Summary, error) {
	var b Summary
	o := &b.LatestOffer
	var created, updated, start, end, submitted int64
	var due *int64
	if err := row.Scan(&b.ID, &b.BuyRequestID, &b.BuyerID, &b.SellerID, &b.Status, &b.Version, &created, &updated, &due, &b.ChatConversationID,
		&o.OfferNo, &o.ProposerRole, &start, &end, &o.PriceCents, &o.Title, &submitted, &b.OffersUsed.Buyer, &b.OffersUsed.Seller, &b.BuyerAccepted, &b.SellerAccepted); err != nil {
		return Summary{}, err
	}
	b.CreatedAt = time.UnixMicro(created).UTC()
	b.UpdatedAt = time.UnixMicro(updated).UTC()
	if due != nil {
		b.PaymentDueAt = new(time.UnixMicro(*due).UTC())
	}
	o.StartAt = time.Unix(start, 0).UTC()
	o.EndAt = time.Unix(end, 0).UTC()
	o.CreatedAt = time.UnixMicro(submitted).UTC()
	switch o.ProposerRole {
	case Buyer:
		o.ProposerNo = b.OffersUsed.Buyer
	case Seller:
		o.ProposerNo = b.OffersUsed.Seller
	}
	if b.Status == Negotiating && b.BuyerAccepted != b.SellerAccepted {
		recipient := Buyer
		if b.BuyerAccepted {
			recipient = Seller
		}
		b.AwaitingRole = &recipient
	}
	return b, nil
}

type PastTrade struct {
	Role            Role   `json:"role"`
	DurationMinutes int64  `json:"duration_minutes"`
	HourlyRateCents int64  `json:"hourly_rate_cents"`
	MeetingMode     string `json:"meeting_mode"`
}

func RecentTrades(ctx context.Context, tx *sql.Tx, user int64) ([]PastTrade, error) {
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN r.buyer_id=? THEN 'buyer' ELSE 'seller' END,(v.end_at-v.start_at)/60,v.hourly_rate_cents,v.meeting_mode
        FROM bookings b JOIN buy_requests r ON r.id=b.buy_request_id JOIN booking_contract_versions v ON v.booking_id=b.id AND v.version_no=b.final_version_no
        WHERE (r.buyer_id=? OR b.seller_id=?) AND b.paid_at IS NOT NULL AND b.state!='cancelled' ORDER BY b.paid_at DESC,b.id DESC LIMIT 5`, user, user, user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []PastTrade{}
	for rows.Next() {
		var t PastTrade
		if err := rows.Scan(&t.Role, &t.DurationMinutes, &t.HourlyRateCents, &t.MeetingMode); err != nil {
			return nil, err
		}
		items = append(items, t)
	}
	return items, rows.Err()
}

func SoldMinutes(ctx context.Context, tx *sql.Tx, seller int64, from, to time.Time) (int64, error) {
	var minutes int64
	err := tx.QueryRowContext(ctx, `SELECT coalesce(sum((min(v.end_at,?)-max(v.start_at,?))/60),0)
        FROM bookings b JOIN booking_contract_versions v ON v.booking_id=b.id AND v.version_no=b.final_version_no
        WHERE b.seller_id=? AND b.paid_at IS NOT NULL AND b.state!='cancelled' AND v.start_at<? AND v.end_at>?`,
		to.Unix(), from.Unix(), seller, to.Unix(), from.Unix()).Scan(&minutes)
	return minutes, err
}
