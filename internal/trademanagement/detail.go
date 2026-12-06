package trademanagement

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"time-trading-server/internal/calendar"
)

func (s *Service) Detail(ctx context.Context, viewer, id int64) (Detail, error) {
	now := s.now()
	tx, err := s.snapshot(ctx, now)
	if err != nil {
		return Detail{}, err
	}
	defer tx.Rollback()
	d, err := readRequestDetail(ctx, tx, viewer, id, now)
	if err != nil {
		return Detail{}, err
	}
	return d, tx.Commit()
}

func readRequestDetail(ctx context.Context, tx calendar.Executor, viewer, id int64, now time.Time) (Detail, error) {
	d := Detail{Bookings: []BookingCard{}, Actions: Actions{CancelableBookingIDs: []int64{}}}
	args := []any{sql.Named("viewer", viewer), sql.Named("now", now.Unix()), sql.Named("id", id)}
	var published, deadline int64
	var closed, first, paid, ended *int64
	var reason, stage, blocker, suggestion *string
	var raw []byte
	row := tx.QueryRowContext(ctx, requestFacts+"SELECT "+requestFields+`,'[]',
    f.revision,f.published_at,f.details,f.attachments,f.requirements,f.notes,f.matching_deadline_at,f.closed_at,f.close_reason,
    f.used,f.first_version,f.first_paid,coalesce(f.ended_at,max(f.closed_at,coalesce(f.last_decision,f.closed_at))),
    f.end_reason,f.end_stage,f.feedback_blocker,f.feedback_suggestion
    FROM request_facts f LEFT JOIN profiles person ON person.user_id=f.target_user_id WHERE f.id=:id`, args...)
	card, err := readRequest(row, &d.BuyRequest.Revision, &published, &d.Contract.Details, &raw, &d.Contract.BrokerOnly.CounterpartyRequirements, &d.Contract.BrokerOnly.PrivateNotes,
		&deadline, &closed, &d.Matching.CloseReason, &d.Matching.SlotsUsed, &first, &paid, &ended, &reason, &stage, &blocker, &suggestion)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(raw, &d.Contract.Attachments); err != nil {
		return d, err
	}
	d.BuyRequest.RequestHeader, d.BuyRequest.PublishedAt = card.RequestHeader, at(published)
	d.Contract.RequestTerms = card.RequestTerms
	d.Matching.DeadlineAt, d.Matching.ClosedAt, d.Matching.Open = at(deadline), optionalTime(closed), closed == nil
	d.Matching.SlotsLimit = 3
	if card.Target != nil {
		d.Matching.SlotsLimit = 1
	}
	d.Progress.FirstVersionAt, d.Progress.FirstPaidAt = optionalTime(first), optionalTime(paid)
	d.Progress.Stage = "matching"
	if first != nil && card.Status != "matching" {
		d.Progress.Stage = "negotiating"
	}
	if paid != nil {
		d.Progress.Stage = "booked"
	}
	if stage != nil {
		d.Progress.Stage = *stage
	}
	rows, err := tx.QueryContext(ctx, bookingFacts+"SELECT "+bookingFields+",b.cancelled_by,b.cancel_reason FROM booking_facts f LEFT JOIN profiles person ON person.user_id=f.other_id JOIN bookings b ON b.id=f.id WHERE f.buy_request_id=:id ORDER BY f.created_at,f.id", args...)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	var by, cancelReason *string
	for rows.Next() {
		b, err := readBooking(rows, &by, &cancelReason)
		if err != nil {
			return d, err
		}
		d.Bookings = append(d.Bookings, b)
		if b.Group == "negotiating" {
			d.Actions.CancelableBookingIDs = append(d.Actions.CancelableBookingIDs, b.ID)
		}
	}
	if err := rows.Err(); err != nil {
		return d, err
	}
	if card.Group == "ended" {
		why := card.Status
		switch {
		case reason != nil:
			why = *reason
		case card.Status == "no_deal" && first == nil:
			why = "no_match"
		case card.Status == "cancelled":
			why = "buyer_cancelled"
			if card.Target != nil && by != nil {
				if *by == "seller" {
					why = "seller_cancelled"
				} else if *by == "system" && cancelReason != nil {
					why = *cancelReason
				}
			}
		}
		d.Outcome = &Outcome{Reason: why, EndedAt: at(*ended), Blocker: blocker, Suggestion: suggestion}
		d.Actions.CanReissue = card.Status == "no_deal" || (card.Status == "cancelled" && why != "buyer_cancelled")
	} else {
		d.Actions.CanStopMatching = d.Matching.Open
		primary := "cancel_request"
		if paid != nil && card.Status != "matching" {
			primary = "end_request"
		}
		d.Actions.Primary = &primary
	}
	return d, nil
}
