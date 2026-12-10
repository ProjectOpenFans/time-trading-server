package a2a

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/testfixture"
	"time-trading-server/internal/trademanagement"
)

func TestPrivateHistoryWeeklyMinutesAndMissingProfiles(t *testing.T) {
	f := newFixture(t, "买家备注", "卖家倾向", nil)
	f.publish()
	j, err := f.claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	monday := time.Date(2030, 1, 7, 0, 0, 0, 0, beijing)
	trade := func(start time.Time, paid bool) {
		t.Helper()
		end := start.Add(30 * time.Minute)
		id, err := testfixture.Booking(t.Context(), f.db, 3, 2, nil, start, end, start.Add(-24*time.Hour), "其他客户的姓名与主题")
		if err != nil {
			t.Fatal(err)
		}
		if paid {
			if err := testfixture.AcceptBoth(t.Context(), f.db, id, start.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			f.exec("UPDATE bookings SET state='paid',paid_at=?,final_version_no=1,next_deadline_at=? WHERE id=?", start.Add(-time.Hour).UnixMicro(), end.Add(72*time.Hour).UnixMicro(), id)
		}
	}
	for i := 1; i <= 6; i++ {
		trade(monday.AddDate(0, 0, -i), true)
	}
	trade(monday.Add(-15*time.Minute), true)
	trade(monday.AddDate(0, 0, 7).Add(-20*time.Minute), true)
	trade(monday.Add(24*time.Hour), false)
	c, err := f.loadCase(t.Context(), j)
	if err != nil {
		t.Fatal(err)
	}
	var seller struct {
		Sold    int              `json:"本周已卖出分钟"`
		History []map[string]any `json:"其他交易记录"`
	}
	if json.Unmarshal(mustJSON(t, c.SellerPrivate), &seller) != nil || seller.Sold != 35 || len(seller.History) != 5 || len(seller.History[0]) != 4 || strings.Contains(string(mustJSON(t, c.SellerPrivate)), "其他客户") || strings.Contains(string(mustJSON(t, c.BuyerPrivate)), "seller") {
		t.Fatal("incorrect week or private history", seller)
	}
	if _, err := f.db.ExecContext(t.Context(), "DELETE FROM seller_listings WHERE user_id=2"); err == nil {
		t.Fatal("removed the listing used by a directed request")
	}
	f.exec("DELETE FROM profiles WHERE user_id=1")
	c, err = f.loadCase(t.Context(), j)
	if err != nil || c.Buyer.Name != "委托人" || !strings.Contains(string(mustJSON(t, c.SellerPrivate)), "卖家倾向") || c.Seller.Rate == nil {
		t.Fatal(err, c.Buyer, c.Seller)
	}
}

func TestNegotiableSlotsExcludeBothCalendarsAndSplitMidnight(t *testing.T) {
	f := newFixture(t, "", "", nil)
	midnight := time.Date(2030, 1, 10, 0, 0, 0, 0, beijing)
	window := calendar.Slot{StartAt: midnight.Add(-30 * time.Minute), EndAt: midnight.Add(30 * time.Minute)}
	if _, err := f.cal.Create(t.Context(), 2, calendar.AvailabilityInput{Slot: window}); err != nil {
		t.Fatal(err)
	}
	for _, busy := range []struct {
		user       int64
		start, end int
	}{{1, -25, -15}, {2, 5, 15}} {
		start, end := midnight.Add(time.Duration(busy.start)*time.Minute), midnight.Add(time.Duration(busy.end)*time.Minute)
		id, err := testfixture.Booking(t.Context(), f.db, busy.user, 3, nil, start, end, f.now(), "已占")
		if err != nil {
			t.Fatal(err)
		}
		f.exec("INSERT INTO calendar_events(user_id,booking_id,title,start_at,end_at,created_at) VALUES(?,?,?,?,?,?)", busy.user, id, "已占", start.Unix(), end.Unix(), f.now().UnixMicro())
	}
	got, err := calendar.NegotiationSlots(t.Context(), f.db, 1, 2, calendar.Window{From: window.StartAt, To: window.EndAt}, f.now())
	if err != nil || len(got) != 4 {
		t.Fatal(got, err)
	}
	for i, span := range [][2]int{{-30, -25}, {-15, 0}, {0, 5}, {15, 30}} {
		if !got[i].StartAt.Equal(midnight.Add(time.Duration(span[0])*time.Minute)) || !got[i].EndAt.Equal(midnight.Add(time.Duration(span[1])*time.Minute)) {
			t.Fatal(got)
		}
	}
}

func TestRebookingRoundedAgreementKeepsItsRate(t *testing.T) {
	f := newFixture(t, "", "", nil)
	f.publish()
	j, err := f.claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p := propose(formatTime(f.slot.StartAt))
	p.Contract.HourlyRateCents = new(int64(10100))
	c, why := p.Contract.contract(Buyer, []calendar.Slot{f.slot})
	if why != "" {
		t.Fatal(why)
	}
	if _, err = f.agree(t.Context(), j, c, []Turn{{Side: Buyer, Number: 1, Choice: Propose, Contract: &c, Message: p.Message, At: f.now()}, {Side: Seller, Number: 1, Choice: Accept, Message: "同意", At: f.now()}}); err != nil {
		t.Fatal(err)
	}
	id := f.number("SELECT id FROM bookings")
	b, err := f.bookings.Get(t.Context(), 2, id)
	if err != nil {
		t.Fatal(err)
	}
	if err = testfixture.ReadyFile(t.Context(), f.db, 2, "trade", "seller-photo"); err != nil {
		t.Fatal(err)
	}
	terms := b.Versions[0].Terms.VersionInput
	terms.AttachmentFileIDs = []string{"seller-photo"}
	b, err = f.bookings.Propose(t.Context(), 2, id, b.Version, 1, terms)
	if err != nil {
		t.Fatal(err)
	}
	b, err = f.bookings.Sign(t.Context(), 1, id, b.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	b, err = f.bookings.ConfirmPayment(t.Context(), 1, id, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return f.slot.EndAt.Add(time.Minute) }
	service := booking.NewServiceWithClock(f.db, f.cal, now)
	b, err = service.Complete(t.Context(), 1, id, b.Version)
	if err != nil {
		t.Fatal(err)
	}
	requests := buyrequest.NewServiceWithClock(f.db, f.cal, now)
	draft, _, err := requests.Rebook(t.Context(), 1, id, "again")
	if err != nil {
		t.Fatal(err)
	}
	slot := calendar.Slot{StartAt: f.slot.StartAt.Add(24 * time.Hour), EndAt: f.slot.EndAt.Add(24 * time.Hour)}
	if _, err = f.cal.Create(t.Context(), 2, calendar.AvailabilityInput{Slot: slot}); err != nil {
		t.Fatal(err)
	}
	owner := buyrequest.Owner{UserID: 1}
	if _, err = requests.Update(t.Context(), owner, draft, buyrequest.Patch{PrivateNotes: buyrequest.Set("希望周二见面"), TimeWindows: buyrequest.Set([]calendar.Slot{slot})}); err != nil {
		t.Fatal(err)
	}
	r, err := requests.Publish(t.Context(), owner, draft)
	if err != nil || *r.HourlyRateCents != 10100 || *r.ExpectedTotalPriceCents != 4208 || r.Title != c.Title || r.Location != c.LocationAddress {
		t.Fatal(r, err)
	}

	f.now = now
	job, err := f.claim(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = f.end(t.Context(), job, Declined, nil); err != nil {
		t.Fatal(err)
	}
	trades := trademanagement.NewWithClock(f.db, now)
	copyID, created, err := trades.Reissue(t.Context(), 1, draft, "second-try")
	if err != nil || !created {
		t.Fatal(err)
	}
	copy, err := requests.Update(t.Context(), owner, copyID, buyrequest.Patch{AttachmentFileIDs: buyrequest.Set([]string{"seller-photo"})})
	if err != nil || len(copy.Attachments) != 1 || copy.PrivateNotes != r.PrivateNotes || *copy.HourlyRateCents != 10100 || *copy.TargetUserID != 2 {
		t.Fatal(copy, err)
	}
	copy, err = requests.Update(t.Context(), owner, copyID, buyrequest.Patch{TargetUserID: buyrequest.Set[*int64](nil)})
	if err != nil || len(copy.Attachments) != 0 {
		t.Fatal(copy, err)
	}
	if err = requests.Delete(t.Context(), owner, copyID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = trades.Reissue(t.Context(), 1, draft, "second-try"); !errors.Is(err, buyrequest.ErrReissueDraftDeleted) {
		t.Fatal(err)
	}
}
