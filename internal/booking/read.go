package booking

import (
	"context"
	"database/sql"
	"time"
)

const bookingColumns = "id, buyer_id, seller_id, status, version, created_at, updated_at, payment_due_at"

const summaryColumns = `b.id, b.buyer_id, b.seller_id, b.status, b.version, b.created_at, b.updated_at, b.payment_due_at,
	o.offer_no, o.proposer_role, o.proposer_no, o.start_at, o.end_at, o.price_cents, o.title, o.created_at`

func scanSummary(row *sql.Rows) (Summary, error) {
	var b Summary
	o := &b.LatestOffer
	var created, updated, start, end, submitted int64
	var due *int64
	if err := row.Scan(&b.ID, &b.BuyerID, &b.SellerID, &b.Status, &b.Version, &created, &updated, &due,
		&o.OfferNo, &o.ProposerRole, &o.ProposerNo, &start, &end, &o.PriceCents, &o.Title, &submitted); err != nil {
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
	otherCount := o.OfferNo - o.ProposerNo
	var recipient Role
	if o.ProposerRole == Buyer {
		b.OffersUsed = OfferCounts{Buyer: o.ProposerNo, Seller: otherCount}
		recipient = Seller
	} else {
		b.OffersUsed = OfferCounts{Buyer: otherCount, Seller: o.ProposerNo}
		recipient = Buyer
	}
	if b.Status == Pending {
		b.AwaitingRole = &recipient
	}
	return b, nil
}

type bookingReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func participantBooking(ctx context.Context, db bookingReader, actorID, id int64) (Booking, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+summaryColumns+`
		FROM bookings b JOIN booking_offers o ON o.booking_id = b.id
		WHERE b.id = ? AND (b.buyer_id = ? OR b.seller_id = ?) ORDER BY o.offer_no`, id, actorID, actorID)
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
