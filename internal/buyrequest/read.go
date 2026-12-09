package buyrequest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/calendar"
)

type Owner struct {
	UserID      int64
	GuestTokens []string
}

func (o Owner) guestHashes() string {
	return auth.GuestHashesJSON(o.GuestTokens)
}

const guestFilter = "guest_hash IN (SELECT value FROM json_each(?))"
const ownerFilter = "(buyer_id = ? OR " + guestFilter + ")"
const columns = `id, buyer_id, target_user_id, title, details, counterparty_requirements,
	expected_total_price_cents, duration_minutes, meeting_mode, location, private_notes,
	buy_requests.created_at, buy_requests.updated_at, published_at, hourly_rate_cents, attachments,
    pricing_basis, coalesce(rate_source,''), coalesce(pricing_confirmed,0), coalesce(time_confirmed,0)`
const requestFrom = " FROM buy_requests LEFT JOIN buy_request_publications p ON p.buy_request_id = buy_requests.id WHERE "

func scanRequest(row interface{ Scan(...any) error }) (BuyRequest, error) {
	var r BuyRequest
	var created, updated int64
	var published *int64
	var basis, attachments []byte
	var terms PublishedTerms
	err := row.Scan(&r.ID, &r.BuyerID, &r.TargetUserID, &r.Title, &r.Details, &r.CounterpartyRequirements,
		&r.ExpectedTotalPriceCents, &r.DurationMinutes, &r.MeetingMode, &r.Location, &r.PrivateNotes, &created, &updated, &published, &r.HourlyRateCents, &attachments, &basis, &terms.RateSource, &terms.PricingConfirmed, &terms.TimeConfirmed)
	if errors.Is(err, sql.ErrNoRows) {
		return BuyRequest{}, ErrNotFound
	}
	if err != nil {
		return BuyRequest{}, err
	}
	r.CreatedAt = time.Unix(created, 0).UTC()
	r.UpdatedAt = time.Unix(updated, 0).UTC()
	r.Status = Draft
	if published != nil {
		r.Status = Published
		r.PublishedAt = new(time.Unix(*published, 0).UTC())
		terms.HourlyRateCents = r.HourlyRateCents
		r.PublishedTerms = &terms
		if err := json.Unmarshal(basis, &terms.PricingBasis); err != nil {
			return BuyRequest{}, err
		}
	}
	if err := json.Unmarshal(attachments, &r.Attachments); err != nil {
		return BuyRequest{}, err
	}
	r.TimeWindows = []calendar.Slot{}
	return r, nil
}

func TimeWindows(ctx context.Context, tx calendar.Executor, id int64) ([]calendar.Slot, error) {
	records := []BuyRequest{{ID: id}}
	err := loadWindows(ctx, tx, records)
	return records[0].TimeWindows, err
}

func loadWindows(ctx context.Context, tx calendar.Executor, records []BuyRequest) error {
	if len(records) == 0 {
		return nil
	}
	args := make([]any, len(records))
	byID := make(map[int64]*BuyRequest, len(records))
	for i := range records {
		id := records[i].ID
		args[i] = id
		byID[id] = &records[i]
	}
	params := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
	rows, err := tx.QueryContext(ctx, "SELECT buy_request_id, start_at, end_at FROM buy_request_time_windows WHERE buy_request_id IN ("+params+") ORDER BY buy_request_id, start_at", args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, start, end int64
		if err := rows.Scan(&id, &start, &end); err != nil {
			return err
		}
		r := byID[id]
		r.TimeWindows = append(r.TimeWindows, calendar.Slot{StartAt: time.Unix(start, 0).UTC(), EndAt: time.Unix(end, 0).UTC()})
	}
	return rows.Err()
}

func readRequest(ctx context.Context, tx *sql.Tx, row *sql.Row) (BuyRequest, error) {
	r, err := scanRequest(row)
	if err != nil {
		return BuyRequest{}, err
	}
	requests := []BuyRequest{r}
	err = loadWindows(ctx, tx, requests)
	return requests[0], err
}

