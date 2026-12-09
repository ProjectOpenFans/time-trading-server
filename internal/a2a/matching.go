package a2a

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
)

type scanCandidate struct {
	candidate
	snapshot string
}

func roundWindows(windows []calendar.Slot, round string, started int64) []calendar.Slot {
	if round == "initial" || round == "" {
		return windows
	}
	first := time.Unix(started, 0).Truncate(time.Minute).Add(24 * time.Hour)
	for i, window := range windows {
		if !window.StartAt.Before(first) {
			return windows[i:]
		}
	}
	return nil
}

func (w *Worker) pool(ctx context.Context, scan matchScan) (orderMaterials, []scanCandidate, error) {
	tx, err := w.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return orderMaterials{}, nil, err
	}
	defer tx.Rollback()
	order, err := readOrder(ctx, tx, scan.buyer, scan.request, scan.dialogue)
	if err != nil {
		return order, nil, err
	}
	order.request.Windows = roundWindows(order.request.Windows, scan.round, scan.started)
	if len(order.request.Windows) == 0 {
		return order, nil, tx.Commit()
	}
	rows, err := tx.QueryContext(ctx, `SELECT l.user_id,coalesce(c.state,''),coalesce(c.what,''),coalesce(c.why,''),coalesce(c.material_hash,'')
		FROM seller_listings l LEFT JOIN matching_candidates c ON c.buy_request_id=?1 AND c.seller_id=l.user_id
		WHERE l.user_id!=?2 AND (?3 IS NULL OR l.user_id=?3)
		AND (c.state IS NULL OR c.state IN ('no_slots','failed','passed'))
		AND NOT EXISTS (SELECT 1 FROM bookings WHERE buy_request_id=?1 AND seller_id=l.user_id)
		ORDER BY l.user_id`, scan.request, scan.buyer, scan.seller)
	if err != nil {
		return order, nil, err
	}
	defer rows.Close()
	var pool []scanCandidate
	for rows.Next() {
		var c scanCandidate
		if err := rows.Scan(&c.id, &c.state, &c.what, &c.why, &c.snapshot); err != nil {
			return order, nil, err
		}
		pool = append(pool, c)
	}
	if err := rows.Err(); err != nil {
		return order, nil, err
	}
	return order, pool, tx.Commit()
}

func (w *Worker) checkCandidate(ctx context.Context, scan matchScan, order orderMaterials, brief matchBrief, client *agent.Client, c *scanCandidate) error {
	tx, err := w.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := w.now()
	if err := scan.active(ctx, tx, now); err != nil {
		return err
	}
	slots, err := pairSlots(ctx, tx, scan.buyer, c.id, order.request.Windows, now)
	if err != nil {
		return err
	}
	if len(slots) == 0 {
		if err := tx.Commit(); err != nil {
			return err
		}
		if c.state == "failed" {
			return nil
		}
		c.state, c.what, c.why = "no_slots", "", ""
		return w.storeCandidate(ctx, scan, c.candidate, "")
	}
	seller, listed, err := person(ctx, tx, c.id, "服务提供者")
	if err != nil {
		return err
	}
	if !listed {
		c.state = "unlisted"
		return tx.Commit()
	}
	c.person = seller
	terms, err := sellerTerms(ctx, tx, c.id, listed, now)
	if err != nil {
		return err
	}
	c.private, err = object(terms)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal([]any{order.buyer, order.request.Windows, seller, terms, slots})
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	hash := sha256.Sum256(encoded)
	snapshot := hex.EncodeToString(hash[:])
	if c.state == "passed" && c.snapshot == snapshot {
		return nil
	}
	c.what, c.why = "", ""
	if err = c.evaluate(ctx, client, brief, terms.Preferences, slots); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.state = "failed"
		log.Printf("matching request=%d seller=%d evaluation failed (%T)", scan.request, c.id, err)
	}
	return w.storeCandidate(ctx, scan, c.candidate, snapshot)
}

func (w *Worker) scan(ctx context.Context, scan matchScan) error {
	order, pool, err := w.pool(ctx, scan)
	if err != nil {
		return err
	}
	brief, err := makeMatchBrief(scan.request, order, w.now())
	if err != nil {
		return err
	}
	var client *agent.Client
	if w.runtime != nil {
		client = w.runtime.ForActor(agent.Actor{})
	}
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	indexes := make(chan int, len(pool))
	for i := range pool {
		indexes <- i
	}
	close(indexes)
	var workers sync.WaitGroup
	for range min(batchSize, len(pool)) {
		workers.Go(func() {
			for i := range indexes {
				if work.Err() != nil {
					return
				}
				if err := w.checkCandidate(work, scan, order, brief, client, &pool[i]); err != nil {
					cancel(err)
					return
				}
			}
		})
	}
	workers.Wait()
	if err := context.Cause(work); err != nil {
		return err
	}
	var passed []candidate
	for _, c := range pool {
		if c.state == "passed" {
			passed = append(passed, c.candidate)
		}
	}
	if err := scan.active(ctx, w.db, w.now()); err != nil {
		return err
	}
	ordered, err := rankCandidates(ctx, client, brief, order.request, passed)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.Printf("matching request=%d rank failed (%T)", scan.request, err)
		return w.finishScan(ctx, scan, "failed", nil)
	}
	return w.finishScan(ctx, scan, "done", ordered[:min(len(ordered), batchSize)])
}

func (w *Worker) ProcessMatching(ctx context.Context) (bool, error) {
	scan, err := w.claimScan(ctx)
	if err != nil || scan.id == 0 {
		return false, err
	}
	if !w.now().Before(scan.windowEnd) || scan.limit == 0 {
		return true, w.finishScan(ctx, scan, "done", nil)
	}
	until, stop := context.WithTimeout(ctx, scan.windowEnd.Sub(w.now()))
	defer stop()
	work, cancel := context.WithCancelCause(until)
	done := make(chan struct{})
	go func() { defer close(done); w.keepScan(work, scan, cancel) }()
	err = w.scan(work, scan)
	if cause := context.Cause(work); cause != nil {
		err = cause
	}
	cancel(nil)
	<-done
	if err != nil {
		release, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		releaseErr := sqlite.WithWrite(release, w.db, func(conn *sql.Conn) error {
			_, e := conn.ExecContext(release, `UPDATE matching_scans SET state=CASE WHEN ?1>=?2 THEN 'failed' ELSE state END,
				claim=NULL,lease_until=0 WHERE id=?3 AND claim=?4`, w.now().Unix(), scan.windowEnd.Unix(), scan.id, scan.claim)
			if e != nil {
				return e
			}
			return closeCompletedMatching(release, conn, scan.request, w.now())
		})
		if errors.Is(err, errSuperseded) || (errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && !w.now().Before(scan.windowEnd)) {
			err = nil
		}
		err = errors.Join(err, releaseErr)
	}
	return true, err
}
