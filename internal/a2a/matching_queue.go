package a2a

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
)

const scanLease = 2 * time.Minute

type matchScan struct {
	id, request, buyer int64
	seller             *int64
	dialogue           json.RawMessage
	claim, round       string
	limit              int
	started            int64
	windowEnd          time.Time
}

const dueScan = ` FROM matching_scans s JOIN buy_request_publications p ON p.buy_request_id=s.buy_request_id
	JOIN buy_requests r ON r.id=s.buy_request_id
	WHERE s.state='pending' AND s.due_at<=?1 AND s.lease_until<=?1
	AND p.matching_closed_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM matching_scans other WHERE other.buy_request_id=s.buy_request_id AND other.lease_until>?1)
	AND (s.round='initial' OR NOT EXISTS (SELECT 1 FROM a2a_jobs j JOIN matching_scans first ON first.id=j.scan_id
		WHERE j.buy_request_id=s.buy_request_id AND first.round='initial'))
	ORDER BY s.due_at,s.id LIMIT 1`

func (w *Worker) claimScan(ctx context.Context) (matchScan, error) {
	var ready bool
	if err := w.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM matching_scans WHERE state='pending' AND due_at<=?1 AND lease_until<=?1)`, w.now().Unix()).Scan(&ready); err != nil || !ready {
		return matchScan{}, err
	}
	var scan matchScan
	err := booking.WithCurrent(ctx, w.db, w.now, func(conn *sql.Conn, now time.Time) error {
		_, err := conn.ExecContext(ctx, `UPDATE matching_scans AS s SET state='expired',claim=NULL,lease_until=0
			WHERE state='pending' AND started_at IS NULL AND round IN ('reverse','followup') AND EXISTS
			(SELECT 1 FROM matching_scans f WHERE f.buy_request_id=s.buy_request_id AND f.round='final' AND f.due_at<=?)`, now.Unix())
		if err != nil {
			return err
		}
		var windowEnd int64
		var dialogue string
		err = conn.QueryRowContext(ctx, `SELECT s.id,s.buy_request_id,r.buyer_id,s.seller_id,p.order_dialogue,s.round,
			(SELECT max(end_at) FROM buy_request_time_windows WHERE buy_request_id=r.id),coalesce(s.started_at,?1),
			coalesce(s.release_limit,CASE s.round WHEN 'initial' THEN 5 ELSE max(0,3-
				(SELECT count(*) FROM bookings b WHERE b.buy_request_id=r.id AND b.state!='cancelled')) END)`+dueScan, now.Unix()).
			Scan(&scan.id, &scan.request, &scan.buyer, &scan.seller, &dialogue, &scan.round, &windowEnd, &scan.started, &scan.limit)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		scan.dialogue = json.RawMessage(dialogue)
		scan.windowEnd = time.Unix(windowEnd, 0)
		scan.claim = rand.Text()
		_, err = conn.ExecContext(ctx, "UPDATE matching_scans SET claim=?,lease_until=?,started_at=?,release_limit=? WHERE id=?", scan.claim, now.Add(scanLease).Unix(), scan.started, scan.limit, scan.id)
		return err
	})
	return scan, err
}

func (scan matchScan) active(ctx context.Context, conn calendar.Executor, now time.Time) error {
	var current bool
	err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM matching_scans WHERE id=? AND claim=? AND lease_until>? AND state='pending')", scan.id, scan.claim, now.Unix()).Scan(&current)
	if err != nil {
		return err
	}
	if !current {
		return errSuperseded
	}
	return nil
}

func (w *Worker) keepScan(ctx context.Context, scan matchScan, cancel context.CancelCauseFunc) {
	ticker := time.NewTicker(scanLease / 3)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := w.now()
			result, err := w.db.ExecContext(ctx, "UPDATE matching_scans SET lease_until=? WHERE id=? AND claim=? AND lease_until>?", now.Add(scanLease).Unix(), scan.id, scan.claim, now.Unix())
			if err == nil {
				var n int64
				n, err = result.RowsAffected()
				if err == nil && n == 0 {
					err = errSuperseded
				}
			}
			if err != nil {
				cancel(err)
				return
			}
		}
	}
}

func (w *Worker) storeCandidate(ctx context.Context, scan matchScan, c candidate, materialHash string) error {
	excerpts, err := json.Marshal(c.person.verifiedExcerpts(c.basis))
	if err != nil {
		return err
	}
	return sqlite.WithWrite(ctx, w.db, func(conn *sql.Conn) error {
		if err := scan.active(ctx, conn, w.now()); err != nil {
			return err
		}
		if !w.now().Before(scan.windowEnd) {
			return context.DeadlineExceeded
		}
		_, err := conn.ExecContext(ctx, `INSERT INTO matching_candidates(buy_request_id,seller_id,state,what,why,public_excerpts,material_hash) VALUES(?,?,?,?,?,?,?)
			ON CONFLICT(buy_request_id,seller_id) DO UPDATE SET state=excluded.state,what=excluded.what,why=excluded.why,public_excerpts=excluded.public_excerpts,material_hash=excluded.material_hash
			WHERE matching_candidates.state IN ('no_slots','failed','passed')`, scan.request, c.id, c.state, c.what, c.why, string(excerpts), materialHash)
		return err
	})
}

func (w *Worker) finishScan(ctx context.Context, scan matchScan, state string, chosen []candidate) error {
	return sqlite.WithWrite(ctx, w.db, func(conn *sql.Conn) error {
		if err := scan.active(ctx, conn, w.now()); err != nil {
			return err
		}
		if !w.now().Before(scan.windowEnd) {
			chosen = nil
			state = "expired"
		}
		for _, c := range chosen {
			result, err := conn.ExecContext(ctx, `UPDATE matching_candidates SET state='negotiating' WHERE buy_request_id=?1 AND seller_id=?2 AND state='passed'
				AND NOT EXISTS (SELECT 1 FROM bookings WHERE buy_request_id=?1 AND seller_id=?2)
				AND EXISTS (SELECT 1 FROM seller_listings WHERE user_id=?2)
				AND (SELECT count(*) FROM bookings WHERE buy_request_id=?1 AND state!='cancelled') < CASE ?3 WHEN 'initial' THEN 5 ELSE 3 END`, scan.request, c.id, scan.round)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			if _, err = conn.ExecContext(ctx, "INSERT INTO a2a_jobs(buy_request_id,seller_id,scan_id) VALUES(?,?,?)", scan.request, c.id, scan.id); err != nil {
				return err
			}
		}
		_, err := conn.ExecContext(ctx, "UPDATE matching_scans SET state=?,claim=NULL,lease_until=0 WHERE id=? AND claim=?", state, scan.id, scan.claim)
		if err != nil {
			return err
		}
		return closeCompletedMatching(ctx, conn, scan.request, w.now())
	})
}

func closeCompletedMatching(ctx context.Context, conn *sql.Conn, request int64, now time.Time) error {
	_, err := conn.ExecContext(ctx, `UPDATE buy_request_publications SET matching_closed_at=?2,matching_close_reason='deadline',
		revision=revision+1,updated_at=max(updated_at,?2) WHERE buy_request_id=?1 AND matching_closed_at IS NULL
		AND EXISTS(SELECT 1 FROM matching_scans WHERE buy_request_id=?1 AND round='initial')
		AND NOT EXISTS(SELECT 1 FROM matching_scans WHERE buy_request_id=?1 AND state='pending' AND (round!='reverse' OR claim IS NOT NULL))
		AND NOT EXISTS(SELECT 1 FROM a2a_jobs WHERE buy_request_id=?1)`, request, now.Unix())
	return err
}
