package booking

import (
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
