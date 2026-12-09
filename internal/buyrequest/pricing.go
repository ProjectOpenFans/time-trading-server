package buyrequest

import (
	"slices"

	"time-trading-server/internal/tradeprice"
)

const (
	Rate                     = "hourly_rate_cents"
	Duration                 = "duration_minutes"
	Total                    = "expected_total_price_cents"
	ErrPricing    FieldError = "pricing"
	ErrHourlyRate FieldError = Rate
)

type PricingInput struct {
	DurationMinutes         Change[*int64] `json:"duration_minutes"`
	HourlyRateCents         Change[*int64] `json:"hourly_rate_cents"`
	ExpectedTotalPriceCents Change[*int64] `json:"expected_total_price_cents"`
	Basis                   []string       `json:"basis"`
}

type Pricing struct {
	EnteredTotalPriceCents  *int64   `json:"entered_total_price_cents,omitempty"`
	DurationMinutes         *int64   `json:"duration_minutes"`
	HourlyRateCents         *int64   `json:"hourly_rate_cents"`
	ExpectedTotalPriceCents *int64   `json:"expected_total_price_cents"`
	Basis                   []string `json:"basis"`
	ClearedField            string   `json:"cleared_field,omitempty"`
	PreferredBasis          []string `json:"preferred_basis,omitempty"`
	RateSource              string   `json:"rate_source,omitempty"`
	NeedOneOf               []string `json:"need_one_of,omitempty"`
	Issue                   string   `json:"issue,omitempty"`
	Confirmed               bool     `json:"confirmed"`
}

func (p *Pricing) field(name string) **int64 {
	switch name {
	case Duration:
		return &p.DurationMinutes
	case Rate:
		return &p.HourlyRateCents
	case Total:
		return &p.ExpectedTotalPriceCents
	}
	return nil
}

func sameNumber(a, b *int64) bool { return a == b || a != nil && b != nil && *a == *b }

func (p Pricing) RetainsValues(previous Pricing, fields map[string]bool) bool {
	if fields["basis"] && !sameBasis(p.PreferredBasis, previous.PreferredBasis) {
		return false
	}
	for _, name := range []string{Rate, Duration, Total} {
		if !fields[name] {
			continue
		}
		if !sameNumber(*p.field(name), *previous.field(name)) {
			return false
		}
		if slices.Contains(previous.Basis, name) && !slices.Contains(p.Basis, name) {
			return false
		}
	}
	return true
}

func (p *Pricing) set(name string, value *int64) {
	p.Basis = slices.DeleteFunc(p.Basis, func(s string) bool { return s == name })
	*p.field(name) = value
	if value != nil {
		p.Basis = append(p.Basis, name)
	}
}

func (p *Pricing) calculate(directed bool) {
	p.Issue = ""
	p.NeedOneOf = nil
	if p.EnteredTotalPriceCents != nil && slices.Contains(p.Basis, Total) {
		p.ExpectedTotalPriceCents = p.EnteredTotalPriceCents
	}
	p.EnteredTotalPriceCents = nil
	for _, name := range []string{Rate, Duration, Total} {
		if !slices.Contains(p.Basis, name) {
			*p.field(name) = nil
		}
	}
	if p.HourlyRateCents == nil {
		p.RateSource = ""
	}
	if len(p.Basis) < 2 {
		if directed || p.ExpectedTotalPriceCents == nil {
			p.Issue = "needs_input"
			for _, name := range []string{Duration, Rate, Total} {
				if *p.field(name) == nil {
					p.NeedOneOf = append(p.NeedOneOf, name)
				}
			}
		}
		return
	}
	var derived string
	var value int64
	switch {
	case p.DurationMinutes == nil:
		derived = Duration
		value = tradeprice.Minutes(*p.HourlyRateCents, *p.ExpectedTotalPriceCents)
	case p.ExpectedTotalPriceCents == nil:
		derived = Total
		value = tradeprice.Total(*p.DurationMinutes, *p.HourlyRateCents)
	default:
		derived = Rate
		value = tradeprice.Rate(*p.DurationMinutes, *p.ExpectedTotalPriceCents)
	}
	if value == 0 {
		p.Issue = "not_exact"
		return
	}
	if derived != p.ClearedField {
		*p.field(derived) = &value
		if derived == Rate {
			p.RateSource = "calculated"
		}
		if derived != Total {
			actual := tradeprice.Total(*p.DurationMinutes, *p.HourlyRateCents)
			if actual != *p.ExpectedTotalPriceCents {
				p.EnteredTotalPriceCents = p.ExpectedTotalPriceCents
				p.ExpectedTotalPriceCents = &actual
			}
		}
	}
}

