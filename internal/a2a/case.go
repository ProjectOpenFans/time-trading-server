package a2a

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
)

type publicRequest struct {
	Kind        string          `json:"kind"`
	Title       string          `json:"title"`
	Details     string          `json:"details"`
	Duration    *int64          `json:"duration_minutes"`
	Rate        *int64          `json:"hourly_rate_cents"`
	Total       *int64          `json:"total_price_cents"`
	Windows     []calendar.Slot `json:"time_windows"`
	MeetingMode string          `json:"meeting_mode"`
	Location    string          `json:"location"`
	Attachments []string        `json:"attachments"`
}

func (r publicRequest) inBeijing() publicRequest {
	windows := make([]calendar.Slot, len(r.Windows))
	for i, window := range r.Windows {
		windows[i] = calendar.Slot{StartAt: window.StartAt.In(beijing), EndAt: window.EndAt.In(beijing)}
	}
	r.Windows = windows
	return r
}

type buyerInstructions struct {
	Requirements  string          `json:"想找谁"`
	Notes         string          `json:"私密底线"`
	OrderDialogue json.RawMessage `json:"下单对话"`
}

type buyerMaterials struct {
	buyerInstructions
	RecentTrades []booking.PastTrade `json:"其他交易记录"`
}

type sellerInstructions struct {
	Preferences []string `json:"卖家亲口交代过的话"`
	SoldMinutes int64    `json:"本周已卖出分钟"`
}

type sellerMaterials struct {
	sellerInstructions
	RecentTrades []booking.PastTrade `json:"其他交易记录"`
}

type publicPerson struct {
	Name   string   `json:"name"`
	Handle string   `json:"handle,omitempty"`
	City   string   `json:"city,omitempty"`
	Gender string   `json:"gender,omitempty"`
	Bio    string   `json:"bio,omitempty"`
	Tags   []string `json:"tags,omitempty"`
	Rate   *int64   `json:"hourly_rate_cents,omitempty"`
}

func person(ctx context.Context, tx *sql.Tx, id int64, fallback string) (publicPerson, bool, error) {
	p, err := profile.GetInTx(ctx, tx, id)
	if errors.Is(err, profile.ErrNotFound) {
		return publicPerson{Name: fallback}, false, nil
	}
	return publicPerson{Name: p.Nickname, Handle: p.Handle, City: p.City, Gender: p.Gender, Bio: p.Bio, Tags: p.Tags, Rate: p.ExpectedHourlyRateCents}, p.HasListed, err
}

type orderMaterials struct {
	request      publicRequest
	buyer        publicPerson
	instructions buyerInstructions
}

func readOrder(ctx context.Context, tx *sql.Tx, buyerID, id int64, dialogue json.RawMessage) (orderMaterials, error) {
	request, err := buyrequest.PublishedInTx(ctx, tx, buyerID, id)
	if err != nil {
		return orderMaterials{}, err
	}
	buyer, _, err := person(ctx, tx, buyerID, "委托人")
	if err != nil {
		return orderMaterials{}, err
	}
	kind := "开放委托"
	if request.TargetUserID != nil {
		kind = "定向委托"
	}
	names := []string{}
	for _, file := range request.Attachments {
		names = append(names, file.Name)
	}
	return orderMaterials{
		request: publicRequest{Kind: kind, Title: request.Title, Details: request.Details,
			Duration: request.DurationMinutes, Rate: request.HourlyRateCents, Total: request.ExpectedTotalPriceCents,
			Windows: request.TimeWindows, MeetingMode: request.MeetingMode, Location: request.Location, Attachments: names},
		buyer: buyer, instructions: buyerInstructions{request.CounterpartyRequirements, request.PrivateNotes, dialogue},
	}, nil
}

func sellerTerms(ctx context.Context, tx *sql.Tx, seller int64, listed bool, now time.Time) (sellerInstructions, error) {
	prefs := []string{}
	if listed {
		listing, err := profile.ReadListingInTx(ctx, tx, seller)
		if err != nil {
			return sellerInstructions{}, err
		}
		prefs = listing.TradingPreferences
	}
	now = now.In(beijing)
	monday := time.Date(now.Year(), now.Month(), now.Day()-(int(now.Weekday())+6)%7, 0, 0, 0, 0, beijing)
	sold, err := booking.SoldMinutes(ctx, tx, seller, monday, monday.AddDate(0, 0, 7))
	return sellerInstructions{prefs, sold}, err
}

func pairSlots(ctx context.Context, db calendar.Executor, buyer, seller int64, windows []calendar.Slot, now time.Time) ([]calendar.Slot, error) {
	slots := []calendar.Slot{}
	for _, window := range windows {
		free, err := calendar.NegotiationSlots(ctx, db, buyer, seller, calendar.Window{From: window.StartAt, To: window.EndAt}, now)
		if err != nil {
			return nil, err
		}
		slots = append(slots, free...)
	}
	return slots, nil
}

func (w *Worker) loadCase(ctx context.Context, j job) (Case, error) {
	tx, err := w.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Case{}, err
	}
	defer tx.Rollback()
	order, err := readOrder(ctx, tx, j.buyer, j.id, j.dialogue)
	if err != nil {
		return Case{}, err
	}
	order.request.Windows = j.windows
	seller, listed, err := person(ctx, tx, j.seller, "服务提供者")
	if err != nil {
		return Case{}, err
	}
	now := w.now().In(beijing)
	terms, err := sellerTerms(ctx, tx, j.seller, listed, now)
	if err != nil {
		return Case{}, err
	}
	buyerHistory, err := booking.RecentTrades(ctx, tx, j.buyer)
	if err != nil {
		return Case{}, err
	}
	sellerHistory, err := booking.RecentTrades(ctx, tx, j.seller)
	if err != nil {
		return Case{}, err
	}
	slots, err := pairSlots(ctx, tx, j.buyer, j.seller, order.request.Windows, now)
	if err != nil {
		return Case{}, err
	}
	result := Case{
		Now: now, Slots: slots, Buyer: order.buyer, Seller: seller, Request: order.request, PublicExcerpts: seller.verifiedExcerpts(j.publicExcerpts),
		BuyerPrivate: buyerMaterials{order.instructions, buyerHistory}, SellerPrivate: sellerMaterials{terms, sellerHistory},
	}
	return result, tx.Commit()
}
