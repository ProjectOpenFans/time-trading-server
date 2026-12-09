package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/tradeprice"
)

const batchSize = 5

type jsonObject = map[string]json.RawMessage

func object(value any) (jsonObject, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var fields jsonObject
	err = json.Unmarshal(raw, &fields)
	return fields, err
}

type matchBrief struct {
	id                      int64
	now                     string
	request, buyer, private jsonObject
	privateText             []string
	publicText              string
}

func makeMatchBrief(id int64, order orderMaterials, now time.Time) (matchBrief, error) {
	b := matchBrief{id: id, now: formatTime(now.Truncate(time.Minute)) + " " + weekdays[now.In(beijing).Weekday()]}
	var err error
	if b.request, err = object(order.request.inBeijing()); err != nil {
		return b, err
	}
	if b.buyer, err = object(order.buyer); err != nil {
		return b, err
	}
	b.private, err = object(order.instructions)
	if err != nil {
		return b, err
	}
	var dialogue []struct{ Text string }
	if err := json.Unmarshal(order.instructions.OrderDialogue, &dialogue); err != nil {
		return b, err
	}
	b.privateText = []string{order.instructions.Requirements, order.instructions.Notes}
	for _, msg := range dialogue {
		b.privateText = append(b.privateText, msg.Text)
	}
	b.publicText = strings.Join([]string{order.request.Title, order.request.Details, order.request.Location, order.buyer.profileText()}, "\n")
	return b, nil
}

type candidate struct {
	id               int64
	state, what, why string
	person           publicPerson
	private          jsonObject
}

func (c candidate) angle() string {
	return strings.TrimSpace(c.what + "\n" + c.why)
}

func (p publicPerson) profileText() string {
	return strings.Join([]string{p.Name, p.Handle, p.City, p.Gender, p.Bio, strings.Join(p.Tags, "\n")}, "\n")
}

func (c *candidate) setSharedAngle(angle agent.MatchingAngleOutput, b matchBrief, preferences []string) {
	if angle.Basis == nil || len(*angle.Basis) == 0 {
		return
	}
	seller := c.person.profileText()
	for _, quote := range *angle.Basis {
		if strings.TrimSpace(quote) == "" || !strings.Contains(seller, quote) {
			return
		}
	}
	var what, why string
	if angle.What != nil {
		what = strings.TrimSpace(*angle.What)
	}
	if angle.Why != nil {
		why = strings.TrimSpace(*angle.Why)
	}
	public, note := b.publicText+"\n"+seller, what+"\n"+why
	privateOnly := func(phrase string) bool {
		phrase = strings.TrimSpace(phrase)
		return phrase != "" && strings.Contains(note, phrase) && !strings.Contains(public, phrase)
	}
	if slices.ContainsFunc(b.privateText, privateOnly) || slices.ContainsFunc(preferences, privateOnly) {
		return
	}
	c.what, c.why = what, why
}

func retryMatch[T any](ctx context.Context, call func() (T, error)) (T, error) {
	out, err := call()
	if ctx.Err() == nil && (errors.Is(err, agent.ErrInvalidOutput) || errors.Is(err, agent.ErrOutputTruncated) || errors.Is(err, llm.ErrUpstream)) {
		return call()
	}
	return out, err
}

func publicLead(lead *string, p publicPerson) *string {
	if lead == nil || strings.TrimSpace(*lead) == "" {
		return nil
	}
	if strings.Contains(p.Bio, *lead) || slices.ContainsFunc(p.Tags, func(tag string) bool { return strings.Contains(tag, *lead) }) {
		return lead
	}
	return nil
}

func (c *candidate) evaluate(ctx context.Context, client *agent.Client, b matchBrief, preferences []string, slots []calendar.Slot) error {
	if client == nil {
		return llm.ErrNotConfigured
	}
	seller, err := object(c.person)
	if err != nil {
		return err
	}
	input := agent.MatchingGateInput{Now: b.now, Request: b.request, Buyer: b.buyer, BuyerPrivate: b.private, Seller: seller, SellerPrivate: c.private}
	for _, s := range viewSlots(slots) {
		input.Slots = append(input.Slots, s)
	}
	gate, err := retryMatch(ctx, func() (agent.MatchingGateOutput, error) {
		out, err := client.MatchingGate(ctx, input)
		if err != nil {
			return out, err
		}
		if out.Pass {
			if out.Block != nil {
				return out, agent.ErrInvalidOutput
			}
		} else if out.Lead != nil || out.Block == nil || !slices.Contains([]string{"不沾", "反证", "碰线", "要换事", "价格说死", "不同城", "不具体"}, *out.Block) {
			return out, agent.ErrInvalidOutput
		}
		return out, nil
	})
	if err != nil {
		return err
	}
	if !gate.Pass {
		slog.DebugContext(ctx, "matching-gate", "request", b.id, "seller", c.id, "pass", false, "block", *gate.Block, "reading", gate.Reading)
		c.state = "blocked"
		return nil
	}
	slog.DebugContext(ctx, "matching-gate", "request", b.id, "seller", c.id, "pass", true, "reading", gate.Reading)
	angleInput := agent.MatchingAngleInput{Now: b.now, Request: b.request, Buyer: b.buyer, BuyerPrivate: b.private,
		Seller: seller, SellerPrivate: c.private, Lead: publicLead(gate.Lead, c.person)}
	angle, err := retryMatch(ctx, func() (agent.MatchingAngleOutput, error) {
		out, err := client.MatchingAngle(ctx, angleInput)
		if err == nil && out.Open != (out.What != nil && strings.TrimSpace(*out.What) != "") {
			err = agent.ErrInvalidOutput
		}
		return out, err
	})
	if err != nil {
		return err
	}
	c.state = "passed"
	c.setSharedAngle(angle, b, preferences)
	return nil
}

