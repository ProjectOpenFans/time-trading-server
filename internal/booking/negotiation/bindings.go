package negotiation

import (
	"context"
	"database/sql"
	"time"
)

const LatestOfferJoin = `
	JOIN booking_contract_versions o ON o.booking_id = b.id AND o.version_no = coalesce(b.final_version_no, (
		SELECT MAX(version_no) FROM booking_contract_versions WHERE booking_id = b.id
	))`

type Binding struct {
	BookingID int64     `json:"booking_id"`
	BuyerID   int64     `json:"buyer_id"`
	Title     string    `json:"title"`
	StartAt   time.Time `json:"start_at"`
	EndAt     time.Time `json:"end_at"`
}

type reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func SellerBindings(ctx context.Context, db reader, sellerID int64, now time.Time) ([]Binding, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT b.id, r.buyer_id, o.title, o.start_at, o.end_at FROM bookings b JOIN buy_requests r ON r.id=b.buy_request_id`+LatestOfferJoin+`
		WHERE b.seller_id = ? AND b.state = 'negotiating' AND b.next_deadline_at > ?
		ORDER BY o.start_at, b.id`, sellerID, now.UnixMicro())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []Binding
	for rows.Next() {
		var b Binding
		var start, end int64
		if err := rows.Scan(&b.BookingID, &b.BuyerID, &b.Title, &start, &end); err != nil {
			return nil, err
		}
		b.StartAt = time.Unix(start, 0).UTC()
		b.EndAt = time.Unix(end, 0).UTC()
		result = append(result, b)
	}
	return result, rows.Err()
}
