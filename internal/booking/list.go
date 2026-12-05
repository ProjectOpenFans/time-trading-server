package booking

import (
	"context"

	"time-trading-server/internal/booking/negotiation"
)

const MaxListLimit = 50

type ListCursor struct {
	CreatedAt int64
	ID        int64
}

type ListFilter struct {
	Role   string
	Status Status
	Limit  int
	After  *ListCursor
}

type ListPage struct {
	Items []Summary
	Next  *ListCursor
}

func (s *Service) List(ctx context.Context, actorID int64, filter ListFilter) (ListPage, error) {
	if filter.Limit < 1 || filter.Limit > MaxListLimit {
		return ListPage{}, ErrInvalidRequest
	}
	args := []any{actorID}
	where := ""
	switch filter.Status {
	case "":
	case Pending, AwaitingPayment, Accepted, Rejected, Cancelled:
		where += " AND status = ?"
		args = append(args, filter.Status)
	default:
		return ListPage{}, ErrInvalidRequest
	}
	if after := filter.After; after != nil {
		if after.ID <= 0 {
			return ListPage{}, ErrInvalidRequest
		}
		where += " AND (created_at, id) < (?, ?)"
		args = append(args, after.CreatedAt, after.ID)
	}
	const selectBookings = "SELECT " + bookingColumns + " FROM bookings WHERE "
	buyer := selectBookings + "buyer_id = ?" + where
	seller := selectBookings + "seller_id = ?" + where
	var query string
	switch filter.Role {
	case "buyer":
		query = buyer
	case "seller":
		query = seller
	case "":
		query = buyer + " UNION ALL " + seller
		args = append(args, args...)
	default:
		return ListPage{}, ErrInvalidRequest
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT ?"
	args = append(args, filter.Limit+1)
	query = "WITH page AS (" + query + ") SELECT " + summaryColumns + " FROM page b" +
		negotiation.LatestOfferJoin + " ORDER BY b.created_at DESC, b.id DESC"
	if err := ExpirePayments(ctx, s.db, s.now()); err != nil {
		return ListPage{}, err
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return ListPage{}, err
	}
	defer rows.Close()
	page := ListPage{Items: make([]Summary, 0, filter.Limit)}
	for rows.Next() {
		if len(page.Items) == filter.Limit {
			last := page.Items[len(page.Items)-1]
			page.Next = &ListCursor{CreatedAt: last.CreatedAt.Unix(), ID: last.ID}
			break
		}
		b, err := scanSummary(rows)
		if err != nil {
			return ListPage{}, err
		}
		page.Items = append(page.Items, b)
	}
	return page, rows.Err()
}
