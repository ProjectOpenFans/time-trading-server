package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/discovery"
	"time-trading-server/internal/llm"
)

var scoringBackoff = []time.Duration{3 * time.Second, 8 * time.Second}

func retryScoring[T any](ctx context.Context, delays []time.Duration, call func() (T, error)) (T, error) {
	formatRetried := false
	for attempt := 0; ; attempt++ {
		result, err := call()
		if err == nil || ctx.Err() != nil {
			return result, err
		}
		if errors.Is(err, ErrInvalidOutput) && !errors.Is(err, ErrOutputTruncated) {
			if formatRetried {
				return result, err
			}
			formatRetried = true
			continue
		}
		transient := errors.Is(err, llm.ErrUpstream) || errors.Is(err, ErrOutputTruncated)
		var httpErr *llm.UpstreamError
		if errors.As(err, &httpErr) {
			transient = httpErr.StatusCode == 429 || httpErr.StatusCode >= 500
		}
		if !transient || attempt >= len(delays) {
			return result, err
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(delays[attempt]):
		}
	}
}

func validateScoreIDs[T any](people []discovery.Person, rows int, scores map[string]T) (map[string]T, error) {
	if rows != len(people) || len(scores) != rows {
		return nil, fmt.Errorf("%w: wrong number of discovery score IDs", ErrInvalidOutput)
	}
	for _, p := range people {
		if _, ok := scores[p.ID]; !ok {
			return nil, fmt.Errorf("%w: missing discovery score ID %s", ErrInvalidOutput, p.ID)
		}
	}
	return scores, nil
}

func band(n *int64, low, high int64) int64 {
	if n == nil {
		return (low + high + 1) / 2
	}
	return max(low, min(high, *n))
}

func quoteCount(quotes []string) int {
	seen := make(map[string]bool)
	for _, q := range quotes {
		if q = strings.TrimSpace(q); q != "" {
			seen[q] = true
		}
	}
	return min(3, len(seen))
}

func lookScore(n *int64, identity, second bool, duration string, scale, cred []string) int64 {
	if !identity {
		return band(n, 0, 5)
	}
	recognition := quoteCount(cred)
	if second {
		recognition++
	}
	switch {
	case recognition >= 2:
		return band(n, 25, 30)
	case recognition == 1:
		return band(n, 19, 24)
	case strings.TrimSpace(duration) != "" || quoteCount(scale) > 0:
		return band(n, 12, 18)
	default:
		return band(n, 6, 11)
	}
}

func clearScore(n *int64, buy int64, form, who, goal string) int64 {
	switch {
	case buy == 0:
		return band(n, 0, 3)
	case buy == 1:
		return band(n, 4, 7)
	case strings.TrimSpace(who) != "" || strings.TrimSpace(goal) != "":
		return band(n, 15, 18)
	case form == "do":
		return band(n, 11, 14)
	default:
		return band(n, 8, 10)
	}
}

func (c *Client) ScoreCards(ctx context.Context, people []discovery.Person) (map[string]discovery.CardScore, error) {
	input := DiscoveryCardInput{Lanes: discovery.Lanes[:]}
	for _, p := range people {
		input.People = append(input.People, p)
	}
	return retryScoring(ctx, scoringBackoff, func() (map[string]discovery.CardScore, error) {
		out, err := c.DiscoveryCard(ctx, input)
		if err != nil {
			return nil, err
		}
		scores := make(map[string]discovery.CardScore, len(out.Scores))
		for _, row := range out.Scores {
			lane := row.Lane
			if !slices.Contains(discovery.Lanes[:], lane) {
				lane = "其他"
			}
			scores[row.ID] = discovery.CardScore{
				Look:  lookScore(row.Look, row.Identity, row.Second, row.Facts.Time, row.Facts.Scale, row.Facts.Cred),
				Clear: clearScore(row.Clear, row.Buy, row.Form, row.Target.Who, row.Target.Goal),
				Lane:  lane,
			}
		}
		return validateScoreIDs(people, len(out.Scores), scores)
	})
}

type fitPerson struct {
	Bio      string   `json:"bio"`
	ID       string   `json:"id"`
	Nickname string   `json:"nickname"`
	Tags     []string `json:"tags"`
}

func (c *Client) ScoreFits(ctx context.Context, viewer discovery.Person, people []discovery.Person) (map[string]int64, error) {
	var input DiscoveryFitInput
	input.Viewer.Bio, input.Viewer.Nickname, input.Viewer.Tags = viewer.Bio, viewer.Nickname, viewer.Tags
	for _, p := range people {
		input.People = append(input.People, fitPerson{Bio: p.Bio, ID: p.ID, Nickname: p.Nickname, Tags: p.Tags})
	}
	return retryScoring(ctx, scoringBackoff, func() (map[string]int64, error) {
		out, err := c.DiscoveryFit(ctx, input)
		if err != nil {
			return nil, err
		}
		scores := make(map[string]int64, len(out.Scores))
		for _, row := range out.Scores {
			seen := make(map[string]bool)
			main := false
			for _, p := range row.Pairs {
				mine := strings.TrimSpace(p.Mine)
				if mine == "" || strings.TrimSpace(p.Theirs) == "" || seen[mine] {
					continue
				}
				switch p.Kind {
				case "同好", "进阶", "互补":
					seen[mine] = true
					main = main || p.Main
				}
			}
			switch {
			case len(seen) >= 2 || main:
				scores[row.ID] = band(row.Fit, 24, 32)
			case len(seen) == 1:
				scores[row.ID] = band(row.Fit, 16, 23)
			case row.Fit != nil:
				scores[row.ID] = band(row.Fit, 0, 4)
			default:
				scores[row.ID] = 0
			}
		}
		return validateScoreIDs(people, len(out.Scores), scores)
	})
}

func (c *Client) ValueTags(ctx context.Context, tags []string, city string) (discovery.Valuation, error) {
	input := HourlyValuationInput{Tags: tags}
	if city != "" {
		input.City = &city
	}
	return retryScoring(ctx, scoringBackoff, func() (discovery.Valuation, error) {
		out, err := c.HourlyValuation(ctx, input)
		if err != nil {
			return discovery.Valuation{}, err
		}
		return out.Quote(city)
	})
}
