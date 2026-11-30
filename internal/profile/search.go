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
		SELECT user_id, handle, nickname, avatar, bio, expected_hourly_rate_cents
		FROM profiles
		WHERE instr(handle, upper(?1)) = 1 OR instr(nickname, ?1) > 0
		ORDER BY (handle = upper(?1)) DESC, (nickname = ?1) DESC, created_at DESC, user_id DESC
		LIMIT 10`, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []SearchItem{}
	for rows.Next() {
		var item SearchItem
		if err := rows.Scan(&item.UserID, &item.Handle, &item.Nickname, &item.Avatar, &item.Bio, &item.ExpectedHourlyRateCents); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
