package inspiration

import (
	"context"
	"fmt"
	"strings"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/profile"
)

func (s *Service) candidates(ctx context.Context, viewerID int64, seen []int64) ([]profile.ListItem, error) {
	skip := make(map[int64]bool, len(seen)+1)
	skip[viewerID] = true
	for _, id := range seen {
		skip[id] = true
	}
	query := profile.ListQuery{ViewerID: viewerID, Limit: min(len(skip)+2, profile.MaxListLimit)}
	var people []profile.ListItem
	for {
		page, err := s.profiles.List(ctx, query)
		if err != nil {
			return nil, err
		}
		for _, p := range page.Items {
			if !skip[p.UserID] {
				people = append(people, p)
				if len(people) == 2 {
					return people, nil
				}
			}
		}
		if page.NextCursor == nil {
			return people, nil
		}
		query.Cursor = *page.NextCursor
	}
}

func (s *Service) buy(ctx context.Context, viewer profile.Profile, recent []string, seen []int64) ([]Item, error) {
	people, err := s.candidates(ctx, viewer.UserID, seen)
	if err != nil {
		return nil, err
	}
	type candidate = struct {
		Bio    string   `json:"bio"`
		City   string   `json:"city"`
		Tags   []string `json:"tags"`
		UserID int64    `json:"user_id"`
	}
	input := agent.BuyInspirationInput{City: viewer.City, Tags: viewer.Tags, Recent: recent, People: []candidate{}}
	if input.City == "" {
		input.City = "上海"
	}
	for _, p := range people {
		input.People = append(input.People, candidate{Bio: p.Bio, City: p.City, Tags: p.Tags, UserID: p.UserID})
	}
	out, err := s.client.BuyInspiration(ctx, input)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(out.Online, "线上") || !strings.Contains(out.Offline, input.City) || len(out.Directed) != len(people) {
		return nil, fmt.Errorf("%w: buy inspiration slots", agent.ErrInvalidOutput)
	}
	items := []Item{{Text: out.Online}, {Text: out.Offline}}
	byID := make(map[int64]string, len(people))
	for _, row := range out.Directed {
		byID[row.UserID] = row.Text
	}
	for _, p := range people {
		text, ok := byID[p.UserID]
		if !ok {
			return nil, fmt.Errorf("%w: directed inspiration target", agent.ErrInvalidOutput)
		}
		items = append(items, Item{Text: text, Target: &Target{UserID: p.UserID, Handle: p.Handle, Nickname: p.Nickname, Avatar: p.Avatar, Bio: p.Bio}})
	}
	return items, nil
}
