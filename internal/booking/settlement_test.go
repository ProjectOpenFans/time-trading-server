package booking

import (
	"errors"
	"testing"
	"time"
)

func fundedContract(t *testing.T, f *bookingFixture) Booking {
	t.Helper()
	ctx := t.Context()
	f.slot.EndAt = f.slot.StartAt.Add(23 * time.Minute)
	f.open(t, 2, f.slot)
	in := f.offer(t, 1, 2, f.slot)
	in.HourlyRateCents = 26100
	b, err := f.Create(ctx, 1, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []int64{2, 1} {
		b, err = f.Sign(ctx, actor, b.ID, b.Version, 1)
		if err != nil {
			t.Fatal(err)
		}
	}
	return f.pay(t, b)
}

func TestDisputeRoundsAndOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name          string
		counter       bool
		action, basis string
		refund        int64
		round         int
		state         Status
	}{
		{"seller accepts", false, "accept", "proposal_accepted", 10005, 1, Settled},
		{"seller silent", false, "timeout", "response_timeout", 10005, 1, Settled},
		{"buyer accepts zero refund", true, "accept", "proposal_accepted", 0, 2, Settled},
		{"buyer silent", true, "timeout", "response_timeout", 0, 2, Settled},
		{"buyer explicitly splits odd cent", true, "equal", "equal_split", 5003, 2, Settled},
		{"seller cancels first round", false, "cancel", "cancel_refund", 10005, 0, Cancelled},
		{"seller cancels second round", true, "cancel", "cancel_refund", 10005, 0, Cancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBookingFixture(t)
			ctx := t.Context()
			b := fundedContract(t, f)
			f.clock = f.slot.EndAt.Add(48*time.Hour - time.Minute)
			b, err := f.OpenDispute(ctx, 1, b.ID, b.Version, "时长不足", Allocation{BuyerRefundBPS: new(int64(10000))})
			if err != nil {
				t.Fatal(err)
			}
			due := f.clock.Add(24 * time.Hour)
			f.clock = f.clock.Add(time.Hour)
			b, err = f.Get(ctx, 1, b.ID)
			if err != nil || b.Status != Disputed || b.Detail(1).NextDeadline.At != due || b.Detail(2).WaitingFor[0] != Seller {
				t.Fatal(b, err)
			}
			actor := int64(2)
			if tc.counter {
				actor = 1
				b, err = f.Counter(ctx, 2, b.ID, b.Version, Allocation{BuyerRefundCents: new(int64(0))})
				if err != nil {
					t.Fatal(err)
				}
				due = f.clock.Add(24 * time.Hour)
				if b.Detail(2).WaitingFor[0] != Buyer || b.Detail(1).NextDeadline.At != due {
					t.Fatal(b.Detail(1))
				}
				if _, err := f.AcceptProposal(ctx, 1, b.ID, b.Version, 1); !errors.Is(err, ErrVersionConflict) {
					t.Fatal(err)
				}
			}
			ended := f.clock
			switch tc.action {
			case "timeout":
				f.clock = due
				if _, err := f.AcceptProposal(ctx, actor, b.ID, b.Version, tc.round); !errors.Is(err, ErrVersionConflict) {
					t.Fatal(err)
				}
				f.clock = f.clock.Add(40 * time.Hour)
				b, err = f.Get(ctx, 1, b.ID)
				ended = due
			case "cancel":
				b, err = f.Cancel(ctx, 2, b.ID, b.Version)
			case "accept":
				b, err = f.AcceptProposal(ctx, actor, b.ID, b.Version, tc.round)
			case "equal":
				b, err = f.SettleEqually(ctx, 1, b.ID, b.Version)
			}
			if err != nil {
				t.Fatal(err)
			}
			d := b.Detail(1)
			s := d.Settlement
			if d.Status != tc.state || s == nil || s.Basis != tc.basis || s.BuyerRefundCents != tc.refund || s.SellerPayoutCents != 10005-tc.refund || s.SettledAt != ended || d.NextDeadline != nil || *d.ChatClosesAt != ended.Add(24*time.Hour) {
				t.Fatal(d)
			}
			if tc.round == 0 && s.ProposalRoundNo != nil || tc.round != 0 && (s.ProposalRoundNo == nil || *s.ProposalRoundNo != tc.round) {
				t.Fatal(s)
			}
			if d.Dispute.Reason != "时长不足" || d.Dispute.Proposals[0].BuyerRefundCents != 10005 || len(d.Dispute.Proposals) != map[bool]int{true: 2, false: 1}[tc.counter] {
				t.Fatal(d.Dispute)
			}
			if _, err := f.OpenDispute(ctx, 1, b.ID, b.Version, "再申请", Allocation{BuyerRefundCents: new(int64(1))}); !errors.Is(err, ErrInvalidBookingState) {
				t.Fatal(err)
			}
		})
	}
}

