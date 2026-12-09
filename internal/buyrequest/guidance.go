package buyrequest

import (
	"fmt"
	"strings"
)

type Guidance struct {
	Step         string       `json:"step,omitempty"`
	SubjectAsked bool         `json:"subject_asked,omitempty"`
	PlaceAsked   bool         `json:"place_asked,omitempty"`
	PrivateAsked bool         `json:"private_asked,omitempty"`
	RateShown    bool         `json:"rate_shown,omitempty"`
	PriceCeiling PriceCeiling `json:"price_ceiling,omitzero"`
}

type PriceCeiling struct {
	HourlyRateCents *int64 `json:"hourly_rate_cents,omitempty"`
	TotalPriceCents *int64 `json:"total_price_cents,omitempty"`
}

func (c PriceCeiling) apply(patch PriceCeiling) PriceCeiling {
	for _, field := range []struct {
		from *int64
		to   **int64
	}{
		{patch.HourlyRateCents, &c.HourlyRateCents}, {patch.TotalPriceCents, &c.TotalPriceCents},
	} {
		if field.from == nil {
			continue
		}
		*field.to = field.from
		if *field.from == 0 {
			*field.to = nil
		}
	}
	return c
}

func (c PriceCeiling) allows(p Pricing) bool {
	if c.HourlyRateCents != nil && p.HourlyRateCents != nil && *p.HourlyRateCents > *c.HourlyRateCents {
		return false
	}
	return c.TotalPriceCents == nil || p.ExpectedTotalPriceCents == nil || *p.ExpectedTotalPriceCents <= *c.TotalPriceCents
}

type GuidanceChange struct {
	SubjectState  string
	Step          string
	PriceCeiling  PriceCeiling
	SuggestedRate *int64
}

func (g *Guidance) advance(e Editor, c *GuidanceChange) {
	if c == nil || c.Step == "" || c.Step == "none" {
		return
	}
	auto := e.Pricing.RateSource == "seller" || e.Pricing.RateSource == "suggested"
	var step string
	switch {
	case c.Step == "subject" && c.SubjectState != "clear" && (!g.SubjectAsked || c.SubjectState == "unclear"):
		step = "subject"
	case g.Step == "contract" && c.Step == "contract":
		step = "contract"
	case e.Pricing.Issue != "" || e.Pricing.ExpectedTotalPriceCents == nil || (auto && !g.RateShown):
		step = "price"
	case len(e.TimeSelection.Windows) == 0 || e.TimeSelection.Issue != "":
		step = "time"
	case !g.PlaceAsked && (e.MeetingMode == "" || e.MeetingMode == "offline" && e.Location == ""):
		step = "place"
	case !g.PrivateAsked:
		step = "private"
	default:
		step = "contract"
	}
	g.Step = step
	g.SubjectAsked = g.SubjectAsked || step == "subject"
	g.PlaceAsked = g.PlaceAsked || step == "place"
	g.PrivateAsked = g.PrivateAsked || step == "private"
	g.RateShown = g.RateShown || step == "price" && auto
}

func (e Editor) priceCeiling() PriceCeiling {
	if e.Guidance != nil {
		return e.Guidance.PriceCeiling
	}
	return PriceCeiling{}
}

func (c PriceCeiling) privateSummary() string {
	var terms []string
	for _, item := range []struct {
		cents *int64
		label string
	}{{c.HourlyRateCents, "每小时"}, {c.TotalPriceCents, "整单"}} {
		if item.cents == nil {
			continue
		}
		value := *item.cents
		yuan := fmt.Sprintf("%d", value/100)
		if value%100 != 0 {
			yuan += fmt.Sprintf(".%02d", value%100)
		}
		terms = append(terms, item.label+" ¥"+yuan)
	}
	if len(terms) == 0 {
		return ""
	}
	return "当前私密价格上限为" + strings.Join(terms, "、") + "。"
}

func updateCeilingNote(notes string, before, after PriceCeiling) string {
	previous, next := before.privateSummary(), after.privateSummary()
	if previous == next {
		return notes
	}
	if previous != "" {
		notes = strings.TrimSpace(strings.TrimSuffix(notes, previous))
	}
	if next == "" || notes == "" {
		return notes + next
	}
	return notes + "\n" + next
}
