package trademanagement

import (
	"errors"
	"sync"
	"testing"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/testfixture"
)

func TestMatchingDecisionIsAtomicAcrossBookings(t *testing.T) {
	f := newTrades(t)
	ctx := t.Context()
	id := f.publish(t, nil, f.slot)
	a := f.create(t, id, 2, nil)
	b := f.create(t, id, 3, nil)
	first := f.detail(t, id)
	for _, actor := range []int64{1, 3} {
		var err error
		b, err = f.bookings.Sign(ctx, actor, b.ID, b.Version, 1)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.bookings.ConfirmPayment(ctx, 1, b.ID, b.Version); err != nil {
		t.Fatal(err)
	}
	current := f.detail(t, id)
	for _, rev := range []int64{first.BuyRequest.Revision, current.BuyRequest.Revision} {
		if _, err := f.management.UpdateMatching(ctx, 1, id, rev, true, []int64{a.ID, b.ID}); !errors.Is(err, ErrRevisionConflict) {
			t.Fatal(err)
		}
		d := f.detail(t, id)
		if !d.Matching.Open || d.Bookings[0].Status != "negotiating" || d.Matching.SlotsUsed != 2 || d.BuyRequest.Revision != current.BuyRequest.Revision {
			t.Fatal(d)
		}
	}
	if _, err := f.management.UpdateMatching(ctx, 4, id, current.BuyRequest.Revision, true, []int64{a.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	result, err := f.management.UpdateMatching(ctx, 1, id, current.BuyRequest.Revision, true, []int64{a.ID})
	if err != nil || result.Matching.Open || result.Matching.SlotsUsed != 1 || result.Bookings[0].Status != "cancelled" || result.Bookings[1].Status != "scheduled" || result.BuyRequest.Revision != current.BuyRequest.Revision+2 {
		t.Fatal(result, err)
	}
}

func TestRebookingCopiesFinalTermsDeduplicatesAndRemembersDeletion(t *testing.T) {
	f := newTrades(t)
	ctx := t.Context()
	if err := testfixture.ReadyFile(ctx, f.db, 1, "trade", "buyer-brief"); err != nil {
		t.Fatal(err)
	}
	id := f.publish(t, nil, f.slot, "buyer-brief")
	b := f.create(t, id, 2, nil)
	terms := b.Versions[0].Terms.VersionInput
	terms.MeetingMode = "offline"
	terms.Location = new("一号门")
	terms.Title = "新的标题"
	terms.Details = "已签署的详情"
	if err := testfixture.ReadyFile(t.Context(), f.db, 2, "trade", "seller-map"); err != nil {
		t.Fatal(err)
	}
	terms.AttachmentFileIDs = []string{"seller-map", "buyer-brief"}
	b, err := f.bookings.Propose(ctx, 2, b.ID, b.Version, 1, terms)
	if err != nil {
		t.Fatal(err)
	}
	b, err = f.bookings.Sign(ctx, 1, b.ID, b.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	b, err = f.bookings.ConfirmPayment(ctx, 1, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.requests.Rebook(ctx, 1, b.ID, "early"); !errors.Is(err, booking.ErrInvalidBookingState) {
		t.Fatal(err)
	}
	f.now = f.slot.StartAt
	b, err = f.bookings.Complete(ctx, 1, b.ID, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.requests.Rebook(ctx, 2, b.ID, "mine"); !errors.Is(err, booking.ErrForbidden) {
		t.Fatal(err)
	}
	if _, _, err := f.requests.Rebook(ctx, 3, b.ID, "mine"); !errors.Is(err, booking.ErrNotFound) {
		t.Fatal(err)
	}
	before := f.detail(t, id)
	var ids [2]int64
	var created [2]bool
	var errs [2]error
	var group sync.WaitGroup
	for i := range ids {
		group.Go(func() { ids[i], created[i], errs[i] = f.requests.Rebook(ctx, 1, b.ID, "one-click") })
	}
	group.Wait()
	if errs[0] != nil || errs[1] != nil || ids[0] != ids[1] || created[0] == created[1] {
		t.Fatal(ids, created, errs)
	}
	owner := buyrequest.Owner{UserID: 1}
	draft, err := f.requests.Get(ctx, owner, ids[0])
	if err != nil || draft.Status != "draft" || *draft.TargetUserID != 2 || draft.Title != terms.Title || draft.Details != terms.Details || draft.Location != *terms.Location || len(draft.Attachments) != 2 || draft.Attachments[0].FileID != "seller-map" || draft.Attachments[1].FileID != "buyer-brief" || *draft.HourlyRateCents != terms.HourlyRateCents || len(draft.TimeWindows) != 0 || draft.PrivateNotes != "" {
		t.Fatal(draft, err)
	}
	patch := buyrequest.Patch{AttachmentFileIDs: buyrequest.Set(terms.AttachmentFileIDs)}
	if _, err := f.requests.Update(ctx, owner, draft.ID, patch); err != nil {
		t.Fatal(err)
	}
	patch.TargetUserID = buyrequest.Set(new(int64(3)))
	changed, err := f.requests.Update(ctx, owner, draft.ID, patch)
	if err != nil || len(changed.Attachments) != 1 || changed.Attachments[0].FileID != "buyer-brief" {
		t.Fatal(changed, err)
	}
	if _, err := f.requests.Update(ctx, owner, draft.ID, patch); !errors.Is(err, buyrequest.ErrAttachments) {
		t.Fatal(err)
	}
	if err := f.requests.Delete(ctx, owner, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.requests.Rebook(ctx, 1, b.ID, "one-click"); !errors.Is(err, buyrequest.ErrRebookDraftDeleted) {
		t.Fatal(err)
	}
	fresh, createdNew, err := f.requests.Rebook(ctx, 1, b.ID, "another-click")
	if err != nil || !createdNew || fresh == ids[0] {
		t.Fatal(fresh, err)
	}
	if after := f.detail(t, id); after.Matching.SlotsUsed != 1 || after.Progress.FirstPaidAt == nil || before.BuyRequest.Revision != after.BuyRequest.Revision {
		t.Fatal(after)
	}
}
