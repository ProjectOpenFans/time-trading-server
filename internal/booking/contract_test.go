package booking

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"time-trading-server/internal/contract"
)

func TestContractVersionsFreezeFullTermsAndSignatures(t *testing.T) {
	f := newBookingFixture(t)
	f.open(t, 2, f.slot)
	b := f.neutral(t, 1, 2, f.slot)
	original := b.current()
	terms := original.Terms.VersionInput
	terms.Details = "约定在一号门集合"
	terms.MeetingMode = "offline"
	terms.Location = new("一号门")
	terms.Attachments = []contract.Attachment{{Name: "路线", URL: "https://example.org/map", SizeBytes: new(int64(72))}}
	b, err := f.Propose(t.Context(), 2, b.ID, b.Version, 1, terms)
	if err != nil {
		t.Fatal(err)
	}
	d := b.Detail(1)
	if !reflect.DeepEqual(d.Contract.Versions[0], original) || !reflect.DeepEqual(b.current().Terms.VersionInput, terms) || b.current().AcceptedAt.Seller == nil || b.current().AcceptedAt.Buyer != nil {
		t.Fatal(d)
	}
	if _, err := f.Propose(t.Context(), 1, b.ID, b.Version, 1, terms); !errors.Is(err, ErrVersionConflict) {
		t.Fatal(err)
	}
	if _, err := f.Sign(t.Context(), 1, b.ID, b.Version, 1); !errors.Is(err, ErrVersionConflict) {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Minute)
	final, err := f.Sign(t.Context(), 1, b.ID, b.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	d = final.Detail(2)
	if d.Status != AwaitingPayment || *d.Contract.FinalVersionNo != 2 || !d.Contract.FinalizedAt.Equal(f.clock) || d.Contract.RemainingProposals.Seller != 2 || d.Payment.AmountCents != terms.HourlyRateCents {
		t.Fatal(d)
	}
}
