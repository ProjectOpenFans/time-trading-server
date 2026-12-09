package buyrequest

import (
	"errors"
	"math"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestPriceInputsAndExactDerivation(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		in                   PricingInput
		rate, minutes, total int64
		issue                string
	}{
		{"仅总预算", PricingInput{ExpectedTotalPriceCents: number(50000)}, 0, 0, 50000, ""},
		{"时价和时长", PricingInput{HourlyRateCents: number(80000), DurationMinutes: number(90)}, 80000, 90, 120000, ""},
		{"反算时长", PricingInput{HourlyRateCents: number(80000), ExpectedTotalPriceCents: number(120000)}, 80000, 90, 120000, ""},
		{"反算时价", PricingInput{DurationMinutes: number(90), ExpectedTotalPriceCents: number(120000)}, 80000, 90, 120000, ""},
		{"四舍五入到分", PricingInput{HourlyRateCents: number(10000), DurationMinutes: number(25)}, 10000, 25, 4167, ""},
		{"不足整分钟", PricingInput{HourlyRateCents: number(10000), ExpectedTotalPriceCents: number(1)}, 10000, 0, 1, "not_exact"},
		{"溢出", PricingInput{HourlyRateCents: number(math.MaxInt64 / 100 * 100), DurationMinutes: number(61)}, math.MaxInt64 / 100 * 100, 61, 0, "not_exact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := PreviewPricing(Pricing{}, tc.in, false)
			if err != nil || p.Issue != tc.issue {
				t.Fatal(p, err)
			}
			for _, val := range []struct {
				n    *int64
				want int64
			}{{p.HourlyRateCents, tc.rate}, {p.DurationMinutes, tc.minutes}, {p.ExpectedTotalPriceCents, tc.total}} {
				if val.want == 0 && val.n != nil || val.want != 0 && (val.n == nil || *val.n != val.want) {
					t.Fatal(p)
				}
			}
		})
	}
	p, err := PreviewPricing(Pricing{}, PricingInput{HourlyRateCents: number(80000)}, false)
	if err != nil || p.Issue != "needs_input" {
		t.Fatal(p, err)
	}
	p, err = PreviewPricing(p, PricingInput{DurationMinutes: number(90)}, false)
	if err != nil || *p.ExpectedTotalPriceCents != 120000 {
		t.Fatal(p, err)
	}
	p.Confirmed = true
	p, err = PreviewPricing(p, PricingInput{ExpectedTotalPriceCents: number(90000), Basis: []string{Duration, Total}}, false)
	if err != nil || *p.HourlyRateCents != 60000 || p.Confirmed {
		t.Fatal(p, err)
	}
	if _, err := PreviewPricing(p, PricingInput{HourlyRateCents: number(500), DurationMinutes: number(60), ExpectedTotalPriceCents: number(700)}, false); !errors.Is(err, ErrPricing) {
		t.Fatal(err)
	}
}

