package trademanagement

import (
	"context"
	"database/sql"
	"math/big"
)

func (s *Service) Summary(ctx context.Context, viewer int64, role string) (Summary, error) {
	var result Summary
	if role != "" && role != "buyer" && role != "seller" {
		return result, ErrInvalid
	}
	now := s.now()
	tx, err := s.snapshot(ctx, now)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	args := []any{sql.Named("viewer", viewer), sql.Named("now", now.Unix())}
	result.Bookings.Counts = map[string]int{"negotiating": 0, "booked": 0, "ended": 0}
	result.BuyRequests.Counts = map[string]int{"matching": 0, "in_progress": 0, "ended": 0}
	rows, err := tx.QueryContext(ctx, bookingFacts+`SELECT role,grp,paid_at IS NOT NULL,count(*),sum(minutes),sum(total_price_cents),
    sum(action IS NOT NULL OR unread>0) FROM booking_facts GROUP BY role,grp,paid_at IS NOT NULL`, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var direction, group string
		var paid bool
		var count, attention int
		var amount Amount
		if err := rows.Scan(&direction, &group, &paid, &count, &amount.Minutes, &amount.AmountCents, &attention); err != nil {
			return result, err
		}
		result.AttentionCount += attention
		if direction == "buyer" && paid {
			result.BuyRequests.Totals.Booked.add(amount)
		}
		if role != "" && role != direction {
			continue
		}
		result.Bookings.Counts[group] += count
		if group == "negotiating" {
			result.Bookings.Totals.Negotiating.add(amount)
		}
		if paid {
			result.Bookings.Totals.Booked.add(amount)
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	rows, err = tx.QueryContext(ctx, requestFacts+`SELECT grp,duration_minutes,expected_total_price_cents FROM request_facts`, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	active := &result.BuyRequests.Totals.Active
	active.AmountCents = new(big.Int)
	for rows.Next() {
		var group string
		var minutes *int64
		var budget int64
		if err := rows.Scan(&group, &minutes, &budget); err != nil {
			return result, err
		}
		result.BuyRequests.Counts[group]++
		if group == "ended" {
			continue
		}
		active.AmountCents.Add(active.AmountCents, big.NewInt(budget))
		if minutes == nil {
			active.UnknownDurationCount++
		} else {
			active.Minutes += *minutes
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	return result, tx.Commit()
}

func (a *Amount) add(b Amount) { a.AmountCents += b.AmountCents; a.Minutes += b.Minutes }
