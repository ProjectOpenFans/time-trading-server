package a2a

import (
	"strings"
	"testing"
)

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