func PreviewPricing(previous Pricing, in PricingInput, directed bool) (Pricing, error) {
	p := previous
	p.Basis = slices.Clone(previous.Basis)
	fields := []struct {
		name   string
		change Change[*int64]
	}{{Rate, in.HourlyRateCents}, {Duration, in.DurationMinutes}, {Total, in.ExpectedTotalPriceCents}}
	var cleared string
	for _, f := range fields {
		if !f.change.Set {
			continue
		}
		if f.change.Value != nil && *f.change.Value <= 0 {
			return previous, FieldError(f.name)
		}
		if f.change.Value != nil && ((f.name == Rate && !tradeprice.ValidRate(*f.change.Value)) || (f.name == Duration && *f.change.Value < tradeprice.MinMinutes)) {
			return previous, FieldError(f.name)
		}
		if f.name == Total {
			p.EnteredTotalPriceCents = nil
		}
		p.ClearedField = ""
		p.set(f.name, f.change.Value)
		if f.change.Value == nil {
			cleared = f.name
		}
		if f.name == Rate {
			p.RateSource = "buyer"
		}
	}
	if in.Basis != nil {
		p.ClearedField = ""
		if len(in.Basis) < 1 || len(in.Basis) > 2 {
			return previous, ErrPricing
		}
		for i, name := range in.Basis {
			if p.field(name) == nil || slices.Contains(in.Basis[:i], name) {
				return previous, ErrPricing
			}
		}
		p.PreferredBasis = slices.Clone(in.Basis)
	} else {
		for _, f := range fields {
			if f.change.Set && (f.change.Value == nil || !slices.Contains(p.PreferredBasis, f.name)) {
				p.PreferredBasis = nil
				break
			}
		}
	}
	if len(p.PreferredBasis) == 2 && *p.field(p.PreferredBasis[0]) != nil && *p.field(p.PreferredBasis[1]) != nil {
		p.Basis = slices.Clone(p.PreferredBasis)
	} else if len(p.Basis) > 2 {
		p.Basis = p.Basis[len(p.Basis)-2:]
	} else if cleared != "" && len(p.Basis) == 2 {
		p.ClearedField = cleared
	}
	p.calculate(directed)
	for _, field := range fields {
		if field.name == Total && sameNumber(p.EnteredTotalPriceCents, field.change.Value) {
			continue
		}
		if field.change.Set && field.change.Value != nil && !sameNumber(*p.field(field.name), field.change.Value) {
			return previous, ErrPricing
		}
	}
	if !sameNumber(previous.HourlyRateCents, p.HourlyRateCents) || !sameNumber(previous.DurationMinutes, p.DurationMinutes) ||
		!sameNumber(previous.ExpectedTotalPriceCents, p.ExpectedTotalPriceCents) || previous.RateSource != p.RateSource ||
		!sameBasis(previous.Basis, p.Basis) || !sameBasis(previous.PreferredBasis, p.PreferredBasis) {
		p.Confirmed = false
	}
	return p, nil
}

func sameBasis(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, name := range a {
		if !slices.Contains(b, name) {
			return false
		}
	}
	return true
}
