package negotiation

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"time-trading-server/internal/calendar"
)

type Side string

const (
	Buyer  Side = "buyer"
	Seller Side = "seller"
)

func (s Side) other() Side {
	if s == Buyer {
		return Seller
	}
	return Buyer
}

type Action string

const (
	Propose Action = "propose"
	Accept  Action = "accept"
	Reply   Action = "reply"
	NoDeal  Action = "no_deal"
)

type Outcome string

const (
	Agreed         Outcome = "agreed"
	Declined       Outcome = "no_deal"
	TurnsExhausted Outcome = "turns_exhausted"
	NoSlots        Outcome = "no_slots"
)

const (
	DefaultTurnsPerSide = 8
	maxReruns           = 2
	maxCents            = 100_000_000
	pathResetSkill      = "a2a-path-reset"
)

var ErrRejected = errors.New("negotiation turn rejected after reruns")

type OutputError struct {
	Detail string
}

func (e *OutputError) Error() string { return e.Detail }

type Contract struct {
	ProposedBy      Side   `json:"proposed_by"`
	Title           string `json:"title"`
	Details         string `json:"details"`
	DurationMinutes int64  `json:"duration_minutes"`
	HourlyRateCents int64  `json:"hourly_rate_cents"`
	TotalPriceCents int64  `json:"total_price_cents"`
	calendar.Slot
	LocationMode    string `json:"location_mode"`
	LocationAddress string `json:"location_address,omitempty"`
}

func (c Contract) sameTerms(other Contract) bool {
	return c.Title == other.Title && c.Details == other.Details &&
		c.DurationMinutes == other.DurationMinutes && c.HourlyRateCents == other.HourlyRateCents &&
		c.TotalPriceCents == other.TotalPriceCents && c.StartAt.Equal(other.StartAt) && c.EndAt.Equal(other.EndAt) &&
		c.LocationMode == other.LocationMode && c.LocationAddress == other.LocationAddress
}

type Case struct {
	Now           time.Time
	Request       json.RawMessage
	Buyer         json.RawMessage
	Seller        json.RawMessage
	Slots         []calendar.Slot
	Angle         string
	BuyerPrivate  json.RawMessage
	SellerPrivate json.RawMessage
}

func (c Case) private(side Side) json.RawMessage {
	if side == Buyer {
		return c.BuyerPrivate
	}
	return c.SellerPrivate
}

type BrokerReply struct {
	Output      json.RawMessage
	NewMessages []json.RawMessage
	SkillsRead  []string
}

type Internal struct {
	Assessment   string   `json:"assessment"`
	NoDealReason string   `json:"no_deal_reason,omitempty"`
	SkillsRead   []string `json:"skills_read,omitempty"`
	Rejections   []string `json:"rejections,omitempty"`
}

type Turn struct {
	Side     Side      `json:"side"`
	Number   int       `json:"number"`
	Choice   Action    `json:"choice"`
	Message  string    `json:"message,omitempty"`
	Contract *Contract `json:"contract,omitempty"`
	Internal Internal  `json:"-"`
}

type Result struct {
	Outcome  Outcome
	Contract *Contract
	Turns    []Turn
}

type Negotiator struct {
	Run          func(ctx context.Context, side Side, history []json.RawMessage, input string) (BrokerReply, error)
	Recheck      func(ctx context.Context, slot calendar.Slot) (available bool, slots []calendar.Slot, err error)
	TurnsPerSide int
	TurnTimeout  time.Duration
}
