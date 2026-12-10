package a2a

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
)

const attemptTimeout = 6 * time.Minute
const unavailable Outcome = "a2a_failed"

var errSuperseded = errors.New("a2a task superseded")

type Worker struct {
	db       *sql.DB
	runtime  *agent.Runtime
	bookings *booking.Service
	now      func() time.Time
}

func NewWorker(db *sql.DB, runtime *agent.Runtime, bookings *booking.Service) *Worker {
	return &Worker{db, runtime, bookings, time.Now}
}

type job struct {
	sellerBrief       booking.SellerBrief
	id, buyer, seller int64
	dialogue          json.RawMessage
	attempts          int
	claim             string
	windows           []calendar.Slot
	open              bool
	publicExcerpts    []string
}

func (j job) active(ctx context.Context, q calendar.Executor, now time.Time) error {
	var active bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM a2a_jobs WHERE buy_request_id=? AND seller_id=? AND claim=? AND lease_until>?)`, j.id, j.seller, j.claim, now.Unix()).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return errSuperseded
	}
	return nil
}

func (w *Worker) claim(ctx context.Context) (job, error) {
	var ready bool
	if err := w.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM a2a_jobs WHERE lease_until<=?)", w.now().Unix()).Scan(&ready); err != nil || !ready {
		return job{}, err
	}
	j := job{claim: rand.Text()}
	err := sqlite.WithWrite(ctx, w.db, func(conn *sql.Conn) error {
		now := w.now()
		var dialogue, round string
		var excerpts []byte
		var started int64
		err := conn.QueryRowContext(ctx, `SELECT j.buy_request_id,r.buyer_id,j.seller_id,p.order_dialogue,j.attempts,r.target_user_id IS NULL,coalesce(c.public_excerpts,'[]'),
				coalesce(s.round,''),coalesce(s.started_at,0)
            FROM a2a_jobs j JOIN buy_request_publications p ON p.buy_request_id=j.buy_request_id JOIN buy_requests r ON r.id=j.buy_request_id
			LEFT JOIN matching_scans s ON s.id=j.scan_id
			LEFT JOIN matching_candidates c ON j.scan_id IS NOT NULL AND c.buy_request_id=j.buy_request_id AND c.seller_id=j.seller_id
            WHERE j.lease_until<=?1 AND p.matching_closed_at IS NULL
              AND (SELECT count(*) FROM a2a_jobs active WHERE active.buy_request_id=j.buy_request_id AND active.lease_until>?1)<5
            ORDER BY j.lease_until,j.buy_request_id,j.seller_id LIMIT 1`, now.Unix()).
			Scan(&j.id, &j.buyer, &j.seller, &dialogue, &j.attempts, &j.open, &excerpts, &round, &started)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		j.dialogue = json.RawMessage(dialogue)
		if err := json.Unmarshal(excerpts, &j.publicExcerpts); err != nil {
			return err
		}
		j.windows, err = buyrequest.TimeWindows(ctx, conn, j.id)
		if err != nil {
			return err
		}
		j.windows = roundWindows(j.windows, round, started)
		j.attempts++
		_, err = conn.ExecContext(ctx, "UPDATE a2a_jobs SET attempts=?,claim=?,lease_until=? WHERE buy_request_id=? AND seller_id=?", j.attempts, j.claim, now.Add(attemptTimeout+15*time.Second).Unix(), j.id, j.seller)
		return err
	})
	return j, err
}

func (w *Worker) agree(ctx context.Context, j job, c Contract, turns []Turn) ([]calendar.Slot, error) {
	var changed []calendar.Slot
	err := booking.WithCurrent(ctx, w.db, w.now, func(conn *sql.Conn, now time.Time) error {
		if err := j.active(ctx, conn, now); err != nil {
			return err
		}
		slots, err := pairSlots(ctx, conn, j.buyer, j.seller, j.windows, now)
		if err != nil {
			return err
		}
		if !within(slots, c.Slot) {
			changed = slots
			return nil
		}
		_, err = w.bookings.CreateAgreement(ctx, conn, j.buyer, booking.Agreement{BuyRequestID: j.id, SellerID: j.seller, VersionInput: c.versionInput(), SellerBrief: j.sellerBrief, Transcript: publicMessages(turns)}, now)
		if err != nil || !j.open {
			return err
		}
		return closeCompletedMatching(ctx, conn, j.id, now)
	})
	return changed, err
}

func (w *Worker) end(ctx context.Context, j job, out Outcome, turns []Turn) error {
	return sqlite.WithWrite(ctx, w.db, func(conn *sql.Conn) error {
		now := w.now()
		if err := j.active(ctx, conn, now); err != nil {
			return err
		}
		if j.open {
			state := "declined"
			switch {
			case out == unavailable:
				state = "a2a_failed"
			case out == NoSlots:
				state = "lost_slots"
			case onlyPriceDiffers(turns):
				state = "price"
			}
			if _, err := conn.ExecContext(ctx, "UPDATE matching_candidates SET state=? WHERE buy_request_id=? AND seller_id=? AND state='negotiating'", state, j.id, j.seller); err != nil {
				return err
			}
			_, err := conn.ExecContext(ctx, "DELETE FROM a2a_jobs WHERE buy_request_id=? AND seller_id=? AND claim=?", j.id, j.seller, j.claim)
			if err != nil {
				return err
			}
			return closeCompletedMatching(ctx, conn, j.id, now)
		}
		closeReason, reason := "no_match", "no_deal"
		if out == NoSlots {
			reason = "no_match"
		}
		blocker, suggestion := feedback(out, turns)
		if out == unavailable {
			reason = string(unavailable)
			closeReason = reason
			blocker = "系统未能完成本次协商。"
			suggestion = "请稍后重新发起委托。"
		}
		_, err := conn.ExecContext(ctx, `UPDATE buy_request_publications SET matching_closed_at=?1, matching_close_reason=?6, ended_at=?1,
            end_reason=?2,end_stage='matching',feedback_blocker=?3,feedback_suggestion=?4,revision=revision+1,updated_at=max(updated_at,?1)
            WHERE buy_request_id=?5 AND matching_closed_at IS NULL AND ended_at IS NULL`, now.Unix(), reason, blocker, suggestion, j.id, closeReason)
		return err
	})
}

func (w *Worker) ProcessNext(ctx context.Context) (bool, error) {
	j, err := w.claim(ctx)
	if j.id == 0 || err != nil {
		return false, err
	}
	if j.attempts == 1 {
		call, cancel := context.WithTimeout(ctx, attemptTimeout)
		err = w.negotiate(call, j)
		cancel()
		if err == nil || errors.Is(err, errSuperseded) {
			return true, nil
		}
		log.Printf("a2a request=%d seller=%d interrupted (%T)", j.id, j.seller, err)
	}
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	err = w.end(cleanup, j, unavailable, nil)
	if errors.Is(err, errSuperseded) {
		err = nil
	}
	return true, errors.Join(ctx.Err(), err)
}

func (w *Worker) Run(ctx context.Context) {
	var workers sync.WaitGroup
	for range batchSize {
		workers.Go(func() { workLoop(ctx, "a2a", w.ProcessNext) })
	}
	workers.Go(func() { workLoop(ctx, "matching", w.ProcessMatching) })
	workers.Wait()
}

func workLoop(ctx context.Context, name string, next func(context.Context) (bool, error)) {
	for ctx.Err() == nil {
		worked, err := next(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("%s worker: %v", name, err)
		}
		if worked && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
