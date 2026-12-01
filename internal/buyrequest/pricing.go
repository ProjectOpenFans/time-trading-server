package buyrequest

import (
	"math/big"
	"slices"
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
	DurationMinutes         *int64   `json:"duration_minutes"`
	HourlyRateCents         *int64   `json:"hourly_rate_cents"`
	ExpectedTotalPriceCents *int64   `json:"expected_total_price_cents"`
	Basis                   []string `json:"basis"`
	RateSource              string   `json:"rate_source,omitempty"`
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

func (p *Pricing) set(name string, value *int64) {
	p.Basis = slices.DeleteFunc(p.Basis, func(s string) bool { return s == name })
	*p.field(name) = value
	if value != nil {
		p.Basis = append(p.Basis, name)
	}
}

func exactRatio(a, b, d int64) *int64 {
	var product, remainder big.Int
	product.Mul(big.NewInt(a), big.NewInt(b))
	product.QuoRem(&product, big.NewInt(d), &remainder)
	if remainder.Sign() != 0 || !product.IsInt64() || product.Sign() <= 0 {
		return nil
	}
	return new(product.Int64())
}

func (p *Pricing) calculate(directed bool) {
	p.Issue = ""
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
		}
		return
	}
	switch {
	case p.DurationMinutes == nil:
		p.DurationMinutes = exactRatio(*p.ExpectedTotalPriceCents, 60, *p.HourlyRateCents)
	case p.ExpectedTotalPriceCents == nil:
		p.ExpectedTotalPriceCents = exactRatio(*p.DurationMinutes, *p.HourlyRateCents, 60)
	default:
		p.HourlyRateCents = exactRatio(*p.ExpectedTotalPriceCents, 60, *p.DurationMinutes)
		if p.HourlyRateCents != nil {
			p.RateSource = "calculated"
		}
	}
	if p.DurationMinutes == nil || p.HourlyRateCents == nil || p.ExpectedTotalPriceCents == nil {
		p.Issue = "not_exact"
	}
}

func PreviewPricing(previous Pricing, in PricingInput, directed bool) (Pricing, error) {
	p := previous
	p.Basis = slices.Clone(previous.Basis)
	fields := []struct {
		name   string
		change Change[*int64]
	}{{Rate, in.HourlyRateCents}, {Duration, in.DurationMinutes}, {Total, in.ExpectedTotalPriceCents}}
	var cleared bool
	specified := 0
	for _, f := range fields {
		if !f.change.Set {
			continue
		}
		if f.change.Value != nil && *f.change.Value <= 0 {
			return previous, FieldError(f.name)
		}
		p.set(f.name, f.change.Value)
		if f.change.Value == nil {
			cleared = true
		} else {
			specified++
		}
		if f.name == Rate {
			p.RateSource = "buyer"
		}
	}
	if in.Basis != nil {
		if len(in.Basis) != 2 || in.Basis[0] == in.Basis[1] {
			return previous, ErrPricing
		}
		for _, name := range in.Basis {
			ptr := p.field(name)
			if ptr == nil || *ptr == nil {
				return previous, ErrPricing
			}
		}
		p.Basis = slices.Clone(in.Basis)
	} else if len(p.Basis) > 2 {
		p.Basis = p.Basis[len(p.Basis)-2:]
	} else if cleared && len(p.Basis) == 2 {
		p.Basis = p.Basis[1:]
	}
	p.calculate(directed)
	if specified == 3 {
		for _, f := range fields {
			if !sameNumber(*p.field(f.name), f.change.Value) {
				return previous, ErrPricing
			}
		}
	}
	if !sameNumber(previous.HourlyRateCents, p.HourlyRateCents) || !sameNumber(previous.DurationMinutes, p.DurationMinutes) ||
		!sameNumber(previous.ExpectedTotalPriceCents, p.ExpectedTotalPriceCents) || previous.RateSource != p.RateSource ||
		!sameBasis(previous.Basis, p.Basis) {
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
