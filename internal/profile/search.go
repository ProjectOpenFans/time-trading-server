package profile

import (
	"context"
	"strings"
)

type SearchItem struct {
	UserID                  int64  `json:"user_id"`
	Handle                  string `json:"handle"`
	Nickname                string `json:"nickname"`
	Avatar                  string `json:"avatar"`
	HasListed               bool   `json:"has_listed"`
	Bio                     string `json:"bio"`
	ExpectedHourlyRateCents *int64 `json:"expected_hourly_rate_cents,omitempty"`
}

func (s *Service) Search(ctx context.Context, query string) ([]SearchItem, error) {
	query = strings.TrimSpace(query)
	query = strings.TrimSpace(strings.TrimPrefix(query, "@"))
	if query == "" || hasForbiddenText(query) {
		return nil, ErrInvalidRequest
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT p.user_id, p.handle, p.nickname, p.avatar, l.user_id IS NOT NULL, coalesce(l.bio, ''), l.expected_hourly_rate_cents
		FROM profiles p LEFT JOIN seller_listings l ON l.user_id = p.user_id
		WHERE instr(p.handle, upper(?1)) = 1 OR instr(p.nickname, ?1) > 0
		ORDER BY (p.handle = upper(?1)) DESC, (p.nickname = ?1) DESC, p.created_at DESC, p.user_id DESC
		LIMIT 10`, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []SearchItem{}
	for rows.Next() {
		var item SearchItem
		if err := rows.Scan(&item.UserID, &item.Handle, &item.Nickname, &item.Avatar, &item.HasListed, &item.Bio, &item.ExpectedHourlyRateCents); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
