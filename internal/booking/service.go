package booking

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"time"

	"time-trading-server/internal/calendar"
)

type Service struct {
	db        *sql.DB
	calendars *calendar.Service
	now       func() time.Time
}

func NewService(db *sql.DB, calendars *calendar.Service) *Service {
	return &Service{db: db, calendars: calendars, now: time.Now}
}

func discardConn(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}

func (s *Service) write(ctx context.Context, apply func(*sql.Conn, time.Time) (Booking, error)) (Booking, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return Booking{}, err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		discardConn(conn)
		return Booking{}, err
	}
	cleanup := context.WithoutCancel(ctx)
	committed := false
	defer func() {
		if !committed {
			if _, err := conn.ExecContext(cleanup, "ROLLBACK"); err != nil {
				discardConn(conn)
			}
		}
	}()

	b, err := apply(conn, s.now())
	if err != nil {
		return Booking{}, err
	}
	if err := ctx.Err(); err != nil {
		return Booking{}, err
	}
	if _, err := conn.ExecContext(cleanup, "COMMIT"); err != nil {
		return Booking{}, err
	}
	committed = true
	return b, nil
}

func (s *Service) checkSellerConflict(ctx context.Context, conn *sql.Conn, sellerID int64, role Role, slot calendar.Slot) error {
	busy, err := s.calendars.HasEventConflict(ctx, conn, sellerID, slot)
	if err != nil || !busy {
		return err
	}
	if role == Seller {
		return ErrSellerCalendarConflict
	}
	return ErrSlotUnavailable
}

func (s *Service) checkEventConflicts(ctx context.Context, conn *sql.Conn, b Summary, role Role, slot calendar.Slot) error {
	if err := s.checkSellerConflict(ctx, conn, b.SellerID, role, slot); err != nil {
		return err
	}
	busy, err := s.calendars.HasEventConflict(ctx, conn, b.BuyerID, slot)
	if err != nil {
		return err
	}
	if busy {
		return ErrBuyerCalendarConflict
	}
	return nil
}

func (s *Service) prepareOfferSlot(ctx context.Context, conn *sql.Conn, b Booking, role Role, slot calendar.Slot, now time.Time) error {
	cutoff := calendar.CeilToQuarterHour(now)
	if slot.StartAt.Before(cutoff) {
		return ErrInvalidRequest
	}
	var overlap bool
	err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM bookings b`+latestOfferJoin+`
		WHERE b.buyer_id = ? AND b.seller_id = ? AND b.status = 'pending' AND b.id <> ?
		  AND o.start_at >= ? AND o.start_at < ? AND o.end_at > ?)`,
		b.BuyerID, b.SellerID, b.ID, cutoff.Unix(), slot.EndAt.Unix(), slot.StartAt.Unix()).Scan(&overlap)
	if err != nil {
		return err
	}
	if overlap {
		return ErrPendingBookingConflict
	}
	if role == Seller {
		return s.calendars.EnsureAvailability(ctx, conn, b.SellerID, slot, now)
	}
	if b.continuesSellerSlot(slot) {
		return nil
	}
	covered, err := s.calendars.CoversAvailability(ctx, conn, b.SellerID, slot)
	if err != nil {
		return err
	}
	if !covered {
		return ErrSlotUnavailable
	}
	return s.checkSellerConflict(ctx, conn, b.SellerID, Buyer, slot)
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
	return oneRow(conn.ExecContext(ctx, `
		INSERT INTO booking_offers (booking_id, offer_no, proposer_role, proposer_no, start_at, end_at, price_cents, title, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, o.OfferNo, o.ProposerRole, o.ProposerNo,
		o.StartAt.Unix(), o.EndAt.Unix(), o.PriceCents, o.Title, o.CreatedAt.Unix()))
}

func (s *Service) Create(ctx context.Context, buyerID int64, in Input) (Booking, error) {
	in, err := in.normalize(buyerID)
	if err != nil {
		return Booking{}, err
	}
	return s.write(ctx, func(conn *sql.Conn, now time.Time) (Booking, error) {
		b := Booking{Summary: Summary{BuyerID: buyerID, SellerID: in.SellerID}}
		if err := s.prepareOfferSlot(ctx, conn, b, Buyer, in.Slot, now); err != nil {
			return Booking{}, err
		}
		err := conn.QueryRowContext(ctx, `
			INSERT INTO bookings (buyer_id, seller_id, status, version, created_at, updated_at)
			VALUES (?, ?, 'pending', 1, ?, ?) RETURNING id`, buyerID, in.SellerID, now.Unix(), now.Unix()).Scan(&b.ID)
		if err != nil {
			return Booking{}, err
		}
		first := Offer{OfferNo: 1, ProposerRole: Buyer, ProposerNo: 1, Terms: in.Terms, CreatedAt: now}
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
		if b.Version != expectedVersion {
			return Booking{}, ErrVersionConflict
		}
		if err := apply(conn, b, b.roleOf(actorID), now); err != nil {
			return Booking{}, err
		}
		err = oneRow(conn.ExecContext(ctx, `
			UPDATE bookings SET status = ?, version = version + 1, updated_at = ? WHERE id = ?`, next, now.Unix(), id))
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
		return insertOffer(ctx, conn, id, o)
	})
}

func (s *Service) Accept(ctx context.Context, actorID, id, expectedVersion int64) (Booking, error) {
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
		case Accepted:
			o := b.LatestOffer
			if err := s.checkEventConflicts(ctx, conn, b.Summary, role, o.Slot); err != nil {
				return err
			}
			return s.calendars.CreateBookingEvents(ctx, conn, id, b.BuyerID, b.SellerID, o.Title, o.Slot, now)
		case Cancelled:
			return s.calendars.DeleteBookingEvents(ctx, conn, id)
		}
		return nil
	})
}
