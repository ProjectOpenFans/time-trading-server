package booking

import (
	"errors"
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
	ErrSlotUnavailable        = errors.New("slot unavailable")
	ErrSellerCalendarConflict = errors.New("seller calendar conflict")
	ErrBuyerCalendarConflict  = errors.New("buyer calendar conflict")
	ErrInvalidBookingState    = errors.New("invalid booking state")
	ErrBookingExpired         = errors.New("booking expired")
	ErrCancelDeadlinePassed   = errors.New("booking cancellation deadline passed")
	ErrVersionConflict        = errors.New("booking version conflict")
	ErrOfferLimitReached      = errors.New("offer limit reached")
	ErrSourceClosed           = errors.New("buy request matching has ended")
	ErrSourceFull             = errors.New("buy request booking limit reached")
	ErrOfferUnchanged         = errors.New("offer unchanged")
)

type Status string

const (
	Pending         Status = "pending"
	AwaitingPayment Status = "awaiting_payment"
	Accepted        Status = "accepted"
	Rejected        Status = "rejected"
	Disputed        Status = "disputed"
	Completed       Status = "completed"
	Settled         Status = "settled"
	Cancelled       Status = "cancelled"
)

type Role string

const (
	Buyer            Role = "buyer"
	Seller           Role = "seller"
	Broker           Role = "broker"
	maxOffersPerRole      = 3
)

type Terms struct {
	calendar.Slot
	PriceCents int64  `json:"price_cents"`
	Title      string `json:"title"`
}

type Input struct {
	BuyRequestID int64 `json:"buy_request_id"`
	SellerID     int64 `json:"seller_id"`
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
	ChatConversationID *int64      `json:"chat_conversation_id,omitempty"`
	BuyRequestID       int64       `json:"buy_request_id"`
	BuyerAccepted      bool        `json:"buyer_accepted"`
	SellerAccepted     bool        `json:"seller_accepted"`
	ID                 int64       `json:"id"`
	BuyerID            int64       `json:"buyer_id"`
	SellerID           int64       `json:"seller_id"`
	Status             Status      `json:"status"`
	Version            int64       `json:"version"`
	LatestOffer        Offer       `json:"latest_offer"`
	OffersUsed         OfferCounts `json:"offers_used"`
	AwaitingRole       *Role       `json:"awaiting_role"`
	PaymentDueAt       *time.Time  `json:"payment_due_at,omitempty"`
	CreatedAt          time.Time   `json:"created_at"`
	UpdatedAt          time.Time   `json:"updated_at"`
}

type Booking struct {
	Summary
	Offers []Offer `json:"offers"`
}

func (in Input) normalize(buyerID int64) (Input, error) {
	if in.BuyRequestID <= 0 || buyerID <= 0 || in.SellerID <= 0 || in.SellerID == buyerID {
		return Input{}, ErrInvalidRequest
	}
	terms, err := in.Terms.normalize()
	in.Terms = terms
	return in, err
}

func (terms Terms) normalize() (Terms, error) {
	terms.StartAt = terms.StartAt.UTC()
	terms.EndAt = terms.EndAt.UTC()
	if !terms.Slot.Valid(24 * time.Hour) {
		return Terms{}, ErrInvalidRequest
	}
	if terms.PriceCents < 1 || terms.PriceCents > 100_000_000 || terms.PriceCents*3600%int64(terms.EndAt.Sub(terms.StartAt)/time.Second) != 0 {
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

func (b Summary) allowTransition(role Role, next Status, now time.Time) error {
	switch next {
	case AwaitingPayment, Rejected:
		if b.Status != Pending {
			return ErrInvalidBookingState
		}
		if next == AwaitingPayment && (role == Buyer && b.BuyerAccepted || role == Seller && b.SellerAccepted) {
			return ErrForbidden
		}
		if next == AwaitingPayment && !now.Before(b.LatestOffer.StartAt) {
			return ErrBookingExpired
		}
	case Accepted:
		if role != Buyer {
			return ErrForbidden
		}
		if b.Status != AwaitingPayment || !now.Before(*b.PaymentDueAt) {
			return ErrInvalidBookingState
		}
	case Cancelled:
		if b.Status == AwaitingPayment {
			return nil
		}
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
