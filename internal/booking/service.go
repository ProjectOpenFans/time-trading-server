package booking

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"time-trading-server/internal/booking/negotiation"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation/bookingroom"
)

type Service struct {
	db        *sql.DB
	calendars *calendar.Service
	now       func() time.Time
}

func NewService(db *sql.DB, calendars *calendar.Service) *Service {
	return NewServiceWithClock(db, calendars, time.Now)
}

func NewServiceWithClock(db *sql.DB, calendars *calendar.Service, now func() time.Time) *Service {
	return &Service{db: db, calendars: calendars, now: now}
}

func (s *Service) checkSellerConflict(ctx context.Context, conn calendar.Executor, sellerID int64, role Role, slot calendar.Slot, now time.Time) error {
	busy, err := s.calendars.HasEventConflict(ctx, conn, sellerID, slot, now)
	if err != nil || !busy {
		return err
	}
	if role == Seller {
		return ErrSellerCalendarConflict
	}
	return ErrSlotUnavailable
}

func (s *Service) checkEventConflicts(ctx context.Context, conn calendar.Executor, b Summary, role Role, slot calendar.Slot, now time.Time) error {
	if err := s.checkSellerConflict(ctx, conn, b.SellerID, role, slot, now); err != nil {
		return err
	}
	busy, err := s.calendars.HasEventConflict(ctx, conn, b.BuyerID, slot, now)
	if err != nil {
		return err
	}
	if busy {
		return ErrBuyerCalendarConflict
	}
	return nil
}

func (s *Service) prepareOfferSlot(ctx context.Context, conn calendar.Executor, b Booking, role Role, slot calendar.Slot, now time.Time) error {
	cutoff := calendar.CeilToMinute(now)
	if !now.Before(slot.StartAt) || slot.StartAt.Before(cutoff) {
		return ErrInvalidRequest
	}
	if role == Seller {
		if slot != b.LatestOffer.Slot {
			if err := s.checkEventConflicts(ctx, conn, b.Summary, role, slot, now); err != nil {
				return err
			}
		}
		return s.calendars.EnsureAvailability(ctx, conn, b.SellerID, slot, now)
	}
	if b.ID != 0 && b.LatestOffer.Slot == slot {
		return nil
	}
	covered, err := s.calendars.CoversAvailability(ctx, conn, b.SellerID, slot)
	if err != nil {
		return err
	}
	if !covered {
		return ErrSlotUnavailable
	}
	if b.ID != 0 {
		return s.checkEventConflicts(ctx, conn, b.Summary, Buyer, slot, now)
	}
	return s.checkSellerConflict(ctx, conn, b.SellerID, Buyer, slot, now)
}

func oneRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("expected one booking row to change, got %d", n)
	}
	return nil
}

func checkSource(ctx context.Context, conn *sql.Conn, buyer int64, in Agreement, now time.Time) error {
	var target *int64
	var open bool
	var used, limit int
	err := conn.QueryRowContext(ctx, `SELECT r.target_user_id,
        p.matching_closed_at IS NULL AND p.ended_at IS NULL AND p.published_at<=?,
        (SELECT count(*) FROM bookings WHERE buy_request_id=r.id AND state != 'cancelled'),
        coalesce((SELECT slot_limit FROM broker_job_capacity WHERE buy_request_id=r.id AND seller_id=?),3)
        FROM buy_request_publications p JOIN buy_requests r ON r.id=p.buy_request_id WHERE r.id=? AND r.buyer_id=?`,
		now.Unix(), in.SellerID, in.BuyRequestID, buyer).Scan(&target, &open, &used, &limit)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if target != nil && *target != in.SellerID {
		return ErrInvalidRequest
	}
	if !open {
		return ErrSourceClosed
	}
	if used >= limit {
		return ErrSourceFull
	}
	return nil
}

