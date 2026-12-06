package booking

import "time"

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
