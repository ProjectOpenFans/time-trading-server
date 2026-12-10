package a2a

import (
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
	Declined       Outcome = "no_deal"
	TurnsExhausted Outcome = "turns_exhausted"
	NoSlots        Outcome = "no_slots"
)

const (
	DefaultTurnsPerSide = 8
	maxReruns           = 2
	maxCents            = 100_000_000
)

var ErrRejected = errors.New("negotiation turn rejected after reruns")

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
	Now            time.Time
	PublicExcerpts []string
	Request        publicRequest
	Buyer          publicPerson
	Seller         publicPerson
	Slots          []calendar.Slot
	BuyerPrivate   buyerMaterials
	SellerPrivate  sellerMaterials
}

func (c Case) private(side Side) any {
	if side == Buyer {
		return c.BuyerPrivate
	}
	return c.SellerPrivate
}

type Turn struct {
	Side     Side
	Number   int
	Choice   Action
	Message  string
	Contract *Contract
	At       time.Time
}