func (s *Service) CreateAgreement(ctx context.Context, conn *sql.Conn, buyer int64, in Agreement, now time.Time) (Booking, error) {
	terms, err := in.terms(buyer)
	if err != nil {
		return Booking{}, err
	}
	if err = checkSource(ctx, conn, buyer, in, now); err != nil {
		return Booking{}, err
	}
	b := Booking{Summary: Summary{BuyerID: buyer, SellerID: in.SellerID, BuyRequestID: in.BuyRequestID}}
	if err := s.prepareOfferSlot(ctx, conn, b, Buyer, terms.Slot, now); err != nil {
		return Booking{}, err
	}
	busy, err := s.calendars.HasEventConflict(ctx, conn, buyer, terms.Slot, now)
	if err != nil {
		return Booking{}, err
	}
	if busy {
		return Booking{}, ErrBuyerCalendarConflict
	}
	prefs := in.SellerBrief.Preferences
	if prefs == nil {
		prefs = []string{}
	}
	preferences, err := json.Marshal(prefs)
	if err != nil {
		return Booking{}, err
	}
	err = conn.QueryRowContext(ctx, `INSERT INTO bookings(buy_request_id,seller_id,state,revision,next_deadline_at,created_at,updated_at,original_seller_rate,original_seller_preferences)
        VALUES(?,?,'negotiating',1,?,?,?,?,?) RETURNING id`, in.BuyRequestID, in.SellerID, terms.StartAt.UnixMicro(), now.UnixMicro(), now.UnixMicro(), in.SellerBrief.Rate, string(preferences)).Scan(&b.ID)
	if err != nil {
		return Booking{}, err
	}
	err = oneRow(conn.ExecContext(ctx, `INSERT INTO booking_contract_versions
        (booking_id,version_no,proposed_by,start_at,end_at,total_price_cents,hourly_rate_cents,title,details,meeting_mode,location,attachments,created_at)
        SELECT ?,1,'broker',?,?,?,?,?,?,?,coalesce(?,''),attachments,? FROM buy_requests WHERE id=?`,
		b.ID, terms.StartAt.Unix(), terms.EndAt.Unix(), terms.TotalPriceCents, terms.HourlyRateCents, terms.Title, terms.Details, terms.MeetingMode, terms.Location, now.UnixMicro(), in.BuyRequestID))
	if err != nil {
		return Booking{}, err
	}
	for _, m := range in.Transcript {
		_, err := conn.ExecContext(ctx, `INSERT INTO booking_broker_messages(booking_id,round_no,side,said_at,summary,message) VALUES(?,?,?,?,?,?)`,
			b.ID, m.RoundNo, m.Side, m.At.UnixMicro(), m.Summary, m.Message)
		if err != nil {
			return Booking{}, err
		}
	}
	if err := bookingroom.OpenNegotiations(ctx, conn, b.ID, buyer, in.SellerID, now); err != nil {
		return Booking{}, err
	}
	return s.load(ctx, conn, buyer, b.ID, now)
}

type mutation func(*sql.Conn, Booking, Role, time.Time) error

func (s *Service) change(ctx context.Context, actor, id, revision int64, apply mutation) (Booking, error) {
	return s.modify(ctx, actor, id, revision, false, apply)
}

func (s *Service) modify(ctx context.Context, actor, id, revision int64, payment bool, apply mutation) (Booking, error) {
	if revision < 1 {
		return Booking{}, ErrInvalidRequest
	}
	var result Booking
	err := WithCurrent(ctx, s.db, s.now, func(conn *sql.Conn, now time.Time) error {
		b, err := s.load(ctx, conn, actor, id, now)
		if err != nil {
			return err
		}
		role := b.roleOf(actor)
		if payment && role == Buyer && b.paidAt != nil {
			result = b
			return nil
		}
		if b.Version != revision {
			return ErrVersionConflict
		}
		if err = apply(conn, b, role, now); err != nil {
			return err
		}
		result, err = s.load(ctx, conn, actor, id, now)
		return err
	})
	return result, err
}

