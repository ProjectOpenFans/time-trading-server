package calendar

import (
	"context"
	"database/sql"
	"time"

	"time-trading-server/internal/booking/negotiation"
	"time-trading-server/internal/sqlite"
)

type BoundBookingsError struct {
	Bookings []negotiation.Binding
}

func (e *BoundBookingsError) Error() string {
	return "calendar edit would close time bound to a pending booking"
}

func (s *Service) editSchedule(ctx context.Context, userID int64, canCloseTime bool, apply func(Executor) error) error {
	return sqlite.WithWrite(ctx, s.db, func(tx *sql.Conn) error {
		if canCloseTime {
			return protectBookingSlots(ctx, tx, userID, s.now(), func() error { return apply(tx) })
		}
		return apply(tx)
	})
}

func protectBookingSlots(ctx context.Context, tx Executor, sellerID int64, now time.Time, edit func() error) error {
	bindings, err := negotiation.SellerBindings(ctx, tx, sellerID, now)
	if err != nil {
		return err
	}
	if len(bindings) == 0 {
		return edit()
	}
	before, err := ReadRules(ctx, tx, sellerID, nil)
	if err != nil {
		return err
	}
	if err := edit(); err != nil {
		return err
	}
	after, err := ReadRules(ctx, tx, sellerID, nil)
	if err != nil {
		return err
	}
	var conflicts []negotiation.Binding
	lostCoverage := make(map[Slot]bool)
	for _, b := range bindings {
		slot := Slot{b.StartAt, b.EndAt}
		lost, checked := lostCoverage[slot]
		if !checked {
			lost = len(subtractSlots(before.coverage(slot), after.coverage(slot))) > 0
			lostCoverage[slot] = lost
		}
		if lost {
			conflicts = append(conflicts, b)
		}
	}
	if len(conflicts) > 0 {
		return &BoundBookingsError{Bookings: conflicts}
	}
	return nil
}