func TestCompletionWindowAndAutomaticRelease(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		f := newBookingFixture(t)
		ctx := t.Context()
		b := fundedContract(t, f)
		f.clock = f.slot.StartAt.Add(-time.Microsecond)
		if _, err := f.Complete(ctx, 1, b.ID, b.Version); !errors.Is(err, ErrInvalidBookingState) {
			t.Fatal(err)
		}
		if _, err := f.OpenDispute(ctx, 1, b.ID, b.Version, "提前", Allocation{BuyerRefundCents: new(int64(0))}); !errors.Is(err, ErrInvalidBookingState) {
			t.Fatal(err)
		}
		f.clock = f.slot.StartAt
		var err error
		at := f.clock
		basis := "buyer_confirmed"
		if automatic {
			at = f.slot.EndAt.Add(48 * time.Hour)
			f.clock = at.Add(-time.Microsecond)
			held, err := f.Get(ctx, 1, b.ID)
			if err != nil || held.Detail(1).Status != "awaiting_release" {
				t.Fatal(held, err)
			}
			f.clock = at.Add(7 * 24 * time.Hour)
			if err := ProcessDeadlines(ctx, f.db, f.clock); err != nil {
				t.Fatal(err)
			}
			b, err = f.Get(ctx, 1, b.ID)
			basis = "auto_release"
		} else {
			b, err = f.Complete(ctx, 1, b.ID, b.Version)
		}
		if err != nil || b.Status != Completed || b.settlement.SellerPayoutCents != 10005 || b.settlement.Basis != basis || b.settlement.SettledAt != at {
			t.Fatal(b, err)
		}
		var n int
		if err := f.db.QueryRow("SELECT count(*) FROM calendar_events WHERE booking_id=?", b.ID).Scan(&n); err != nil || n != 2 {
			t.Fatal(n, err)
		}
	}
}

func TestAllocationValidationAndRacingSettlement(t *testing.T) {
	f := newBookingFixture(t)
	ctx := t.Context()
	b := fundedContract(t, f)
	f.clock = f.slot.StartAt
	for _, a := range []Allocation{{}, {BuyerRefundCents: new(int64(-1))}, {BuyerRefundCents: new(int64(10006))}, {BuyerRefundBPS: new(int64(10001))}, {BuyerRefundCents: new(int64(1)), BuyerRefundBPS: new(int64(1))}} {
		if _, err := f.OpenDispute(ctx, 1, b.ID, b.Version, "原因", a); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal(a, err)
		}
	}
	a := Allocation{BuyerRefundBPS: new(int64(5000))}
	if _, err := f.OpenDispute(ctx, 2, b.ID, b.Version, "原因", a); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := f.OpenDispute(ctx, 1, b.ID, b.Version, "   ", a); !errors.Is(err, ErrInvalidRequest) {
		t.Fatal(err)
	}
	b, err := f.OpenDispute(ctx, 1, b.ID, b.Version, "原因", a)
	if err != nil || b.dispute.latest().BuyerRefundCents != 5003 {
		t.Fatal(b, err)
	}
	if _, err := f.AcceptProposal(ctx, 1, b.ID, b.Version, 1); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := f.SettleEqually(ctx, 1, b.ID, b.Version); !errors.Is(err, ErrInvalidBookingState) {
		t.Fatal(err)
	}
	results := concurrentWrites(func() (Booking, error) { return f.Cancel(ctx, 2, b.ID, b.Version) }, func() (Booking, error) { return f.AcceptProposal(ctx, 2, b.ID, b.Version, 1) })
	if (results[0] == nil) == (results[1] == nil) {
		t.Fatal(results)
	}
	for _, err := range results {
		if err != nil && !errors.Is(err, ErrVersionConflict) {
			t.Fatal(err)
		}
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM booking_settlements WHERE booking_id=?", b.ID).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	retry, err := f.ConfirmPayment(ctx, 1, b.ID, b.Version-1)
	if err != nil || retry.settlement == nil || retry.Version != b.Version+1 {
		t.Fatal(retry, err)
	}
}
