package apiconsole

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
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

func (h tradeHistory) create(ctx context.Context, db *sql.DB, users map[string]int64, today time.Time) error {
	window := h.Window.relativeTo(today)
	when := window.StartAt.AddDate(0, 0, -5)
	clock := func() time.Time { return when }
	calendars := calendar.NewServiceWithClock(db, clock)
	requests := buyrequest.NewServiceWithClock(db, calendars, clock)
	bookings := booking.NewServiceWithClock(db, calendars, clock)
	buyer, seller := users[h.Buyer], users[h.Seller]
	if buyer == 0 || (h.Result != "no_match" && seller == 0) {
		return fmt.Errorf("unknown participants")
	}
	owner := buyrequest.Owner{UserID: buyer}
	r, _, err := requests.Create(ctx, owner, buyrequest.Patch{
		Title: buyrequest.Set(h.Title), Details: buyrequest.Set("就约定的主题进行交流。"), MeetingMode: buyrequest.Set("online"),
		ExpectedTotalPriceCents: buyrequest.Set(&h.PriceCents), TimeWindows: buyrequest.Set([]calendar.Slot{window}),
	})
	if err != nil {
		return err
	}
	if _, err := requests.Publish(ctx, owner, r.ID); err != nil {
		return err
	}
	if h.Result == "no_match" {
		_, err := db.ExecContext(ctx, `UPDATE buy_request_publications SET feedback_blocker=?,feedback_suggestion=? WHERE buy_request_id=?`,
			"候选时段内没有合适的人选", "可以增加一个周末时段", r.ID)
		return err
	}
	slot := h.Slot.relativeTo(today)
	covered, err := calendars.CoversAvailability(ctx, db, seller, slot)
	if err != nil {
		return err
	}
	if !covered {
		if _, err := calendars.Create(ctx, seller, calendar.AvailabilityInput{Slot: slot}); err != nil {
			return err
		}
	}
	b, err := bookings.Create(ctx, buyer, booking.Input{BuyRequestID: r.ID, SellerID: seller, Terms: booking.Terms{Slot: slot, Title: h.Title, PriceCents: h.PriceCents}})
	if err != nil || h.Result == "negotiating" {
		return err
	}
	for _, who := range []int64{buyer, seller} {
		b, err = bookings.Sign(ctx, who, b.ID, b.Version, b.LatestOffer.OfferNo)
		if err != nil {
			return err
		}
	}
	b, err = bookings.ConfirmPayment(ctx, buyer, b.ID, b.Version)
	if err != nil {
		return err
	}
	if h.Result == "refunded" {
		when = when.Add(24 * time.Hour)
		_, err := bookings.Cancel(ctx, buyer, b.ID, b.Version)
		return err
	}
	when = slot.EndAt.Add(time.Hour)
	switch h.Result {
	case "completed", "settled":
		_, err = db.ExecContext(ctx, `UPDATE bookings SET state=?, next_deadline_at=NULL,ended_at=?,updated_at=?,revision=revision+1 WHERE id=?`, h.Result, when.UnixMicro(), when.UnixMicro(), b.ID)
	case "disputed":
		_, err = db.ExecContext(ctx, `UPDATE bookings SET state='disputed',dispute_awaiting_role='seller',updated_at=?,revision=revision+1 WHERE id=?`, when.UnixMicro(), b.ID)
	default:
		return fmt.Errorf("unknown historical result %q", h.Result)
	}
	return err
}