func TestDirectedEditorUsesEarlyFreeTimeAndRechecksPublish(t *testing.T) {
	s, start := newRequestService(t)
	ctx := t.Context()
	local := start.In(time.FixedZone("北京时间", 8*3600))
	early := time.Date(local.Year(), local.Month(), local.Day(), 5, 0, 0, 0, local.Location())
	add := func(from, to time.Time) calendar.Availability {
		a, err := s.calendars.Create(ctx, 2, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: from, EndAt: to}})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	first := add(early, early.Add(2*time.Hour))
	add(early.Add(3*time.Hour), early.Add(4*time.Hour))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `INSERT INTO conversations (id,scene,title,created_at,last_activity_at) VALUES (1,'buy_request','测试',0,0)`); err != nil {
		t.Fatal(err)
	}
	if err = CreateConversationDraft(ctx, tx, 1, 1, ""); err != nil {
		t.Fatal(err)
	}
	r, err := ConversationDraft(ctx, tx, 1, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	windows := []calendar.Slot{{StartAt: early, EndAt: early.Add(4 * time.Hour)}}
	e, err := s.EditConversation(ctx, tx, 1, r, EditorChanges{Draft: Patch{Title: Set("早茶"), Details: Set("餐饮交流"), MeetingMode: Set("online"), TargetUserID: number(2), TimeWindows: Set(windows)}, Pricing: PricingInput{DurationMinutes: number(180)}})
	if err != nil || e.Pricing.RateSource != "seller" || *e.ExpectedTotalPriceCents != 90000 || len(e.TimeSelection.Target.AvailableSlots) != 2 || !e.TimeSelection.Target.AvailableSlots[0].StartAt.Equal(early) {
		t.Fatal(e, err)
	}
	if _, err = s.EditConversation(ctx, tx, 1, e.BuyRequest, EditorChanges{ConfirmTime: true}); !errors.Is(err, ErrWindows) {
		t.Fatal(err)
	}
	e, err = s.EditConversation(ctx, tx, 1, e.BuyRequest, EditorChanges{Draft: Patch{TimeWindows: Set([]calendar.Slot{first.Slot})}, Pricing: PricingInput{HourlyRateCents: number(80000), DurationMinutes: number(90)}, ConfirmTime: true, ConfirmPricing: true})
	if err != nil || *e.ExpectedTotalPriceCents != 120000 || e.Pricing.RateSource != "buyer" {
		t.Fatal(e, err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = s.calendars.Delete(ctx, 2, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Publish(ctx, Owner{UserID: 1}, r.ID); !errors.Is(err, ErrWindows) {
		t.Fatalf("latest calendar: %v", err)
	}
}

func TestIncompletePricingBasisRetainsUserInputs(t *testing.T) {
	for _, basis := range [][]string{{Rate}, {Duration, Rate}} {
		p, err := PreviewPricing(Pricing{}, PricingInput{HourlyRateCents: number(80000), Basis: basis}, false)
		if err != nil || p.HourlyRateCents == nil || *p.HourlyRateCents != 80000 || p.Issue != "needs_input" {
			t.Fatal(p, err)
		}
		p, err = PreviewPricing(p, PricingInput{DurationMinutes: number(90)}, false)
		if err != nil || p.ExpectedTotalPriceCents == nil || *p.ExpectedTotalPriceCents != 120000 {
			t.Fatal(p, err)
		}
	}
}

func TestBudgetFloorsDurationAndKeepsOriginalForRateEdits(t *testing.T) {
	p, err := PreviewPricing(Pricing{}, PricingInput{HourlyRateCents: number(90000), ExpectedTotalPriceCents: number(50000)}, true)
	if err != nil || p.Issue != "" || *p.DurationMinutes != 33 || *p.ExpectedTotalPriceCents != 49500 || *p.EnteredTotalPriceCents != 50000 {
		t.Fatal(p, err)
	}
	p, err = PreviewPricing(p, PricingInput{HourlyRateCents: number(60000)}, true)
	if err != nil || *p.DurationMinutes != 50 || *p.ExpectedTotalPriceCents != 50000 {
		t.Fatal(p, err)
	}
	p, err = PreviewPricing(p, PricingInput{ExpectedTotalPriceCents: number(4999)}, true)
	if err != nil || p.Issue == "" || p.DurationMinutes != nil {
		t.Fatal(p, err)
	}
}

func TestClearingDerivedPriceKeepsTheTwoInputs(t *testing.T) {
	p, err := PreviewPricing(Pricing{}, PricingInput{DurationMinutes: number(90), ExpectedTotalPriceCents: number(120000)}, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err = PreviewPricing(p, PricingInput{HourlyRateCents: Set((*int64)(nil))}, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err = PreviewPricing(p, PricingInput{}, false)
	if err != nil || p.HourlyRateCents != nil || p.DurationMinutes == nil || *p.DurationMinutes != 90 || p.ExpectedTotalPriceCents == nil || *p.ExpectedTotalPriceCents != 120000 {
		t.Fatal(p, err)
	}
}

func TestBudgetRetainsOriginalAcrossEditorTurns(t *testing.T) {
	p, err := PreviewPricing(Pricing{}, PricingInput{DurationMinutes: number(45), ExpectedTotalPriceCents: number(10000)}, true)
	if err != nil || *p.HourlyRateCents != 13300 || *p.ExpectedTotalPriceCents != 9975 {
		t.Fatal(p, err)
	}
	p, err = PreviewPricing(p, PricingInput{DurationMinutes: number(25)}, true)
	if err != nil || *p.HourlyRateCents != 24000 || *p.ExpectedTotalPriceCents != 10000 {
		t.Fatal(p, err)
	}
	r := BuyRequest{DurationMinutes: new(int64(25)), HourlyRateCents: new(int64(10100)), ExpectedTotalPriceCents: new(int64(4208))}
	p, err = initialPricing(r, nil)
	if err != nil || *p.HourlyRateCents != 10100 || *p.ExpectedTotalPriceCents != 4208 {
		t.Fatal(p, err)
	}
}
