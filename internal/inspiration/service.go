package inspiration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
)

var ErrInvalidRequest = errors.New("invalid inspiration request")

var beijing = time.FixedZone("北京时间", 8*60*60)

type Service struct {
	profiles  *profile.Service
	calendars *calendar.Service
	client    *agent.Client
	now       func() time.Time
}

func New(profiles *profile.Service, calendars *calendar.Service, client *agent.Client) *Service {
	return &Service{profiles: profiles, calendars: calendars, client: client, now: time.Now}
}

type Request struct {
	Side        string   `json:"side"`
	Recent      []string `json:"recent,omitempty"`
	SeenUserIDs []int64  `json:"seen_user_ids,omitempty"`
}

type Target struct {
	UserID   int64  `json:"user_id"`
	Handle   string `json:"handle"`
	Nickname string `json:"nickname"`
	Avatar   string `json:"avatar"`
	Bio      string `json:"bio"`
}

type Item struct {
	Text   string  `json:"text"`
	Target *Target `json:"target,omitempty"`
}

type Batch struct {
	HasListed bool   `json:"has_listed"`
	Items     []Item `json:"items"`
}

func textKey(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, text)
}

func recentTexts(recent []string) map[string]bool {
	seen := make(map[string]bool, len(recent))
	for _, text := range recent {
		seen[textKey(text)] = true
	}
	return seen
}

func (s *Service) Generate(ctx context.Context, viewerID int64, req Request) (Batch, error) {
	if req.Side != "buy" && req.Side != "sell" || req.Side == "sell" && len(req.SeenUserIDs) != 0 {
		return Batch{}, ErrInvalidRequest
	}
	for _, id := range req.SeenUserIDs {
		if id <= 0 {
			return Batch{}, ErrInvalidRequest
		}
	}
	for _, text := range req.Recent {
		if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > 100 {
			return Batch{}, ErrInvalidRequest
		}
	}
	if s.client == nil {
		return Batch{}, llm.ErrNotConfigured
	}
	viewer := profile.Profile{ListingFields: profile.ListingFields{Tags: []string{}}}
	if viewerID > 0 {
		var err error
		viewer, err = s.profiles.GetByUserID(ctx, viewerID)
		if err != nil {
			return Batch{}, err
		}
	}
	recent := append([]string{}, req.Recent...)
	seen := recentTexts(req.Recent)
	var items []Item
	var err error
	if req.Side == "buy" {
		items, err = s.buy(ctx, viewer, recent, req.SeenUserIDs)
	} else {
		items, err = s.sell(ctx, viewer, recent, seen)
	}
	if err != nil {
		return Batch{}, err
	}
	for i := range items {
		items[i].Text = strings.TrimSpace(items[i].Text)
		key := textKey(items[i].Text)
		if key == "" || seen[key] || strings.ContainsAny(items[i].Text, "\r\n@＠") {
			return Batch{}, fmt.Errorf("%w: empty, repeated or malformed inspiration", agent.ErrInvalidOutput)
		}
		seen[key] = true
	}
	return Batch{HasListed: viewer.HasListed, Items: items}, nil
}
