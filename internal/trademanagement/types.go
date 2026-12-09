package trademanagement

import (
	"database/sql"
	"errors"
	"math/big"
	"time"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
)

var ErrInvalid = errors.New("invalid trade management query")
var ErrNotFound = buyrequest.ErrNotFound

type Service struct {
	db  *sql.DB
	now func() time.Time
}

func New(db *sql.DB) *Service { return NewWithClock(db, time.Now) }

func NewWithClock(db *sql.DB, now func() time.Time) *Service { return &Service{db: db, now: now} }

type Person struct {
	UserID   int64   `json:"user_id"`
	Handle   string  `json:"handle"`
	Nickname string  `json:"nickname"`
	Avatar   *string `json:"avatar"`
}

type BookingCard struct {
	ID           int64   `json:"id"`
	BuyRequestID int64   `json:"buy_request_id"`
	Role         string  `json:"role"`
	Counterparty Person  `json:"counterparty"`
	Group        string  `json:"group"`
	Status       string  `json:"status"`
	MyAction     *string `json:"my_action"`
	VersionNo    int     `json:"version_no"`
	IsFinal      bool    `json:"is_final"`
	Title        string  `json:"title"`
	calendar.Slot
	DurationMinutes int64     `json:"duration_minutes"`
	HourlyRateCents int64     `json:"hourly_rate_cents"`
	TotalPriceCents int64     `json:"total_price_cents"`
	MeetingMode     string    `json:"meeting_mode"`
	Location        *string   `json:"location"`
	UnreadCount     int       `json:"unread_count"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type RequestHeader struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	Target    *Person   `json:"target"`
	Group     string    `json:"group"`
	Status    string    `json:"status"`
	UpdatedAt time.Time `json:"updated_at"`
}

type RequestTerms struct {
	Title                   string          `json:"title"`
	TimeWindows             []calendar.Slot `json:"time_windows"`
	DurationMinutes         *int64          `json:"duration_minutes"`
	HourlyRateCents         *int64          `json:"hourly_rate_cents"`
	ExpectedTotalPriceCents int64           `json:"expected_total_price_cents"`
	MeetingMode             string          `json:"meeting_mode"`
	Location                *string         `json:"location"`
}

type RequestCard struct {
	RequestHeader
	RequestTerms
	Counterparties []Person `json:"counterparties"`
}

type RequestInfo struct {
	RequestHeader
	Revision    int64     `json:"revision"`
	PublishedAt time.Time `json:"published_at"`
}

type BrokerOnly struct {
	CounterpartyRequirements *string `json:"counterparty_requirements"`
	PrivateNotes             *string `json:"private_notes"`
}

type Contract struct {
	RequestTerms
	Details     string                  `json:"details"`
	Attachments []buyrequest.Attachment `json:"attachments"`
	BrokerOnly  BrokerOnly              `json:"broker_only"`
}

type Matching struct {
	Open        bool       `json:"open"`
	DeadlineAt  *time.Time `json:"deadline_at"`
	ClosedAt    *time.Time `json:"closed_at"`
	CloseReason *string    `json:"close_reason"`
	SlotsUsed   int        `json:"slots_used"`
	SlotsLimit  int        `json:"slots_limit"`
}

type Progress struct {
	Stage          string     `json:"stage"`
	FirstVersionAt *time.Time `json:"first_version_at"`
	FirstPaidAt    *time.Time `json:"first_paid_at"`
}

type Outcome struct {
	Reason     string    `json:"reason"`
	EndedAt    time.Time `json:"ended_at"`
	Blocker    *string   `json:"blocker"`
	Suggestion *string   `json:"suggestion"`
}

type Actions struct {
	Primary              *string `json:"primary"`
	CanStopMatching      bool    `json:"can_stop_matching"`
	CancelableBookingIDs []int64 `json:"cancelable_booking_ids"`
	CanReissue           bool    `json:"can_reissue"`
}

type Detail struct {
	BuyRequest RequestInfo   `json:"buy_request"`
	Contract   Contract      `json:"contract"`
	Matching   Matching      `json:"matching"`
	Progress   Progress      `json:"progress"`
	Outcome    *Outcome      `json:"outcome"`
	Bookings   []BookingCard `json:"bookings"`
	Actions    Actions       `json:"actions"`
}

type Page[T any] struct {
	Items      []T     `json:"items"`
	TotalCount int     `json:"total_count"`
	NextCursor *string `json:"next_cursor"`
}

type Amount struct {
	Minutes     int64 `json:"minutes"`
	AmountCents int64 `json:"amount_cents"`
}

type ActiveAmount struct {
	Minutes              int64    `json:"minutes"`
	AmountCents          *big.Int `json:"amount_cents"`
	UnknownDurationCount int      `json:"unknown_duration_count"`
}

type Summary struct {
	AttentionCount int `json:"attention_count"`
	Bookings       struct {
		Counts map[string]int `json:"counts"`
		Totals struct {
			Negotiating Amount `json:"negotiating"`
			Booked      Amount `json:"booked"`
		} `json:"totals"`
	} `json:"bookings"`
	BuyRequests struct {
		Counts map[string]int `json:"counts"`
		Totals struct {
			Active ActiveAmount `json:"active"`
			Booked Amount       `json:"booked"`
		} `json:"totals"`
	} `json:"buy_requests"`
}

func at(seconds int64) time.Time { return time.Unix(seconds, 0).UTC() }

func optionalTime(seconds *int64) *time.Time {
	if seconds == nil {
		return nil
	}
	return new(at(*seconds))
}
