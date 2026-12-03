package profile

import (
	"context"
	"database/sql"
	"strings"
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
	HasListed bool `json:"has_listed"`
}

type ListPage struct {
	Items []ListItem
	Next  *ListCursor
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

	page, err := readListPage(ctx, tx, limit, after)
	if err != nil {
		return ListPage{}, err
	}
	if err := loadListTags(ctx, tx, page.Items); err != nil {
		return ListPage{}, err
	}
	if err := tx.Commit(); err != nil {
		return ListPage{}, err
	}
	return page, nil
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
