package booking

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/tradeprice"
)

var (
	ErrInvalidRequest         = errors.New("invalid booking request")
	ErrNotFound               = errors.New("booking not found")
	ErrForbidden              = errors.New("booking action forbidden")
	ErrSlotUnavailable        = errors.New("slot unavailable")
	ErrSellerCalendarConflict = errors.New("seller calendar conflict")
	ErrBuyerCalendarConflict  = errors.New("buyer calendar conflict")
	ErrInvalidBookingState    = errors.New("invalid booking state")
	ErrCancelDeadlinePassed   = errors.New("booking cancellation deadline passed")
	ErrVersionConflict        = errors.New("booking version conflict")
	ErrOfferLimitReached      = errors.New("offer limit reached")
	ErrSourceClosed           = errors.New("buy request matching has ended")
	ErrSourceFull             = errors.New("buy request booking limit reached")
	ErrOfferUnchanged         = errors.New("offer unchanged")
)

type Status string

const (
	Negotiating     Status = "negotiating"
	AwaitingPayment Status = "awaiting_payment"
	Paid            Status = "paid"

	Disputed  Status = "disputed"
	Completed Status = "completed"
	Settled   Status = "settled"
	Cancelled Status = "cancelled"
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

type SellerBrief struct {
	Rate        *int64
	Preferences []string
}

type Agreement struct {
	SellerBrief  SellerBrief
	BuyRequestID int64
	SellerID     int64
	VersionInput
	Transcript []BrokerMessage
}

func (in Agreement) terms(buyer int64) (ContractTerms, error) {
	if in.BuyRequestID <= 0 || buyer <= 0 || in.SellerID <= 0 || in.SellerID == buyer {
		return ContractTerms{}, ErrInvalidRequest
	}
	in.AttachmentFileIDs = []string{}
	return in.VersionInput.ContractTerms()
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

func (terms Terms) normalize() (Terms, error) {
	terms.StartAt = terms.StartAt.UTC()
	terms.EndAt = terms.EndAt.UTC()
	if !terms.Slot.Valid(24 * time.Hour) {
		return Terms{}, ErrInvalidRequest
	}
	if terms.PriceCents < 1 || terms.PriceCents > tradeprice.MaxContractTotalCents {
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
