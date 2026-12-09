package trademanagement

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
)

var ErrRevisionConflict = errors.New("buy request revision conflict")

func (s *Service) UpdateMatching(ctx context.Context, viewer, id, revision int64, stop bool, cancelIDs []int64) (Detail, error) {
	return s.changeMatching(ctx, viewer, id, revision, stop, false, cancelIDs)
}

func (s *Service) CancelRequest(ctx context.Context, viewer, id, revision int64, cancelIDs []int64) (Detail, error) {
	return s.changeMatching(ctx, viewer, id, revision, true, true, cancelIDs)
}

func (s *Service) changeMatching(ctx context.Context, viewer, id, revision int64, stop, cancelRequest bool, cancelIDs []int64) (Detail, error) {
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
		if d.BuyRequest.Revision != revision || d.BuyRequest.Group == "ended" {
			return ErrRevisionConflict
		}
		if !cancelRequest && (d.BuyRequest.Target != nil || (stop && !d.Actions.CanStopMatching)) {
			return ErrRevisionConflict
		}
		if cancelRequest && d.BuyRequest.Target != nil && len(cancelIDs) != d.Matching.SlotsUsed {
			return ErrRevisionConflict
		}
		for _, bid := range cancelIDs {
			if !slices.Contains(d.Actions.CancelableBookingIDs, bid) {
				return ErrRevisionConflict
			}
			if err := booking.CancelFromRequest(ctx, conn, id, bid, cancelRequest, now); err != nil {
				if errors.Is(err, booking.ErrInvalidBookingState) || errors.Is(err, booking.ErrCancelDeadlinePassed) {
					return ErrRevisionConflict
				}
				return err
			}
		}
		if cancelRequest && len(cancelIDs) == d.Matching.SlotsUsed {
			_, err = conn.ExecContext(ctx, `UPDATE buy_request_publications SET matching_closed_at=coalesce(matching_closed_at,?2),
				matching_close_reason='cancelled',ended_at=?2,end_stage=?3,end_reason='buyer_cancelled',
				revision=revision+1,updated_at=max(updated_at,?2) WHERE buy_request_id=?1`, id, now.Unix(), d.Progress.Stage)
			if err != nil {
				return err
			}
		} else if stop {
			if err := buyrequest.StopMatching(ctx, conn, id, now); err != nil {
				return err
			}
		}
		result, err = readRequestDetail(ctx, conn, viewer, id, now)
		return err
	})
	return result, err
}

func (s *Service) Reissue(ctx context.Context, buyer, source int64, key string) (int64, bool, error) {
	if strings.TrimSpace(key) == "" {
		return 0, false, ErrInvalid
	}
	var id int64
	var created bool
	err := booking.WithCurrent(ctx, s.db, s.now, func(conn *sql.Conn, now time.Time) error {
		d, err := readRequestDetail(ctx, conn, buyer, source, now)
		if err != nil {
			return err
		}
		if !d.Actions.CanReissue {
			return ErrRevisionConflict
		}
		id, created, err = buyrequest.CopyForReissue(ctx, conn, buyer, source, key, now)
		return err
	})
	return id, created, err
}
