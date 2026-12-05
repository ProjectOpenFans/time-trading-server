package profile

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"time-trading-server/internal/calendar"
)

const MaxListLimit = 50

type ListCursor struct {
	CreatedAt int64
	UserID    int64
}

type ListItem struct {
	UserID int64 `json:"user_id"`
	Identity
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
	Items   []ListItem
	Next    *ListCursor
	Summary DiscoverySummary
}

func (s *Service) List(ctx context.Context, limit int, after *ListCursor) (ListPage, error) {
	if limit < 1 || limit > MaxListLimit {
		return ListPage{}, ErrInvalidRequest
	}
	if after != nil && after.UserID <= 0 {
		return ListPage{}, ErrInvalidRequest
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ListPage{}, err
	}
	defer tx.Rollback()

	now := s.now().UTC()
	page, err := readListPage(ctx, tx, limit, after)
	if err != nil {
		return ListPage{}, err
	}
	if err := loadListTags(ctx, tx, page.Items); err != nil {
		return ListPage{}, err
	}
	ids, err := listedUserIDs(ctx, tx)
	if err != nil {
		return ListPage{}, err
	}
	minutes, err := calendar.SevenDayMinutesByUser(ctx, tx, ids, now)
	if err != nil {
		return ListPage{}, err
	}
	if err := tx.Commit(); err != nil {
		return ListPage{}, err
	}
	page.Summary = DiscoverySummary{ListedUserCount: len(ids), AsOf: now}
	for _, available := range minutes {
		page.Summary.TotalAvailableMinutes7D += available
	}
	for i := range page.Items {
		page.Items[i].AvailableMinutes7D = minutes[page.Items[i].UserID]
	}
	return page, nil
}

func listedUserIDs(ctx context.Context, tx *sql.Tx) ([]int64, error) {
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

func readListPage(ctx context.Context, tx *sql.Tx, limit int, after *ListCursor) (ListPage, error) {
	query := "SELECT " + publicProfileColumns + listedProfilesFrom
	var args []any
	if after != nil {
		query += ` WHERE (p.created_at, p.user_id) < (?, ?)`
		args = append(args, after.CreatedAt, after.UserID)
	}
	query += ` ORDER BY p.created_at DESC, p.user_id DESC LIMIT ?`
	args = append(args, limit+1)

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return ListPage{}, err
	}
	defer rows.Close()

	page := ListPage{Items: make([]ListItem, 0, limit)}
	var last ListCursor
	for rows.Next() {
		if len(page.Items) == limit {
			page.Next = &last
			continue
		}
		p, err := scanPublicProfile(rows)
		if err != nil {
			return ListPage{}, err
		}
		page.Items = append(page.Items, ListItem{UserID: p.UserID, Identity: p.Identity, ListingFields: p.ListingFields, HasListed: p.HasListed})
		last = ListCursor{CreatedAt: p.CreatedAt.Unix(), UserID: p.UserID}
	}
	return page, rows.Err()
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
