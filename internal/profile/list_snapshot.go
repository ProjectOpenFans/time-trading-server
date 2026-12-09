package profile

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/discovery"
)

type pageCursor struct {
	token  string
	offset int
}

func (c pageCursor) encode() string { return c.token + "." + strconv.Itoa(c.offset) }

func parseCursor(s string) (pageCursor, error) {
	if s == "" {
		return pageCursor{}, nil
	}
	token, position, ok := strings.Cut(s, ".")
	if !ok || token == "" || len(s) > 128 {
		return pageCursor{}, ErrInvalidRequest
	}
	offset, err := strconv.Atoi(position)
	if err != nil || offset <= 0 || strconv.Itoa(offset) != position {
		return pageCursor{}, ErrInvalidRequest
	}
	return pageCursor{token: token, offset: offset}, nil
}

func (q ListQuery) snapshot(ctx context.Context, tx *sql.Tx, cursor pageCursor, now time.Time) ([]int64, error) {
	criteria, err := json.Marshal(q.ListCriteria)
	if err != nil {
		return nil, err
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT seller_ids FROM discovery_snapshots WHERE token=? AND viewer_id=? AND criteria=? AND expires_at>?`,
		cursor.token, q.ViewerID, string(criteria), now.UnixMicro()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidRequest
	}
	if err != nil {
		return nil, err
	}
	var ids []int64
	if err = json.Unmarshal(raw, &ids); err != nil {
		return nil, err
	}
	if cursor.offset >= len(ids) {
		return nil, ErrInvalidRequest
	}
	return ids, nil
}

func selectPage(ids []int64, live map[int64]bool, cursor pageCursor, limit int) ([]int64, *string) {
	page := make([]int64, 0, limit)
	var offset int
	for i := cursor.offset; i < len(ids); i++ {
		if !live[ids[i]] {
			continue
		}
		if len(page) == limit {
			token := pageCursor{cursor.token, offset}.encode()
			return page, &token
		}
		page = append(page, ids[i])
		offset = i + 1
	}
	return page, nil
}

func (s *Service) saveDiscoveryPage(ctx context.Context, q ListQuery, needFit, ids []int64, token string, now time.Time) error {
	if len(needFit) == 0 && token == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if token != "" {
		raw, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		criteria, err := json.Marshal(q.ListCriteria)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM discovery_snapshots WHERE expires_at<=?`, now.UnixMicro()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO discovery_snapshots(token,viewer_id,criteria,seller_ids,expires_at) VALUES(?,?,?,?,?)`,
			token, q.ViewerID, string(criteria), string(raw), now.Add(30*time.Minute).UnixMicro())
		if err != nil {
			return err
		}
	}
	if err := discovery.RequestFits(ctx, tx, q.ViewerID, needFit); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) listPageIDs(ctx context.Context, tx *sql.Tx, q ListQuery, cursor pageCursor, free map[int64]calendar.WeekAvailability, now time.Time) ([]int64, []int64, pageCursor, error) {
	if cursor.token != "" {
		ids, err := q.snapshot(ctx, tx, cursor, now)
		return ids, nil, cursor, err
	}
	sellers, err := readListedSellers(ctx, tx, q.ViewerID, free)
	if err != nil {
		return nil, nil, cursor, err
	}
	var viewer int64
	var viewerCity string
	for _, s := range sellers {
		if s.UserID == q.ViewerID {
			viewer, viewerCity = s.UserID, s.City
			break
		}
	}
	ids, needFit := q.rankedIDs(sellers, now, viewer, viewerCity, s.dailyRotation)
	if len(ids) > q.Limit {
		cursor.token = rand.Text()
	}
	return ids, needFit, cursor, nil
}
