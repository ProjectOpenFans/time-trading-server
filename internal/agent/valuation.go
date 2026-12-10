package agent

import (
	"context"
	"math"
	"slices"
	"strings"

	"time-trading-server/internal/discovery"
)

var hourlyYuan = [...]int64{
	100, 110, 110, 120, 120, 130, 140, 140, 150, 160, 170, 170,
	180, 190, 200, 210, 220, 230, 250, 260, 270, 280, 300, 310,
	330, 350, 360, 380, 400, 420, 440, 460, 490, 500, 550, 550,
	600, 600, 650, 700, 700, 750, 800, 850, 850, 900, 950, 1000,
	1050, 1100, 1150, 1250, 1300, 1350, 1400, 1500, 1550, 1650, 1750, 1800,
	1900, 2000, 2100, 2200, 2300, 2450, 2550, 2700, 2800, 2950, 3100, 3250,
	3400, 3600,
}

type hourlyScores = struct {
	Brand    int64 `json:"brand"`
	Charm    int64 `json:"charm"`
	City     int64 `json:"city"`
	Level    int64 `json:"level"`
	Proof    int64 `json:"proof"`
	Reach    int64 `json:"reach"`
	Scarcity int64 `json:"scarcity"`
	Skills   int64 `json:"skills"`
	Stakes   int64 `json:"stakes"`
}

func hourlyRate(s *hourlyScores, city *string) (int64, error) {
	if s == nil {
		return 0, nil
	}
	if s.Skills < 0 || s.Skills > 5 {
		return 0, ErrInvalidOutput
	}
	switch s.City {
	case 0, -2, -3, -7, -11:
	default:
		return 0, ErrInvalidOutput
	}
	cityPoints := s.City
	if city != nil {
		switch discovery.NormalizeCity(*city) {
		case "":
			cityPoints = -2
		case "北京", "上海", "广州", "深圳":
			cityPoints = 0
		case "杭州", "成都", "南京", "武汉", "苏州", "西安", "重庆":
			cityPoints = -3
		}
	}
	points := int(s.Skills + cityPoints)
	for _, scale := range []struct {
		level  int64
		points []int
	}{
		{s.Level - 1, []int{-17, -8, 0, 8, 17}},
		{s.Proof, []int{-3, 0}},
		{s.Scarcity, []int{-2, 0, 2, 4}},
		{s.Stakes, []int{-5, 0, 6, 8}},
		{s.Brand, []int{-2, 0, 2, 5, 6}},
		{s.Reach, []int{0, 2, 5, 8}},
		{s.Charm, []int{-2, 0, 4, 8}},
	} {
		if scale.level < 0 || scale.level >= int64(len(scale.points)) {
			return 0, ErrInvalidOutput
		}
		points += scale.points[scale.level]
	}
	index := max(0, min(len(hourlyYuan)-1, points+28))
	return 100 * hourlyYuan[index], nil
}

func (o HourlyValuationOutput) Quote(city string) (discovery.Valuation, error) {
	rate, err := hourlyRate(o.Scores, &city)
	if err != nil {
		return discovery.Valuation{}, err
	}
	return discovery.Valuation{SuggestedHourlyRateCents: rate, Explanation: o.Explanation, TagSuggestions: o.TagSuggestions}, nil
}

type NeedQuote struct {
	IndependentHourlyRateCents int64  `json:"independent_hourly_rate_cents"`
	SuggestedHourlyRateCents   int64  `json:"suggested_hourly_rate_cents"`
	Basis                      string `json:"basis"`
}

func (c *Client) ValueNeed(ctx context.Context, input NeedValuationInput) (NeedQuote, error) {
	return retryScoring(ctx, nil, func() (NeedQuote, error) {
		out, err := c.NeedValuation(ctx, input)
		if err != nil {
			return NeedQuote{}, err
		}
		return out.Quote(input)
	})
}

func needMarket(input NeedValuationInput, detected *string) (string, *string) {
	if input.MeetingMode != nil && *input.MeetingMode == "online" {
		return "", new("")
	}
	for _, city := range []*string{input.OfflineCity, detected} {
		if city != nil && strings.TrimSpace(*city) != "" {
			return discovery.NormalizeCity(*city), city
		}
	}
	if input.MeetingMode != nil && *input.MeetingMode == "offline" && input.City != nil {
		return discovery.NormalizeCity(*input.City), input.City
	}
	if input.City == nil || strings.TrimSpace(*input.City) == "" {
		return "", new("")
	}
	return "", nil
}

func (o NeedValuationOutput) Quote(input NeedValuationInput) (NeedQuote, error) {
	localCity, quoteCity := needMarket(input, o.OfflineCity)
	rate, err := hourlyRate(o.Scores, quoteCity)
	q := NeedQuote{IndependentHourlyRateCents: rate, SuggestedHourlyRateCents: rate, Basis: "independent"}
	if rate == 0 || err != nil || input.Candidates == nil || o.Matches == nil {
		return q, err
	}
	rates := make(map[int64]int64)
	for _, c := range *input.Candidates {
		if c.HourlyRateCents == nil || *c.HourlyRateCents <= 0 {
			continue
		}
		if localCity != "" && localCity != discovery.NormalizeCity(c.City) {
			continue
		}
		rates[c.UserID] = *c.HourlyRateCents
	}
	var full, partial []float64
	for _, m := range *o.Matches {
		ask, ok := rates[m.UserID]
		if !ok {
			continue
		}
		delete(rates, m.UserID)
		value := float64(ask)
		if m.Basis == "hobby" && ask > rate {
			value = float64(rate) + float64(ask-rate)/4
		}
		switch m.Fit {
		case "full":
			full = append(full, value)
		case "partial":
			partial = append(partial, value)
		}
	}
	var value float64
	switch {
	case len(full) > 0:
		value = medianRate(full)
		q.Basis = "full"
	case len(partial) > 0:
		value = math.Sqrt(float64(rate) * medianRate(partial))
		q.Basis = "partial"
	default:
		return q, nil
	}
	increment := int64(1000)
	if value >= 50000 {
		increment = 5000
	}
	steps := int64(math.Round(value / float64(increment)))
	q.SuggestedHourlyRateCents = min(max(1, steps), math.MaxInt64/increment) * increment
	return q, nil
}

func medianRate(rates []float64) float64 {
	slices.Sort(rates)
	return (rates[(len(rates)-1)/2] + rates[len(rates)/2]) / 2
}
