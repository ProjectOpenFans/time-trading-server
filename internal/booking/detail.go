package booking

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
)

type Person struct {
	ID       int64   `json:"user_id"`
	Handle   string  `json:"handle"`
	Nickname string  `json:"nickname"`
	Avatar   *string `json:"avatar"`
}

type Contract struct {
	CurrentVersionNo   int               `json:"current_version_no"`
	FinalVersionNo     *int              `json:"final_version_no"`
	FinalizedAt        *time.Time        `json:"finalized_at"`
	RemainingProposals OfferCounts       `json:"remaining_proposals"`
	Versions           []ContractVersion `json:"versions"`
}

type Deadline struct {
	Kind string    `json:"kind"`
	At   time.Time `json:"at"`
}
type Payment struct {
	AmountCents      int64      `json:"amount_cents"`
	DueAt            time.Time  `json:"due_at"`
	PaidAt           *time.Time `json:"paid_at"`
	BuyerCancelUntil time.Time  `json:"buyer_cancel_until"`
}
type Cancellation struct {
	By     Role      `json:"by"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}
type Action struct {
	Name    string  `json:"name"`
	Enabled bool    `json:"enabled"`
	Reason  *string `json:"reason"`
}
type Event struct {
	Kind      string    `json:"kind"`
	Actor     Role      `json:"actor"`
	At        time.Time `json:"at"`
	VersionNo int       `json:"version_no,omitempty"`
	RoundNo   int       `json:"round_no,omitempty"`
}

type Detail struct {
	ID                           int64         `json:"id"`
	BuyRequestID                 int64         `json:"buy_request_id"`
	Revision                     int64         `json:"revision"`
	Role                         Role          `json:"role"`
	Status                       Status        `json:"status"`
	Buyer                        Person        `json:"buyer"`
	Seller                       Person        `json:"seller"`
	SellerCurrentHourlyRateCents *int64        `json:"seller_current_hourly_rate_cents"`
	CreatedAt                    time.Time     `json:"created_at"`
	UpdatedAt                    time.Time     `json:"updated_at"`
	EndedAt                      *time.Time    `json:"ended_at"`
	ServerTime                   time.Time     `json:"server_time"`
	Contract                     Contract      `json:"contract"`
	WaitingFor                   []Role        `json:"waiting_for"`
	NextDeadline                 *Deadline     `json:"next_deadline"`
	Payment                      *Payment      `json:"payment"`
	Dispute                      *Dispute      `json:"dispute"`
	Settlement                   *Settlement   `json:"settlement"`
	Cancellation                 *Cancellation `json:"cancellation"`
	NegotiationConversationID    int64         `json:"negotiation_conversation_id"`
	ChatConversationID           *int64        `json:"chat_conversation_id"`
	ChatClosesAt                 *time.Time    `json:"chat_closes_at"`
	Actions                      []Action      `json:"actions"`
	Timeline                     []Event       `json:"timeline"`
}

type Booking struct {
	Summary
	Versions       []ContractVersion
	FinalVersionNo *int
	Buyer          Person
	Seller         Person
	buyerRoom      int64
	sellerRoom     int64
	sellerRate     *int64
	asOf           time.Time
	due            *time.Time
	paidAt         *time.Time
	endedAt        *time.Time
	cancellation   *Cancellation
	sellerBusy     bool
	buyerBusy      bool
	dispute        *Dispute
	settlement     *Settlement
}

func instant(n *int64) *time.Time {
	if n == nil {
		return nil
	}
	return new(time.UnixMicro(*n).UTC())
}
func (b Booking) current() ContractVersion { return b.Versions[len(b.Versions)-1] }

func (s *Service) load(ctx context.Context, q calendar.Executor, actor, id int64, now time.Time) (Booking, error) {
	var b Booking
	var created, updated int64
	var due, paid, ended *int64
	var by *Role
	var reason *string
	err := q.QueryRowContext(ctx, `SELECT b.id,b.buy_request_id,r.buyer_id,b.seller_id,b.state,b.revision,b.final_version_no,b.next_deadline_at,b.paid_at,b.ended_at,b.cancelled_by,b.cancel_reason,`+sharedConversationID+`,
        (SELECT conversation_id FROM booking_conversations WHERE booking_id=b.id AND room='buyer_agent'),
        (SELECT conversation_id FROM booking_conversations WHERE booking_id=b.id AND room='seller_agent'),b.created_at,b.updated_at,
        coalesce(bp.handle,''),coalesce(bp.nickname,''),nullif(bp.avatar,''),coalesce(sp.handle,''),coalesce(sp.nickname,''),nullif(sp.avatar,''),l.expected_hourly_rate_cents`+participantsJoin+`
        LEFT JOIN profiles bp ON bp.user_id=r.buyer_id LEFT JOIN profiles sp ON sp.user_id=b.seller_id LEFT JOIN seller_listings l ON l.user_id=b.seller_id
        WHERE b.id=? AND (r.buyer_id=? OR b.seller_id=?)`, id, actor, actor).Scan(&b.ID, &b.BuyRequestID, &b.BuyerID, &b.SellerID, &b.Status, &b.Version, &b.FinalVersionNo, &due, &paid, &ended, &by, &reason, &b.ChatConversationID, &b.buyerRoom, &b.sellerRoom, &created, &updated,
		&b.Buyer.Handle, &b.Buyer.Nickname, &b.Buyer.Avatar, &b.Seller.Handle, &b.Seller.Nickname, &b.Seller.Avatar, &b.sellerRate)
	if errors.Is(err, sql.ErrNoRows) {
		return Booking{}, ErrNotFound
	}
	if err != nil {
		return Booking{}, err
	}
	b.Buyer.ID, b.Seller.ID = b.BuyerID, b.SellerID
	b.CreatedAt, b.UpdatedAt = time.UnixMicro(created).UTC(), time.UnixMicro(updated).UTC()
	b.asOf, b.due, b.paidAt, b.endedAt = now.UTC(), instant(due), instant(paid), instant(ended)
	if b.Status == AwaitingPayment {
		b.PaymentDueAt = b.due
	}
	if by != nil {
		b.cancellation = &Cancellation{*by, *reason, *b.endedAt}
	}
	if err = b.readVersions(ctx, q); err != nil {
		return Booking{}, err
	}
	if b.Status == Negotiating {
		b.sellerBusy, err = s.calendars.HasEventConflict(ctx, q, b.SellerID, b.LatestOffer.Slot, now)
		if err == nil {
			b.buyerBusy, err = s.calendars.HasEventConflict(ctx, q, b.BuyerID, b.LatestOffer.Slot, now)
		}
	}
	if err == nil {
		err = b.readOutcome(ctx, q)
	}
	return b, err
}

func (b *Booking) readVersions(ctx context.Context, q calendar.Executor) error {
	rows, err := q.QueryContext(ctx, `SELECT v.version_no,v.proposed_by,v.created_at,v.title,v.details,v.start_at,v.end_at,v.hourly_rate_cents,v.total_price_cents,v.meeting_mode,nullif(v.location,''),v.attachments,ba.accepted_at,sa.accepted_at
        FROM booking_contract_versions v LEFT JOIN booking_contract_acceptances ba ON ba.booking_id=v.booking_id AND ba.version_no=v.version_no AND ba.role='buyer'
        LEFT JOIN booking_contract_acceptances sa ON sa.booking_id=v.booking_id AND sa.version_no=v.version_no AND sa.role='seller' WHERE v.booking_id=? ORDER BY v.version_no`, b.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v ContractVersion
		var created, start, end int64
		var buyer, seller *int64
		var raw []byte
		t := &v.Terms
		if err := rows.Scan(&v.VersionNo, &v.ProposedBy, &created, &t.Title, &t.Details, &start, &end, &t.HourlyRateCents, &t.TotalPriceCents, &t.MeetingMode, &t.Location, &raw, &buyer, &seller); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &t.Attachments); err != nil {
			return err
		}
		t.AttachmentFileIDs = files.IDs(t.Attachments)
		v.CreatedAt = time.UnixMicro(created).UTC()
		v.AcceptedAt = Signatures{instant(buyer), instant(seller)}
		t.StartAt, t.EndAt = time.Unix(start, 0).UTC(), time.Unix(end, 0).UTC()
		t.DurationMinutes = (end - start) / 60
		b.Versions = append(b.Versions, v)
		o := Offer{OfferNo: v.VersionNo, ProposerRole: v.ProposedBy, CreatedAt: v.CreatedAt, Terms: Terms{t.Slot, t.TotalPriceCents, t.Title}}
		switch v.ProposedBy {
		case Buyer:
			b.OffersUsed.Buyer++
			o.ProposerNo = b.OffersUsed.Buyer
		case Seller:
			b.OffersUsed.Seller++
			o.ProposerNo = b.OffersUsed.Seller
		}
		b.LatestOffer = o
		b.BuyerAccepted, b.SellerAccepted = buyer != nil, seller != nil
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(b.Versions) == 0 {
		return errors.New("booking is missing its contract")
	}
	if b.Status == Negotiating && b.BuyerAccepted != b.SellerAccepted {
		role := Buyer
		if b.BuyerAccepted {
			role = Seller
		}
		b.AwaitingRole = &role
	}
	return nil
}

func (s *Service) ReadDetail(ctx context.Context, tx *sql.Tx, actor, id int64, now time.Time) (Detail, error) {
	b, err := s.load(ctx, tx, actor, id, now)
	if err != nil {
		return Detail{}, err
	}
	return b.Detail(actor), nil
}

func (s *Service) Get(ctx context.Context, actor, id int64) (Booking, error) {
	now := s.now().UTC()
	if err := ProcessDeadlines(ctx, s.db, now); err != nil {
		return Booking{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Booking{}, err
	}
	defer tx.Rollback()
	b, err := s.load(ctx, tx, actor, id, now)
	if err != nil {
		return Booking{}, err
	}
	return b, tx.Commit()
}

func (b Booking) contract() Contract {
	c := Contract{CurrentVersionNo: b.LatestOffer.OfferNo, FinalVersionNo: b.FinalVersionNo, Versions: b.Versions,
		RemainingProposals: OfferCounts{maxOffersPerRole - b.OffersUsed.Buyer, maxOffersPerRole - b.OffersUsed.Seller}}
	if b.FinalVersionNo != nil {
		signatures := b.current().AcceptedAt
		c.FinalizedAt = signatures.Buyer
		if signatures.Seller.After(*c.FinalizedAt) {
			c.FinalizedAt = signatures.Seller
		}
	}
	return c
}

func (b Booking) Detail(actor int64) Detail {
	d := Detail{ID: b.ID, BuyRequestID: b.BuyRequestID, Revision: b.Version, Role: b.roleOf(actor), Status: b.Status, Buyer: b.Buyer, Seller: b.Seller, SellerCurrentHourlyRateCents: b.sellerRate, CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt, EndedAt: b.endedAt, ServerTime: b.asOf, Contract: b.contract(), Cancellation: b.cancellation, ChatConversationID: b.ChatConversationID, WaitingFor: []Role{}, Actions: []Action{}, Dispute: b.dispute, Settlement: b.settlement}
	d.NegotiationConversationID = b.buyerRoom
	if d.Role == Seller {
		d.NegotiationConversationID = b.sellerRoom
	}
	o := b.LatestOffer
	if d.Contract.FinalizedAt != nil {
		d.Payment = &Payment{o.PriceCents, paymentDeadline(*d.Contract.FinalizedAt, o.StartAt), b.paidAt, o.StartAt.Add(-24 * time.Hour)}
	}
	if b.endedAt != nil && b.paidAt != nil {
		d.ChatClosesAt = new(b.endedAt.Add(24 * time.Hour))
	}
	switch b.Status {
	case Negotiating:
		d.NextDeadline = &Deadline{"negotiation_expiry", *b.due}
		if !b.BuyerAccepted {
			d.WaitingFor = append(d.WaitingFor, Buyer)
		}
		if !b.SellerAccepted {
			d.WaitingFor = append(d.WaitingFor, Seller)
		}
		reason := ""
		if (d.Role == Buyer && d.Contract.RemainingProposals.Buyer == 0) || (d.Role == Seller && d.Contract.RemainingProposals.Seller == 0) {
			reason = "offer_limit_reached"
		}
		d.action("propose_version", reason)
		if slices.Contains(d.WaitingFor, d.Role) {
			reason = ""
			if b.buyerBusy {
				reason = "buyer_calendar_conflict"
			}
			if b.sellerBusy {
				reason = "slot_unavailable"
				if d.Role == Seller {
					reason = "seller_calendar_conflict"
				}
			}
			d.action("accept_version", reason)
		}
	case AwaitingPayment:
		d.NextDeadline = &Deadline{"payment_expiry", *b.due}
		d.WaitingFor = []Role{Buyer}
		if d.Role == Buyer {
			d.action("pay", "")
		}
	case Paid:
		d.NextDeadline = &Deadline{"auto_release", *b.due}
		switch {
		case b.asOf.Before(o.StartAt):
			d.Status = "scheduled"
		case b.asOf.Before(o.EndAt):
			d.Status = "in_progress"
		default:
			d.Status = "awaiting_release"
		}
		if b.canComplete(d.Role, b.asOf) == nil {
			d.action("complete", "")
			d.action("open_dispute", "")
		}
	case Disputed:
		d.NextDeadline = &Deadline{"dispute_response", *b.due}
		responder := b.dispute.waitingFor()
		d.WaitingFor = []Role{responder}
		if d.Role == responder {
			d.action("accept_proposal", "")
			if responder == Seller {
				d.action("counter_proposal", "")
			} else {
				d.action("settle_equally", "")
			}
		}
	}
	if b.endedAt == nil {
		reason := ""
		if b.canCancel(d.Role, b.asOf) != nil {
			reason = "cancel_deadline_passed"
		}
		d.action("cancel", reason)
	}
	if b.endedAt != nil && b.paidAt != nil && d.Role == Buyer {
		d.action("rebook", "")
	}
	d.Timeline = b.timeline(d)
	return d
}

func (d *Detail) action(name, reason string) {
	a := Action{Name: name, Enabled: reason == ""}
	if reason != "" {
		a.Reason = &reason
	}
	d.Actions = append(d.Actions, a)
}

func (b Booking) timeline(d Detail) []Event {
	var events []Event
	for _, v := range b.Versions {
		events = append(events, Event{Kind: "version_published", Actor: v.ProposedBy, At: v.CreatedAt, VersionNo: v.VersionNo})
		if v.AcceptedAt.Buyer != nil {
			events = append(events, Event{Kind: "version_signed", Actor: Buyer, At: *v.AcceptedAt.Buyer, VersionNo: v.VersionNo})
		}
		if v.AcceptedAt.Seller != nil {
			events = append(events, Event{Kind: "version_signed", Actor: Seller, At: *v.AcceptedAt.Seller, VersionNo: v.VersionNo})
		}
	}
	if d.Contract.FinalizedAt != nil {
		events = append(events, Event{Kind: "finalized", Actor: "system", At: *d.Contract.FinalizedAt, VersionNo: *b.FinalVersionNo})
	}
	if b.paidAt != nil {
		events = append(events, Event{Kind: "paid", Actor: Buyer, At: *b.paidAt})
		until := b.asOf
		if b.endedAt != nil {
			until = *b.endedAt
		}
		if !until.Before(b.LatestOffer.StartAt) {
			events = append(events, Event{Kind: "service_started", Actor: "system", At: b.LatestOffer.StartAt})
		}
		if !until.Before(b.LatestOffer.EndAt) {
			events = append(events, Event{Kind: "service_ended", Actor: "system", At: b.LatestOffer.EndAt})
		}
	}
	if b.dispute != nil {
		for _, p := range b.dispute.Proposals {
			events = append(events, Event{Kind: "dispute_proposed", Actor: p.ProposedBy, At: p.ProposedAt, RoundNo: p.RoundNo})
		}
	}
	if b.cancellation != nil {
		events = append(events, Event{Kind: "cancelled", Actor: b.cancellation.By, At: b.cancellation.At})
	}
	if b.settlement != nil {
		e := Event{Kind: "settled", Actor: b.settlementActor(), At: b.settlement.SettledAt}
		if b.settlement.ProposalRoundNo != nil {
			e.RoundNo = *b.settlement.ProposalRoundNo
		}
		events = append(events, e)
	}
	slices.SortStableFunc(events, func(a, b Event) int { return a.At.Compare(b.At) })
	return events
}
