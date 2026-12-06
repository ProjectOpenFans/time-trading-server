package booking

import (
	"context"
	"database/sql"
	"time"
)

const participantsJoin = " FROM bookings b JOIN buy_requests r ON r.id = b.buy_request_id "
const summaryColumns = `b.id,b.buy_request_id,r.buyer_id,b.seller_id,b.status,b.version,b.created_at,b.updated_at,b.payment_due_at,b.chat_conversation_id,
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
	b.CreatedAt = time.Unix(created, 0).UTC()
	b.UpdatedAt = time.Unix(updated, 0).UTC()
	if due != nil {
		b.PaymentDueAt = new(time.UnixMicro(*due).UTC())
	}
	o.StartAt = time.Unix(start, 0).UTC()
	o.EndAt = time.Unix(end, 0).UTC()
	o.CreatedAt = time.Unix(submitted, 0).UTC()
	switch o.ProposerRole {
	case Buyer:
		o.ProposerNo = b.OffersUsed.Buyer
	case Seller:
		o.ProposerNo = b.OffersUsed.Seller
	}
	if b.Status == Pending && b.BuyerAccepted != b.SellerAccepted {
		recipient := Buyer
		if b.BuyerAccepted {
			recipient = Seller
		}
		b.AwaitingRole = &recipient
	}
	return b, nil
}

type bookingReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func participantBooking(ctx context.Context, db bookingReader, actorID, id int64) (Booking, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+summaryColumns+participantsJoin+`JOIN booking_contract_versions o ON o.booking_id = b.id WHERE b.id = ? AND (r.buyer_id = ? OR b.seller_id = ?) ORDER BY o.version_no`, id, actorID, actorID)
	if err != nil {
		return Booking{}, err
	}
	defer rows.Close()
	var b Booking
	for rows.Next() {
		summary, err := scanSummary(rows)
		if err != nil {
			return Booking{}, err
		}
		b.Summary = summary
		b.Offers = append(b.Offers, summary.LatestOffer)
	}
	if err := rows.Err(); err != nil {
		return Booking{}, err
	}
	if len(b.Offers) == 0 {
		return Booking{}, ErrNotFound
	}
	return b, nil
}

func (s *Service) Get(ctx context.Context, actorID, id int64) (Booking, error) {
	b, err := participantBooking(ctx, s.db, actorID, id)
	if err != nil || b.Status != AwaitingPayment {
		return b, err
	}
	now := s.now()
	if now.Before(*b.PaymentDueAt) {
		return b, nil
	}
	if err := ExpirePayments(ctx, s.db, now); err != nil {
		return Booking{}, err
	}
	return participantBooking(ctx, s.db, actorID, id)
}
