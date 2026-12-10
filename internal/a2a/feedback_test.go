package a2a

import (
	"strings"
	"testing"
)

func TestProposalAllowsHighRateWithinContractTotal(t *testing.T) {
	rate, total, rejection := price(5, new(int64(1_200_000_000)), nil)
	if rejection != "" || rate != 1_200_000_000 || total != 100_000_000 {
		t.Fatal(rate, total, rejection)
	}
	if _, _, rejection := price(5, new(int64(1_200_000_100)), nil); rejection == "" {
		t.Fatal("accepted a computed total over one million yuan")
	}
	if _, _, rejection := price(60, nil, new(int64(100_000_001))); rejection == "" {
		t.Fatal("accepted a proposed total over one million yuan")
	}
}

func TestDirectedPriceFeedbackRequiresComparableOffers(t *testing.T) {
	buyer := Contract{ProposedBy: Buyer, Details: "线上点评三张作品", HourlyRateCents: 10000, TotalPriceCents: 5000}
	seller := buyer
	seller.ProposedBy, seller.HourlyRateCents, seller.TotalPriceCents = Seller, 12000, 6000
	turns := []Turn{{Side: Buyer, Contract: &buyer}, {Side: Seller, Contract: &seller}}
	blocker, _ := feedback(Declined, turns)
	if !strings.Contains(blocker, "总价不同") {
		t.Fatal(blocker)
	}
	seller.Details = "线下拍摄一组人像"
	blocker, _ = feedback(Declined, turns)
	if strings.Contains(blocker, "总价") {
		t.Fatal("different services were reported as a price disagreement", blocker)
	}
}