func yuan(cents int64) string {
	if cents%100 == 0 {
		return strconv.FormatInt(cents/100, 10)
	}
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}

func priceNote(request publicRequest, rate int64) string {
	if request.Duration == nil {
		minutes := tradeprice.Minutes(rate, *request.Total)
		if minutes == 0 {
			return fmt.Sprintf("买家只给了预算¥%s，没有定时长。按标价¥%s/时，预算向下折算不足%d分钟（%d分钟约¥%s）。", yuan(*request.Total), yuan(rate), tradeprice.MinMinutes, tradeprice.MinMinutes, yuan(tradeprice.Total(tradeprice.MinMinutes, rate)))
		}
		return fmt.Sprintf("买家只给了预算¥%s，没有定时长。按标价¥%s/时，这笔预算可买%d分钟。", yuan(*request.Total), yuan(rate), minutes)
	}
	if rate <= *request.Rate {
		return fmt.Sprintf("标价¥%s/时，不高于买家出价的¥%s/时。", yuan(rate), yuan(*request.Rate))
	}
	total := tradeprice.Total(*request.Duration, rate)
	return fmt.Sprintf("标价¥%s/时，买家出价¥%s/时。按标价，%d分钟共¥%s，比买家的¥%s多¥%s。", yuan(rate), yuan(*request.Rate), *request.Duration, yuan(total), yuan(*request.Total), yuan(total-*request.Total))
}

type rankEntry struct {
	Key           string     `json:"key"`
	PriceNote     string     `json:"price_note"`
	Seller        jsonObject `json:"seller"`
	SellerPrivate jsonObject `json:"seller_private"`
	What          *string    `json:"what,omitempty"`
	Why           *string    `json:"why,omitempty"`
}

func rankCandidates(ctx context.Context, client *agent.Client, b matchBrief, request publicRequest, candidates []candidate) ([]candidate, error) {
	if len(candidates) <= batchSize {
		return candidates, nil
	}
	if client == nil {
		return nil, llm.ErrNotConfigured
	}
	rand.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
	in := agent.MatchingRankInput{Now: b.now, Request: b.request, Buyer: b.buyer, BuyerPrivate: b.private}
	byKey := make(map[string]candidate, len(candidates))
	for i, c := range candidates {
		seller, err := object(c.person)
		if err != nil {
			return nil, err
		}
		key := "s" + strconv.Itoa(i+1)
		if c.person.Rate == nil {
			return nil, fmt.Errorf("listed candidate %d has no hourly rate", c.id)
		}
		entry := rankEntry{Key: key, Seller: seller, SellerPrivate: c.private, PriceNote: priceNote(request, *c.person.Rate)}
		if c.what != "" {
			entry.What = &c.what
		}
		if c.why != "" {
			entry.Why = &c.why
		}
		in.Candidates = append(in.Candidates, entry)
		byKey[key] = c
	}
	return retryMatch(ctx, func() ([]candidate, error) {
		out, err := client.MatchingRank(ctx, in)
		if err != nil {
			return nil, err
		}
		ordered, err := rankingOrder(out, byKey)
		if err == nil && slog.Default().Enabled(ctx, slog.LevelDebug) {
			slog.DebugContext(ctx, "matching-rank", "request", b.id, "reading", out.Reading)
			for _, row := range out.Ranking {
				slog.DebugContext(ctx, "matching-rank", "request", b.id, "seller", byKey[row.Key].id, "tier", row.Tier, "reason", row.Reason)
			}
		}
		return ordered, err
	})
}

func rankingOrder(out agent.MatchingRankOutput, byKey map[string]candidate) ([]candidate, error) {
	if len(out.Ranking) != len(byKey) {
		return nil, agent.ErrInvalidOutput
	}
	ordered := make([]candidate, 0, len(byKey))
	seen := make(map[string]bool, len(byKey))
	start, previousTier := 0, -1
	shuffleGroup := func(end int) {
		rand.Shuffle(end-start, func(i, j int) { ordered[start+i], ordered[start+j] = ordered[start+j], ordered[start+i] })
	}
	for i, row := range out.Ranking {
		c, ok := byKey[row.Key]
		tier := slices.Index([]string{"首选", "可选", "备选"}, row.Tier)
		tied := row.SameAsAbove != nil && *row.SameAsAbove
		if !ok || seen[row.Key] || tier < 0 || tier < previousTier || (tied && tier != previousTier) {
			return nil, agent.ErrInvalidOutput
		}
		if !tied {
			shuffleGroup(i)
			start = i
		}
		ordered = append(ordered, c)
		seen[row.Key] = true
		previousTier = tier
	}
	shuffleGroup(len(ordered))
	return ordered, nil
}
