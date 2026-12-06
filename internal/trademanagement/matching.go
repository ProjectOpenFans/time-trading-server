package trademanagement

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
)

var ErrRevisionConflict = errors.New("buy request revision conflict")

func (s *Service) UpdateMatching(ctx context.Context, viewer, id, revision int64, stop bool, cancelIDs []int64) (Detail, error) {
	if revision <= 0 || cancelIDs == nil {
		return Detail{}, ErrInvalid
	}
	seen := map[int64]bool{}
	for _, bid := range cancelIDs {
		if bid <= 0 || seen[bid] {
			return Detail{}, ErrInvalid
		}
		seen[bid] = true
	}
	var result Detail
	err := booking.WithCurrent(ctx, s.db, s.now, func(conn *sql.Conn, now time.Time) error {
		d, err := readRequestDetail(ctx, conn, viewer, id, now)
		if err != nil {
			return err
		}
		if d.BuyRequest.Revision != revision || (stop && !d.Actions.CanStopMatching) {
			return ErrRevisionConflict
		}
		for _, bid := range cancelIDs {
			if !slices.Contains(d.Actions.CancelableBookingIDs, bid) {
				return ErrRevisionConflict
			}
			if err := booking.CancelUnpaid(ctx, conn, id, bid, now); err != nil {
				return err
			}
		}
		if stop {
			if err := buyrequest.StopMatching(ctx, conn, id, now); err != nil {
				return err
			}
		}
		result, err = readRequestDetail(ctx, conn, viewer, id, now)
		return err
	})
	return result, err
}
