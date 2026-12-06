package booking

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"time-trading-server/internal/calendar"
)

type Dispute struct {
	Reason    string     `json:"reason"`
	Proposals []Proposal `json:"proposals"`
}
type Proposal struct {
	RoundNo           int       `json:"round_no"`
	ProposedBy        Role      `json:"proposed_by"`
	ProposedAt        time.Time `json:"proposed_at"`
	BuyerRefundCents  int64     `json:"buyer_refund_cents"`
	SellerPayoutCents int64     `json:"seller_payout_cents"`
}
type Settlement struct {
	Basis             string    `json:"basis"`
	ProposalRoundNo   *int      `json:"proposal_round_no"`
	BuyerRefundCents  int64     `json:"buyer_refund_cents"`
	SellerPayoutCents int64     `json:"seller_payout_cents"`
	SettledAt         time.Time `json:"settled_at"`
}

type Allocation struct {
	BuyerRefundCents *int64 `json:"buyer_refund_cents,omitempty"`
	BuyerRefundBPS   *int64 `json:"buyer_refund_bps,omitempty"`
}

func (a Allocation) refund(total int64) (int64, error) {
	switch {
	case a.BuyerRefundCents != nil && a.BuyerRefundBPS == nil:
		n := *a.BuyerRefundCents
		if n >= 0 && n <= total {
			return n, nil
		}
	case a.BuyerRefundBPS != nil && a.BuyerRefundCents == nil:
		n := *a.BuyerRefundBPS
		if n >= 0 && n <= 10000 {
			return (total*n + 5000) / 10000, nil
		}
	}
	return 0, ErrInvalidRequest
}

func (b Booking) canComplete(role Role, now time.Time) error {
	if role != Buyer {
		return ErrForbidden
	}
	if b.Status != Paid || now.Before(b.LatestOffer.StartAt) {
		return ErrInvalidBookingState
	}
	return nil
}

func (s *Service) Complete(ctx context.Context, actor, id, revision int64) (Booking, error) {
	return s.change(ctx, actor, id, revision, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		if err := b.canComplete(role, now); err != nil {
			return err
		}
		return settle(ctx, conn, id, "buyer_confirmed", nil, 0, now)
	})
}

func (s *Service) OpenDispute(ctx context.Context, actor, id, revision int64, reason string, allocation Allocation) (Booking, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return Booking{}, ErrInvalidRequest
	}
	return s.change(ctx, actor, id, revision, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		if err := b.canComplete(role, now); err != nil {
			return err
		}
		return b.proposeSplit(ctx, conn, 1, &reason, allocation, now)
	})
}

func (s *Service) Counter(ctx context.Context, actor, id, revision int64, allocation Allocation) (Booking, error) {
	return s.change(ctx, actor, id, revision, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		if role != Seller {
			return ErrForbidden
		}
		if b.Status != Disputed || b.dispute.latest().RoundNo != 1 {
			return ErrInvalidBookingState
		}
		return b.proposeSplit(ctx, conn, 2, nil, allocation, now)
	})
}

func (b Booking) proposeSplit(ctx context.Context, conn *sql.Conn, round int, reason *string, allocation Allocation, now time.Time) error {
	refund, err := allocation.refund(b.LatestOffer.PriceCents)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO booking_dispute_proposals(booking_id,round_no,reason,buyer_refund_cents,proposed_at) VALUES(?,?,?,?,?)`, b.ID, round, reason, refund, now.UnixMicro())
	if err != nil {
		return err
	}
	due := now.Add(24 * time.Hour)
	return b.advance(ctx, conn, Disputed, &due, now)
}

func (d Dispute) latest() Proposal { return d.Proposals[len(d.Proposals)-1] }
func (d Dispute) waitingFor() Role {
	if d.latest().RoundNo == 1 {
		return Seller
	}
	return Buyer
}

func (s *Service) AcceptProposal(ctx context.Context, actor, id, revision int64, round int) (Booking, error) {
	return s.change(ctx, actor, id, revision, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		if b.Status != Disputed {
			return ErrInvalidBookingState
		}
		p := b.dispute.latest()
		if p.RoundNo != round {
			return ErrVersionConflict
		}
		if role != b.dispute.waitingFor() {
			return ErrForbidden
		}
		return settle(ctx, conn, id, "proposal_accepted", &round, p.BuyerRefundCents, now)
	})
}

func (s *Service) SettleEqually(ctx context.Context, actor, id, revision int64) (Booking, error) {
	return s.change(ctx, actor, id, revision, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		if role != Buyer {
			return ErrForbidden
		}
		if b.Status != Disputed || b.dispute.latest().RoundNo != 2 {
			return ErrInvalidBookingState
		}
		return settle(ctx, conn, id, "equal_split", new(2), (b.LatestOffer.PriceCents+1)/2, now)
	})
}

func settle(ctx context.Context, conn *sql.Conn, id int64, basis string, round *int, refund int64, at time.Time) error {
	if _, err := conn.ExecContext(ctx, `INSERT INTO booking_settlements(booking_id,basis,proposal_round_no,buyer_refund_cents) VALUES(?,?,?,?)`, id, basis, round, refund); err != nil {
		return err
	}
	state := Completed
	if round != nil {
		state = Settled
	}
	return oneRow(conn.ExecContext(ctx, `UPDATE bookings SET state=?,next_deadline_at=NULL,ended_at=?,updated_at=?,revision=revision+1 WHERE id=?`, state, at.UnixMicro(), at.UnixMicro(), id))
}

func (b *Booking) readOutcome(ctx context.Context, q calendar.Executor) error {
	if b.Status == Disputed || b.Status == Settled || (b.paidAt != nil && b.Status == Cancelled) {
		rows, err := q.QueryContext(ctx, `SELECT round_no,reason,buyer_refund_cents,proposed_at FROM booking_dispute_proposals WHERE booking_id=? ORDER BY round_no`, b.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p Proposal
			var reason *string
			var at int64
			if err := rows.Scan(&p.RoundNo, &reason, &p.BuyerRefundCents, &at); err != nil {
				return err
			}
			p.ProposedAt = time.UnixMicro(at).UTC()
			p.SellerPayoutCents = b.LatestOffer.PriceCents - p.BuyerRefundCents
			p.ProposedBy = Seller
			if p.RoundNo == 1 {
				p.ProposedBy = Buyer
				b.dispute = &Dispute{Reason: *reason}
			}
			if b.dispute == nil {
				return errors.New("missing initial dispute proposal")
			}
			b.dispute.Proposals = append(b.dispute.Proposals, p)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if b.Status != Cancelled && b.dispute == nil {
			return errors.New("missing dispute")
		}
	}
	if b.paidAt != nil && b.endedAt != nil {
		out := Settlement{SettledAt: *b.endedAt}
		err := q.QueryRowContext(ctx, `SELECT basis,proposal_round_no,buyer_refund_cents FROM booking_settlements WHERE booking_id=?`, b.ID).Scan(&out.Basis, &out.ProposalRoundNo, &out.BuyerRefundCents)
		if err != nil {
			return err
		}
		out.SellerPayoutCents = b.LatestOffer.PriceCents - out.BuyerRefundCents
		b.settlement = &out
	}
	return nil
}

func (b Booking) settlementActor() Role {
	switch b.settlement.Basis {
	case "buyer_confirmed", "equal_split":
		return Buyer
	case "proposal_accepted":
		return b.dispute.waitingFor()
	case "cancel_refund":
		return b.cancellation.By
	default:
		return "system"
	}
}
