package booking

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"time-trading-server/internal/calendar"
)

var (
	ErrInvalidRequest         = errors.New("invalid booking request")
	ErrNotFound               = errors.New("booking not found")
	ErrForbidden              = errors.New("booking action forbidden")
	ErrPendingBookingConflict = errors.New("overlapping pending booking")
	ErrSlotUnavailable        = errors.New("slot unavailable")
	ErrSellerCalendarConflict = errors.New("seller calendar conflict")
	ErrBuyerCalendarConflict  = errors.New("buyer calendar conflict")
	ErrInvalidBookingState    = errors.New("invalid booking state")
	ErrBookingExpired         = errors.New("booking expired")
	ErrCancelDeadlinePassed   = errors.New("booking cancellation deadline passed")
	ErrVersionConflict        = errors.New("booking version conflict")
	ErrOfferLimitReached      = errors.New("offer limit reached")
	ErrOfferUnchanged         = errors.New("offer unchanged")
)

type Status string

const (
	Pending   Status = "pending"
	Accepted  Status = "accepted"
	Rejected  Status = "rejected"
	Cancelled Status = "cancelled"
)

type Role string

const (
	Buyer            Role = "buyer"
	Seller           Role = "seller"
	maxOffersPerRole      = 3
)

type Terms struct {
	calendar.Slot
	PriceCents int64  `json:"price_cents"`
	Title      string `json:"title"`
}

type Input struct {
	SellerID int64 `json:"seller_id"`
	Terms
}

type Offer struct {
	OfferNo      int  `json:"offer_no"`
	ProposerRole Role `json:"proposer_role"`
	ProposerNo   int  `json:"proposer_no"`
	Terms
	CreatedAt time.Time `json:"created_at"`
}

type OfferCounts struct {
	Buyer  int `json:"buyer"`
	Seller int `json:"seller"`
}

type Summary struct {
	ID           int64       `json:"id"`
	BuyerID      int64       `json:"buyer_id"`
	SellerID     int64       `json:"seller_id"`
	Status       Status      `json:"status"`
	Version      int64       `json:"version"`
	LatestOffer  Offer       `json:"latest_offer"`
	OffersUsed   OfferCounts `json:"offers_used"`
	AwaitingRole *Role       `json:"awaiting_role"`
	CreatedAt    time.Time   `json:"created_at"`
	UpdatedAt    time.Time   `json:"updated_at"`
}

type Booking struct {
	Summary
	Offers []Offer `json:"offers"`
}

func (in Input) normalize(buyerID int64) (Input, error) {
	if buyerID <= 0 || in.SellerID <= 0 || in.SellerID == buyerID {
		return Input{}, ErrInvalidRequest
	}
	terms, err := in.Terms.normalize()
	in.Terms = terms
	return in, err
}

func (terms Terms) normalize() (Terms, error) {
	terms.StartAt = terms.StartAt.UTC()
	terms.EndAt = terms.EndAt.UTC()
	if !calendar.OnQuarterHour(terms.StartAt) || !calendar.OnQuarterHour(terms.EndAt) ||
		!terms.StartAt.Before(terms.EndAt) || terms.EndAt.Sub(terms.StartAt) > 24*time.Hour {
		return Terms{}, ErrInvalidRequest
	}
	if terms.PriceCents < 1 || terms.PriceCents > 100_000_000 {
		return Terms{}, ErrInvalidRequest
	}
	if !utf8.ValidString(terms.Title) || strings.IndexFunc(terms.Title, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) >= 0 {
		return Terms{}, ErrInvalidRequest
	}
	terms.Title = strings.TrimSpace(terms.Title)
	if terms.Title == "" || utf8.RuneCountInString(terms.Title) > 200 {
		return Terms{}, ErrInvalidRequest
	}
	return terms, nil
}

func (b Summary) roleOf(actorID int64) Role {
	if actorID == b.BuyerID {
		return Buyer
	}
	return Seller
}

func (b Booking) continuesSellerSlot(slot calendar.Slot) bool {
	for _, offer := range slices.Backward(b.Offers) {
		if offer.Slot != slot {
			return false
		}
		if offer.ProposerRole == Seller {
			return true
		}
	}
	return false
}

func (b Summary) allowTransition(role Role, next Status, now time.Time) error {
	switch next {
	case Accepted, Rejected:
		if b.Status != Pending {
			return ErrInvalidBookingState
		}
		if role == b.LatestOffer.ProposerRole {
			return ErrForbidden
		}
		if next == Accepted && b.LatestOffer.StartAt.Before(calendar.CeilToQuarterHour(now)) {
			return ErrBookingExpired
		}
	case Cancelled:
		if b.Status != Accepted {
			return ErrInvalidBookingState
		}
		if b.LatestOffer.StartAt.Sub(now) < 24*time.Hour {
			return ErrCancelDeadlinePassed
		}
	default:
		return ErrInvalidBookingState
	}
	return nil
}
