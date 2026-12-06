package trademanagement

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/booking"
)

type Filter struct {
	Role, Group, Query, Sort, Cursor string
	Limit                            int
}

type cursorScope struct {
	View, Role, Group, Query, Sort string
	Viewer                         int64
}

type position struct{ Rank, SortKey, ID int64 }
type pageCursor struct {
	Scope    cursorScope
	Position position
}

type listQuery struct{ facts, table, fields, join, rank, sortKey string }

func buildList(view string, f Filter) (listQuery, error) {
	q := listQuery{rank: "0", sortKey: "-updated_at"}
	if f.Limit < 1 || f.Limit > 50 {
		return q, ErrInvalid
	}
	if view == "bookings" {
		q.facts, q.table, q.fields, q.join = bookingFacts, "booking_facts", bookingFields, " LEFT JOIN profiles person ON person.user_id=f.other_id"
		if !slices.Contains([]string{"", "buyer", "seller"}, f.Role) || !slices.Contains([]string{"", "negotiating", "booked", "ended"}, f.Group) {
			return q, ErrInvalid
		}
		switch f.Sort {
		case "priority":
			q.rank = "CASE WHEN grp='ended' THEN 3 WHEN action IS NOT NULL THEN 0 WHEN unread>0 THEN 1 ELSE 2 END"
		case "scheduled":
			q.sortKey = "start_at"
		case "updated":
		default:
			return q, ErrInvalid
		}
	} else {
		q.facts, q.table, q.fields, q.join = requestFacts, "request_facts", requestFields+","+counterparties, " LEFT JOIN profiles person ON person.user_id=f.target_user_id"
		if f.Role != "" || !slices.Contains([]string{"", "matching", "in_progress", "ended"}, f.Group) {
			return q, ErrInvalid
		}
		switch f.Sort {
		case "scheduled":
			q.sortKey = "scheduled_at"
		case "updated":
		default:
			return q, ErrInvalid
		}
	}
	return q, nil
}

func (s *Service) snapshot(ctx context.Context, now time.Time) (*sql.Tx, error) {
	if err := booking.ProcessDeadlines(ctx, s.db, now); err != nil {
		return nil, err
	}
	return s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
}

type scanner interface{ Scan(...any) error }

func readBooking(row scanner, extra ...any) (BookingCard, error) {
	var c BookingCard
	var start, end, updated int64
	fields := []any{&c.ID, &c.BuyRequestID, &c.Role, &c.Counterparty.UserID, &c.Counterparty.Handle, &c.Counterparty.Nickname, &c.Counterparty.Avatar,
		&c.Group, &c.Status, &c.MyAction, &c.VersionNo, &c.IsFinal, &c.Title, &start, &end, &c.DurationMinutes, &c.HourlyRateCents, &c.TotalPriceCents, &c.MeetingMode, &c.Location, &c.UnreadCount, &updated}
	err := row.Scan(append(fields, extra...)...)
	c.StartAt, c.EndAt, c.UpdatedAt = at(start), at(end), at(updated)
	return c, err
}

func readRequest(row scanner, extra ...any) (RequestCard, error) {
	var c RequestCard
	var targetID *int64
	var person Person
	var updated int64
	var windows, people []byte
	fields := []any{&c.ID, &targetID, &person.Handle, &person.Nickname, &person.Avatar, &c.Group, &c.Status, &updated, &c.Title,
		&c.DurationMinutes, &c.HourlyRateCents, &c.ExpectedTotalPriceCents, &c.MeetingMode, &c.Location, &windows, &people}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return c, err
	}
	c.Kind = "open"
	if targetID != nil {
		person.UserID = *targetID
		c.Target = &person
		c.Kind = "directed"
	}
	c.UpdatedAt = at(updated)
	if err := json.Unmarshal(windows, &c.TimeWindows); err != nil {
		return c, err
	}
	if err := json.Unmarshal(people, &c.Counterparties); err != nil {
		return c, err
	}
	return c, nil
}

func list[T any](ctx context.Context, s *Service, viewer int64, view string, f Filter, scan func(scanner, ...any) (T, error)) (Page[T], error) {
	page := Page[T]{Items: []T{}}
	if f.Sort == "" {
		f.Sort = "updated"
		if view == "bookings" {
			f.Sort = "priority"
		}
	}
	f.Query = strings.TrimSpace(f.Query)
	q, err := buildList(view, f)
	if err != nil {
		return page, err
	}
	scope := cursorScope{view, f.Role, f.Group, f.Query, f.Sort, viewer}
	var cursor pageCursor
	if f.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(f.Cursor)
		if err != nil || json.Unmarshal(raw, &cursor) != nil || cursor.Scope != scope || cursor.Position.ID <= 0 {
			return page, ErrInvalid
		}
	}
	now := s.now()
	tx, err := s.snapshot(ctx, now)
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	args := []any{sql.Named("viewer", viewer), sql.Named("now", now.Unix())}
	where := " WHERE 1=1"
	if f.Group != "" {
		where += " AND grp=:group_name"
		args = append(args, sql.Named("group_name", f.Group))
	}
	if f.Role != "" {
		where += " AND role=:role"
		args = append(args, sql.Named("role", f.Role))
	}
	if f.Query != "" {
		where += " AND instr(lower(title),lower(:query))>0"
		args = append(args, sql.Named("query", f.Query))
	}
	filtered := " FROM " + q.table + where
	err = tx.QueryRowContext(ctx, q.facts+"SELECT count(*)"+filtered, args...).Scan(&page.TotalCount)
	if err != nil {
		return page, err
	}
	query := q.facts + ", ordered AS (SELECT *," + q.rank + " AS rank_key," + q.sortKey + " AS sort_key" + filtered + ") SELECT " + q.fields + ",f.rank_key,f.sort_key,f.id FROM ordered f" + q.join
	if f.Cursor != "" {
		query += " WHERE (f.rank_key,f.sort_key,-f.id)>(:rank,:sortkey,-:lastid)"
		args = append(args, sql.Named("rank", cursor.Position.Rank), sql.Named("sortkey", cursor.Position.SortKey), sql.Named("lastid", cursor.Position.ID))
	}
	query += " ORDER BY f.rank_key,f.sort_key,f.id DESC LIMIT :size"
	args = append(args, sql.Named("size", f.Limit+1))
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	var last position
	for rows.Next() {
		if len(page.Items) == f.Limit {
			raw, err := json.Marshal(pageCursor{scope, last})
			if err != nil {
				return page, err
			}
			page.NextCursor = new(base64.RawURLEncoding.EncodeToString(raw))
			break
		}
		item, err := scan(rows, &last.Rank, &last.SortKey, &last.ID)
		if err != nil {
			return page, err
		}
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if err := rows.Close(); err != nil {
		return page, err
	}
	return page, tx.Commit()
}

func (s *Service) Bookings(ctx context.Context, viewer int64, f Filter) (Page[BookingCard], error) {
	return list(ctx, s, viewer, "bookings", f, readBooking)
}

func (s *Service) BuyRequests(ctx context.Context, viewer int64, f Filter) (Page[RequestCard], error) {
	return list(ctx, s, viewer, "buy_requests", f, readRequest)
}
