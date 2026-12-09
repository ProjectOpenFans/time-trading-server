package apiconsole

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
	"time-trading-server/internal/testfixture/brokerdeal"
)

type tradeHistory struct {
	Buyer      string   `json:"buyer"`
	Seller     string   `json:"seller"`
	Title      string   `json:"title"`
	Result     string   `json:"result"`
	PriceCents int64    `json:"price_cents"`
	Window     seedSlot `json:"window"`
	Slot       seedSlot `json:"slot"`
}

func finishHistoricalMatching(ctx context.Context, db *sql.DB, id int64) error {
	return sqlite.WithWrite(ctx, db, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "UPDATE matching_scans SET state='done',started_at=due_at WHERE buy_request_id=? AND state='pending'", id); err != nil {
			return err
		}
		_, err := conn.ExecContext(ctx, `WITH cutoff(at) AS (SELECT max(due_at) FROM matching_scans WHERE buy_request_id=?1 AND seller_id IS NULL)
			UPDATE buy_request_publications SET matching_closed_at=(SELECT at FROM cutoff),matching_close_reason='deadline',
			revision=revision+1,updated_at=max(updated_at,(SELECT at FROM cutoff)) WHERE buy_request_id=?1`, id)
		return err
	})
}

func (h tradeHistory) create(ctx context.Context, db *sql.DB, users map[string]int64, today time.Time) (int64, error) {
	window := h.Window.relativeTo(today)
	when := window.StartAt.AddDate(0, 0, -5)
	clock := func() time.Time { return when }
	calendars := calendar.NewServiceWithClock(db, clock)
	requests := buyrequest.NewServiceWithClock(db, calendars, clock)
	bookings := booking.NewServiceWithClock(db, calendars, clock)
	buyer, seller := users[h.Buyer], users[h.Seller]
	if buyer == 0 || seller == 0 {
		return 0, fmt.Errorf("unknown participants")
	}
	owner := buyrequest.Owner{UserID: buyer}
	r, _, err := requests.Create(ctx, owner, buyrequest.Patch{
		Title: buyrequest.Set(h.Title), Details: buyrequest.Set("就约定的主题进行交流。"), MeetingMode: buyrequest.Set("online"),
		ExpectedTotalPriceCents: buyrequest.Set(&h.PriceCents), TimeWindows: buyrequest.Set([]calendar.Slot{window}),
	})
	if err != nil {
		return 0, err
	}
	if _, err := requests.Publish(ctx, owner, r.ID); err != nil {
		return 0, err
	}
	if h.Result == "no_match" || h.Result == "a2a_failed" {
		state := "no_slots"
		if h.Result == "a2a_failed" {
			state = "failed"
		}
		_, err = db.ExecContext(ctx, `INSERT INTO matching_candidates(buy_request_id,seller_id,state) VALUES(?,?,?)`, r.ID, seller, state)
		return r.ID, err
	}
	slot := h.Slot.relativeTo(today)
	covered, err := calendars.CoversAvailability(ctx, db, seller, slot)
	if err != nil {
		return r.ID, err
	}
	if !covered {
		if _, err := calendars.Create(ctx, seller, calendar.AvailabilityInput{Slot: slot}); err != nil {
			return r.ID, err
		}
	}
	b, err := brokerdeal.Record(ctx, db, bookings, when, buyer, seller, r.ID, slot, h.Title, h.PriceCents)
	if err != nil || h.Result == "negotiating" {
		return r.ID, err
	}
	for _, who := range []int64{buyer, seller} {
		b, err = bookings.Sign(ctx, who, b.ID, b.Version, b.LatestOffer.OfferNo)
		if err != nil {
			return r.ID, err
		}
	}
	b, err = bookings.ConfirmPayment(ctx, buyer, b.ID, b.Version)
	if err != nil {
		return r.ID, err
	}
	if h.Result == "refunded" {
		when = when.Add(24 * time.Hour)
		_, err := bookings.Cancel(ctx, buyer, b.ID, b.Version)
		return r.ID, err
	}
	when = slot.EndAt.Add(time.Minute)
	switch h.Result {
	case "awaiting_release":
		return r.ID, nil
	case "completed":
		_, err = bookings.Complete(ctx, buyer, b.ID, b.Version)
		return r.ID, err
	case "disputed", "countered":
		when = today.Add(-time.Hour)
	case "settled":
	default:
		return r.ID, fmt.Errorf("unknown historical result %q", h.Result)
	}
	b, err = bookings.OpenDispute(ctx, buyer, b.ID, b.Version, "实际服务时长与约定不同", booking.Allocation{BuyerRefundBPS: new(int64(3500))})
	if err != nil || h.Result == "disputed" {
		return r.ID, err
	}
	when = when.Add(time.Minute)
	b, err = bookings.Counter(ctx, seller, b.ID, b.Version, booking.Allocation{BuyerRefundCents: new(h.PriceCents / 4)})
	if err != nil || h.Result == "countered" {
		return r.ID, err
	}
	when = when.Add(time.Minute)
	_, err = bookings.SettleEqually(ctx, buyer, b.ID, b.Version)
	return r.ID, err
}
