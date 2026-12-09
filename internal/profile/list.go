package profile

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
)

const MaxListLimit = 50

type ListItem struct {
	UserID int64 `json:"user_id"`
	Identity
	Avatar      string       `json:"avatar"`
	Attachments []files.File `json:"attachments"`
	ListingFields
	HasListed          bool  `json:"has_listed"`
	AvailableMinutes7D int64 `json:"available_minutes_7d"`
}

type DiscoverySummary struct {
	ListedUserCount         int       `json:"listed_user_count"`
	TotalAvailableMinutes7D int64     `json:"total_available_minutes_7d"`
	AsOf                    time.Time `json:"as_of"`
}

type ListPage struct {
	Items      []ListItem       `json:"items"`
	NextCursor *string          `json:"next_cursor"`
	Summary    DiscoverySummary `json:"summary"`
}

func (s *Service) List(ctx context.Context, query ListQuery) (ListPage, error) {
	if query.Sort == "" {
		query.Sort = SortDefault
	}
	if query.Limit < 1 || query.Limit > MaxListLimit || !query.valid() {
		return ListPage{}, ErrInvalidRequest
	}
	cursor, err := parseCursor(query.Cursor)
	if err != nil {
		return ListPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ListPage{}, err
	}
	defer tx.Rollback()

	now := s.now().UTC()
	listed, err := listedIDs(ctx, tx)
	if err != nil {
		return ListPage{}, err
	}
	free, err := calendar.WeekAvailabilityByUser(ctx, tx, listed, now)
	if err != nil {
		return ListPage{}, err
	}
	ids, needFit, position, err := s.listPageIDs(ctx, tx, query, cursor, free, now)
	if err != nil {
		return ListPage{}, err
	}
	live := make(map[int64]bool, len(listed))
	for _, id := range listed {
		live[id] = true
	}
	pageIDs, next := selectPage(ids, live, position, query.Limit)
	items, err := readListItems(ctx, tx, pageIDs, free)
	if err != nil {
		return ListPage{}, err
	}
	if err := loadListTags(ctx, tx, items); err != nil {
		return ListPage{}, err
	}
	if err := tx.Commit(); err != nil {
		return ListPage{}, err
	}
	if cursor.token == "" {
		if err := s.saveDiscoveryPage(ctx, query, needFit, ids, position.token, now); err != nil {
			return ListPage{}, err
		}
	}
	summary := DiscoverySummary{ListedUserCount: len(listed), AsOf: now}
	for _, week := range free {
		summary.TotalAvailableMinutes7D += week.Minutes
	}
	return ListPage{Items: items, NextCursor: next, Summary: summary}, nil
}

func listedIDs(ctx context.Context, tx *sql.Tx) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, "SELECT user_id FROM seller_listings")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func readListedSellers(ctx context.Context, tx *sql.Tx, viewerID int64, free map[int64]calendar.WeekAvailability) ([]listedSeller, error) {
	rows, err := tx.QueryContext(ctx, `SELECT p.user_id, l.first_listed_at, l.expected_hourly_rate_cents,
		p.city, p.gender, p.avatar_file_id IS NOT NULL, (SELECT count(*) FROM listing_tags t WHERE t.user_id=p.user_id),
		l.look_score, l.clear_score, l.lane, ifnull(l.suggested_hourly_rate_cents,0), ifnull(f.fit,0),
		ifnull(f.seller_revision=l.card_revision AND f.viewer_revision=v.card_revision,0)`+listedProfilesFrom+
		` LEFT JOIN seller_listings v ON v.user_id=? LEFT JOIN discovery_fits f ON f.viewer_id=v.user_id AND f.seller_id=l.user_id`, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sellers []listedSeller
	for rows.Next() {
		var s listedSeller
		if err := rows.Scan(&s.UserID, &s.FirstListedAt, &s.HourlyRateCents, &s.City, &s.Gender, &s.HasAvatar, &s.TagCount,
			&s.Look, &s.Clear, &s.Lane, &s.GuideCents, &s.Fit, &s.FitCurrent); err != nil {
			return nil, err
		}
		s.Week = free[s.UserID]
		sellers = append(sellers, s)
	}
	return sellers, rows.Err()
}

func readListItems(ctx context.Context, tx *sql.Tx, ids []int64, free map[int64]calendar.WeekAvailability) ([]ListItem, error) {
	items := make([]ListItem, 0, len(ids))
	if len(ids) == 0 {
		return items, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+publicProfileColumns+listedProfilesFrom+
		` JOIN json_each(?) page ON page.value = p.user_id ORDER BY page.key`, string(raw))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanPublicProfile(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, ListItem{UserID: p.UserID, Identity: p.Identity, Avatar: p.Avatar, Attachments: p.Attachments, ListingFields: p.ListingFields,
			HasListed: p.HasListed, AvailableMinutes7D: free[p.UserID].Minutes})
	}
	return items, rows.Err()
}

func loadListTags(ctx context.Context, tx *sql.Tx, items []ListItem) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]any, len(items))
	byID := make(map[int64]*ListItem, len(items))
	for i := range items {
		ids[i] = items[i].UserID
		byID[items[i].UserID] = &items[i]
	}
	placeholders := "?" + strings.Repeat(", ?", len(ids)-1)
	rows, err := tx.QueryContext(ctx, `
		SELECT user_id, tag FROM listing_tags
		WHERE user_id IN (`+placeholders+`) AND position < 3
		ORDER BY user_id, position`, ids...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var tag string
		if err := rows.Scan(&id, &tag); err != nil {
			return err
		}
		item := byID[id]
		item.Tags = append(item.Tags, tag)
	}
	return rows.Err()
}