func (b Booking) advance(ctx context.Context, conn calendar.Executor, state Status, deadline *time.Time, now time.Time) error {
	var due *int64
	if deadline != nil {
		due = new(deadline.UnixMicro())
	}
	return oneRow(conn.ExecContext(ctx, `UPDATE bookings SET state=?,next_deadline_at=?,revision=revision+1,updated_at=? WHERE id=?`, state, due, now.UnixMicro(), b.ID))
}

func (s *Service) ConfirmPayment(ctx context.Context, actor, id, revision int64) (Booking, error) {
	return s.modify(ctx, actor, id, revision, true, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		if role != Buyer {
			return ErrForbidden
		}
		if b.Status != AwaitingPayment {
			return ErrInvalidBookingState
		}
		if err := bookingroom.OpenDiscussion(ctx, conn, id, b.BuyerID, b.SellerID, now); err != nil {
			return err
		}
		return oneRow(conn.ExecContext(ctx, `UPDATE bookings SET state='paid',paid_at=?,next_deadline_at=?,updated_at=?,revision=revision+1 WHERE id=?`,
			now.UnixMicro(), b.LatestOffer.EndAt.Add(48*time.Hour).UnixMicro(), now.UnixMicro(), id))
	})
}

func (b Booking) canCancel(role Role, now time.Time) error {
	return cancellationAllowed(role, b.Status, b.LatestOffer.StartAt, now)
}

func BuyerCanCancel(state Status, start, now time.Time) bool {
	return cancellationAllowed(Buyer, state, start, now) == nil
}

func cancellationAllowed(role Role, state Status, start, now time.Time) error {
	switch state {
	case Negotiating, AwaitingPayment:
		return nil
	case Paid, Disputed:
		if role == Buyer && (state == Disputed || !now.Before(start.Add(-24*time.Hour))) {
			return ErrCancelDeadlinePassed
		}
		return nil
	default:
		return ErrInvalidBookingState
	}
}

func (s *Service) Cancel(ctx context.Context, actor, id, revision int64) (Booking, error) {
	return s.change(ctx, actor, id, revision, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		if err := b.canCancel(role, now); err != nil {
			return err
		}
		return cancelBooking(ctx, conn, b.ID, b.FinalVersionNo != nil, role, "party_cancelled", now)
	})
}

func cancelBooking(ctx context.Context, conn *sql.Conn, id int64, hasEvents bool, by Role, reason string, at time.Time) error {
	if hasEvents {
		_, err := conn.ExecContext(ctx, `INSERT INTO booking_settlements(booking_id,basis,buyer_refund_cents)
          SELECT b.id,'cancel_refund',v.total_price_cents FROM bookings b JOIN booking_contract_versions v ON v.booking_id=b.id AND v.version_no=b.final_version_no WHERE b.id=? AND b.paid_at IS NOT NULL`, id)
		if err != nil {
			return err
		}
		if err := calendar.DeleteBookingEvents(ctx, conn, id); err != nil {
			return err
		}
	}
	return oneRow(conn.ExecContext(ctx, `UPDATE bookings SET state='cancelled',next_deadline_at=NULL,ended_at=?1,updated_at=?1,cancelled_by=?2,cancel_reason=?3,revision=revision+1 WHERE id=?4`, at.UnixMicro(), by, reason, id))
}

func CancelFromRequest(ctx context.Context, conn *sql.Conn, requestID, bookingID int64, includePaid bool, now time.Time) error {
	var finalized bool
	var state Status
	var start int64
	err := conn.QueryRowContext(ctx, `SELECT b.state,b.final_version_no IS NOT NULL,o.start_at FROM bookings b `+negotiation.LatestOfferJoin+`
		WHERE b.id=? AND b.buy_request_id=?`, bookingID, requestID).Scan(&state, &finalized, &start)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidBookingState
	}
	if err != nil {
		return err
	}
	if !includePaid && state != Negotiating && state != AwaitingPayment {
		return ErrInvalidBookingState
	}
	if err = cancellationAllowed(Buyer, state, time.Unix(start, 0), now); err != nil {
		return err
	}
	return cancelBooking(ctx, conn, bookingID, finalized, Buyer, "party_cancelled", now)
}
