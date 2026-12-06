package booking

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation/discussion"
	"time-trading-server/internal/sqlite"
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

func (s *Service) write(ctx context.Context, apply func(*sql.Conn, time.Time) (Booking, error)) (Booking, error) {
	var b Booking
	err := sqlite.WithWrite(ctx, s.db, func(conn *sql.Conn) error {
		var err error
		b, err = apply(conn, s.now())
		return err
	})
	if err != nil {
		return Booking{}, err
	}
	return b, nil
}

func (s *Service) checkSellerConflict(ctx context.Context, conn *sql.Conn, sellerID int64, role Role, slot calendar.Slot, now time.Time) error {
	busy, err := s.calendars.HasEventConflict(ctx, conn, sellerID, slot, now)
	if err != nil || !busy {
		return err
	}
	if role == Seller {
		return ErrSellerCalendarConflict
	}
	return ErrSlotUnavailable
}

func (s *Service) checkEventConflicts(ctx context.Context, conn *sql.Conn, b Summary, role Role, slot calendar.Slot, now time.Time) error {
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

func (s *Service) prepareOfferSlot(ctx context.Context, conn *sql.Conn, b Booking, role Role, slot calendar.Slot, now time.Time) error {
	cutoff := calendar.CeilToMinute(now)
	if slot.StartAt.Before(cutoff) {
		return ErrInvalidRequest
	}
	if role == Seller {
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

func insertOffer(ctx context.Context, conn *sql.Conn, id int64, o Offer) error {
	return oneRow(conn.ExecContext(ctx, `INSERT INTO booking_contract_versions
        (booking_id,version_no,proposed_by,start_at,end_at,total_price_cents,hourly_rate_cents,title,created_at,details,meeting_mode,location,attachments)
        SELECT b.id,?2,?3,?4,?5,?6,?7,?8,?9,coalesce(v.details,r.details),coalesce(v.meeting_mode,r.meeting_mode),
            coalesce(v.location,r.location),coalesce(v.attachments,r.attachments)
        FROM bookings b JOIN buy_requests r ON r.id=b.buy_request_id LEFT JOIN booking_contract_versions v
            ON v.booking_id=b.id AND v.version_no=?2-1 WHERE b.id=?1`, id, o.OfferNo, o.ProposerRole, o.StartAt.Unix(),
		o.EndAt.Unix(), o.PriceCents, o.PriceCents*3600/(o.EndAt.Unix()-o.StartAt.Unix()), o.Title, o.CreatedAt.Unix()))
}

func acceptVersion(ctx context.Context, conn *sql.Conn, b Booking, role Role, now time.Time) error {
	return oneRow(conn.ExecContext(ctx, `INSERT INTO booking_contract_acceptances(booking_id,version_no,role,accepted_at) VALUES (?,?,?,?)`,
		b.ID, b.LatestOffer.OfferNo, role, now.UnixMicro()))
}

func checkSource(ctx context.Context, conn *sql.Conn, buyer int64, in Input, now time.Time) error {
	var target *int64
	var open bool
	var used int
	err := conn.QueryRowContext(ctx, `SELECT r.target_user_id,
        p.matching_closed_at IS NULL AND p.ended_at IS NULL AND p.published_at<=? AND p.matching_deadline_at>?,
        (SELECT count(*) FROM bookings WHERE buy_request_id=r.id AND status NOT IN ('cancelled','rejected'))
        FROM buy_request_publications p JOIN buy_requests r ON r.id=p.buy_request_id WHERE r.id=? AND r.buyer_id=?`,
		now.Unix(), now.Unix(), in.BuyRequestID, buyer).Scan(&target, &open, &used)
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
	if used >= 3 {
		return ErrSourceFull
	}
	return nil
}

func (s *Service) Create(ctx context.Context, buyerID int64, in Input) (Booking, error) {
	in, err := in.normalize(buyerID)
	if err != nil {
		return Booking{}, err
	}
	return s.write(ctx, func(conn *sql.Conn, now time.Time) (Booking, error) {
		if err := expireDuePayments(ctx, conn, now); err != nil {
			return Booking{}, err
		}
		if err := checkSource(ctx, conn, buyerID, in, now); err != nil {
			return Booking{}, err
		}
		b := Booking{Summary: Summary{BuyRequestID: in.BuyRequestID, BuyerID: buyerID, SellerID: in.SellerID}}
		if err := s.prepareOfferSlot(ctx, conn, b, Buyer, in.Slot, now); err != nil {
			return Booking{}, err
		}
		err := conn.QueryRowContext(ctx, `
			INSERT INTO bookings (buy_request_id, seller_id, status, version, created_at, updated_at)
			VALUES (?, ?, 'pending', 1, ?, ?) RETURNING id`, in.BuyRequestID, in.SellerID, now.Unix(), now.Unix()).Scan(&b.ID)
		if err != nil {
			return Booking{}, err
		}
		first := Offer{OfferNo: 1, ProposerRole: Broker, Terms: in.Terms, CreatedAt: now}
		if err := insertOffer(ctx, conn, b.ID, first); err != nil {
			return Booking{}, err
		}
		return participantBooking(ctx, conn, buyerID, b.ID)
	})
}

func (s *Service) change(ctx context.Context, actorID, id, expectedVersion int64, next Status,
	apply func(*sql.Conn, Booking, Role, time.Time) error) (Booking, error) {
	return s.write(ctx, func(conn *sql.Conn, now time.Time) (Booking, error) {
		b, err := participantBooking(ctx, conn, actorID, id)
		if err != nil {
			return Booking{}, err
		}
		if expectedVersion < 1 {
			return Booking{}, ErrInvalidRequest
		}
		if next == Accepted && b.Status == Accepted && actorID == b.BuyerID &&
			(expectedVersion == b.Version-1 || expectedVersion == b.Version) {
			return b, nil
		}
		if b.Version != expectedVersion {
			return Booking{}, ErrVersionConflict
		}
		if err := apply(conn, b, b.roleOf(actorID), now); err != nil {
			return Booking{}, err
		}
		if next == AwaitingPayment {
			role := b.roleOf(actorID)
			if err := acceptVersion(ctx, conn, b, role, now); err != nil {
				return Booking{}, err
			}
			if !b.BuyerAccepted && !b.SellerAccepted {
				next = Pending
			}
		}
		var paymentDue *int64
		if next == AwaitingPayment {
			paymentDue = new(min(now.Add(24*time.Hour).UnixMicro(), b.LatestOffer.StartAt.UnixMicro()))
		}
		var chatID *int64
		if next == Accepted {
			id, err := discussion.Create(ctx, conn, b.BuyerID, b.SellerID, now)
			if err != nil {
				return Booking{}, err
			}
			chatID = &id
		}
		err = oneRow(conn.ExecContext(ctx, `UPDATE bookings SET status=?1,payment_due_at=?2,version=version+1,updated_at=?3,
            final_version_no=CASE WHEN ?1='awaiting_payment' THEN ?5 ELSE final_version_no END,
            chat_conversation_id=coalesce(?7,chat_conversation_id),
            paid_at=CASE WHEN ?1='accepted' THEN ?3 ELSE paid_at END,
            ended_at=CASE WHEN ?1 IN ('rejected','cancelled') THEN ?3 ELSE ended_at END,
            cancelled_by=CASE WHEN ?1 IN ('rejected','cancelled') THEN ?6 ELSE cancelled_by END,
            cancel_reason=CASE WHEN ?1 IN ('rejected','cancelled') THEN 'party_cancelled' ELSE cancel_reason END WHERE id=?4`,
			next, paymentDue, now.Unix(), id, b.LatestOffer.OfferNo, b.roleOf(actorID), chatID))
		if err != nil {
			return Booking{}, err
		}
		return participantBooking(ctx, conn, actorID, id)
	})
}

func (s *Service) AddOffer(ctx context.Context, actorID, id, expectedVersion int64, terms Terms) (Booking, error) {
	return s.change(ctx, actorID, id, expectedVersion, Pending, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		if b.Status != Pending {
			return ErrInvalidBookingState
		}
		used := b.OffersUsed.Buyer
		if role == Seller {
			used = b.OffersUsed.Seller
		}
		if used >= maxOffersPerRole {
			return ErrOfferLimitReached
		}
		terms, err := terms.normalize()
		if err != nil {
			return err
		}
		if terms == b.LatestOffer.Terms {
			return ErrOfferUnchanged
		}
		if err := s.prepareOfferSlot(ctx, conn, b, role, terms.Slot, now); err != nil {
			return err
		}
		o := Offer{OfferNo: b.LatestOffer.OfferNo + 1, ProposerRole: role, ProposerNo: used + 1, Terms: terms, CreatedAt: now}
		if err := insertOffer(ctx, conn, id, o); err != nil {
			return err
		}
		b.LatestOffer = o
		return acceptVersion(ctx, conn, b, role, now)
	})
}

func (s *Service) Accept(ctx context.Context, actorID, id, expectedVersion int64) (Booking, error) {
	return s.transition(ctx, actorID, id, expectedVersion, AwaitingPayment)
}

func (s *Service) ConfirmPayment(ctx context.Context, actorID, id, expectedVersion int64) (Booking, error) {
	return s.transition(ctx, actorID, id, expectedVersion, Accepted)
}

func (s *Service) Reject(ctx context.Context, actorID, id, expectedVersion int64) (Booking, error) {
	return s.transition(ctx, actorID, id, expectedVersion, Rejected)
}

func (s *Service) Cancel(ctx context.Context, actorID, id, expectedVersion int64) (Booking, error) {
	return s.transition(ctx, actorID, id, expectedVersion, Cancelled)
}

func (s *Service) transition(ctx context.Context, actorID, id, expectedVersion int64, next Status) (Booking, error) {
	return s.change(ctx, actorID, id, expectedVersion, next, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		if err := b.allowTransition(role, next, now); err != nil {
			return err
		}
		switch next {
		case AwaitingPayment:
			o := b.LatestOffer
			if err := s.checkEventConflicts(ctx, conn, b.Summary, role, o.Slot, now); err != nil {
				return err
			}
			if role == Seller {
				if err := s.calendars.EnsureAvailability(ctx, conn, b.SellerID, o.Slot, now); err != nil {
					return err
				}
			}
			if !b.BuyerAccepted && !b.SellerAccepted {
				return nil
			}
			return s.calendars.CreateBookingEvents(ctx, conn, id, b.BuyerID, b.SellerID, o.Title, o.Slot, now)
		case Cancelled:
			return calendar.DeleteBookingEvents(ctx, conn, id)
		}
		return nil
	})
}
