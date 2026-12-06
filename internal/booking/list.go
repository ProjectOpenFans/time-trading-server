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
	args := []any{}
	query := "SELECT " + summaryColumns + participantsJoin + negotiation.LatestOfferJoin + " WHERE "
	switch filter.Role {
	case "buyer":
		query += "r.buyer_id=?"
		args = append(args, actorID)
	case "seller":
		query += "b.seller_id=?"
		args = append(args, actorID)
	case "":
		query += "(r.buyer_id=? OR b.seller_id=?)"
		args = append(args, actorID, actorID)
	default:
		return ListPage{}, ErrInvalidRequest
	}
	switch filter.Status {
	case "":
	case Pending, AwaitingPayment, Accepted, Rejected, Cancelled, Disputed, Completed, Settled:
		query += " AND b.status=?"
		args = append(args, filter.Status)
	default:
		return ListPage{}, ErrInvalidRequest
	}
	if after := filter.After; after != nil {
		if after.ID <= 0 {
			return ListPage{}, ErrInvalidRequest
		}
		query += " AND (b.created_at,b.id)<(?,?)"
		args = append(args, after.CreatedAt, after.ID)
	}
	query += " ORDER BY b.created_at DESC,b.id DESC LIMIT ?"
	args = append(args, filter.Limit+1)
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