func (s *Service) get(ctx context.Context, filter string, args ...any) (BuyRequest, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return BuyRequest{}, err
	}
	defer tx.Rollback()
	row := tx.QueryRowContext(ctx, "SELECT "+columns+requestFrom+filter, args...)
	r, err := readRequest(ctx, tx, row)
	if err != nil {
		return BuyRequest{}, err
	}
	return commitRequest(tx, r)
}

func (s *Service) Get(ctx context.Context, owner Owner, id int64) (BuyRequest, error) {
	return s.get(ctx, "id = ? AND "+ownerFilter, id, owner.UserID, owner.guestHashes())
}

func (s *Service) PublishedForBroker(ctx context.Context, buyerID, id int64) (BuyRequest, error) {
	if buyerID <= 0 {
		return BuyRequest{}, ErrUnauthorized
	}
	return s.get(ctx, "id = ? AND buyer_id = ? AND published_at IS NOT NULL", id, buyerID)
}

const MaxListLimit = 50

type ListCursor struct{ CreatedAt, ID int64 }
type ListFilter struct {
	Status string
	Limit  int
	After  *ListCursor
}
type ListPage struct {
	Items []BuyRequest
	Next  *ListCursor
}

func (s *Service) List(ctx context.Context, owner Owner, filter ListFilter) (ListPage, error) {
	if filter.Limit < 1 || filter.Limit > MaxListLimit || filter.After != nil && filter.After.ID <= 0 {
		return ListPage{}, ErrInvalidRequest
	}
	query := "SELECT " + columns + requestFrom + ownerFilter
	args := []any{owner.UserID, owner.guestHashes()}
	switch filter.Status {
	case Draft:
		query += " AND published_at IS NULL"
	case Published:
		query += " AND published_at IS NOT NULL"
	case "":
	default:
		return ListPage{}, ErrInvalidRequest
	}
	if filter.After != nil {
		query += " AND (created_at, id) < (?, ?)"
		args = append(args, filter.After.CreatedAt, filter.After.ID)
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT ?"
	args = append(args, filter.Limit+1)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ListPage{}, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return ListPage{}, err
	}
	defer rows.Close()
	page := ListPage{Items: make([]BuyRequest, 0, filter.Limit)}
	for rows.Next() {
		if len(page.Items) == filter.Limit {
			last := page.Items[len(page.Items)-1]
			page.Next = &ListCursor{CreatedAt: last.CreatedAt.Unix(), ID: last.ID}
			break
		}
		r, err := scanRequest(rows)
		if err != nil {
			return ListPage{}, err
		}
		page.Items = append(page.Items, r)
	}
	if err := rows.Err(); err != nil {
		return ListPage{}, err
	}
	if err := rows.Close(); err != nil {
		return ListPage{}, err
	}
	if err := loadWindows(ctx, tx, page.Items); err != nil {
		return ListPage{}, err
	}
	if err := tx.Commit(); err != nil {
		return ListPage{}, err
	}
	return page, nil
}

func PublishedInTx(ctx context.Context, tx *sql.Tx, buyer, id int64) (BuyRequest, error) {
	return readRequest(ctx, tx, tx.QueryRowContext(ctx, "SELECT "+columns+requestFrom+"id=? AND buyer_id=? AND published_at IS NOT NULL", id, buyer))
}

func PublishedPrice(ctx context.Context, tx *sql.Tx, id int64) (Pricing, error) {
	var price Pricing
	err := tx.QueryRowContext(ctx, "SELECT r.hourly_rate_cents,r.duration_minutes,r.expected_total_price_cents FROM buy_requests r JOIN buy_request_publications p ON p.buy_request_id=r.id WHERE r.id=?", id).Scan(&price.HourlyRateCents, &price.DurationMinutes, &price.ExpectedTotalPriceCents)
	return price, err
}

type OrderMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

func PublishedDialogue(ctx context.Context, tx *sql.Tx, buyer, id int64) ([]OrderMessage, error) {
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT p.order_dialogue FROM buy_request_publications p JOIN buy_requests r ON p.buy_request_id=r.id WHERE r.id=? AND r.buyer_id=?", id, buyer).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var messages []OrderMessage
	err = json.Unmarshal(raw, &messages)
	return messages, err
}
