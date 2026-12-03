package calendar

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	"time-trading-server/internal/sqlite"
)

var ErrInvalidDateOverride = fmt.Errorf("%w: invalid date override", ErrInvalidRequest)

type DateState string

const (
	Available   DateState = "available"
	Unavailable DateState = "unavailable"
	Inherit     DateState = "inherit"
)

type DateOverride struct {
	Slot
	State DateState `json:"state"`
}

func (d DateOverride) Valid() bool {
	return !d.StartAt.IsZero() && !d.EndAt.IsZero() && d.StartAt.Before(d.EndAt) && d.minuteAligned() &&
		d.StartAt.UTC().Year() >= 0 && d.EndAt.UTC().Year() <= 9999 &&
		(d.State == Available || d.State == Unavailable || d.State == Inherit)
}

func (d DateOverride) ApplyTo(current []DateOverride) []DateOverride {
	next := make([]DateOverride, 0, len(current)+2)
	for _, existing := range current {
		if !existing.StartAt.Before(d.EndAt) || !existing.EndAt.After(d.StartAt) {
			next = append(next, existing)
			continue
		}
		if existing.StartAt.Before(d.StartAt) {
			next = append(next, DateOverride{Slot{existing.StartAt, d.StartAt.UTC()}, existing.State})
		}
		if existing.EndAt.After(d.EndAt) {
			next = append(next, DateOverride{Slot{d.EndAt.UTC(), existing.EndAt}, existing.State})
		}
	}
	if d.State != Inherit {
		next = append(next, DateOverride{Slot{d.StartAt.UTC(), d.EndAt.UTC()}, d.State})
	}
	slices.SortFunc(next, func(a, b DateOverride) int { return a.StartAt.Compare(b.StartAt) })
	merged := next[:0]
	for _, part := range next {
		last := len(merged) - 1
		if last >= 0 && merged[last].State == part.State && merged[last].EndAt.Equal(part.StartAt) {
			merged[last].EndAt = part.EndAt
		} else {
			merged = append(merged, part)
		}
	}
	return merged
}

func overrideSlots(dates []DateOverride, state DateState) []Slot {
	var slots []Slot
	for _, d := range dates {
		if state == "" || d.State == state {
			slots = append(slots, d.Slot)
		}
	}
	return slots
}

func DateOverrideChanges(before, after []DateOverride) []DateOverride {
	if slices.Equal(before, after) {
		return nil
	}
	var changes []DateOverride
	for _, state := range []DateState{Available, Unavailable} {
		for _, slot := range subtractSlots(overrideSlots(after, state), overrideSlots(before, state)) {
			changes = append(changes, DateOverride{slot, state})
		}
	}
	for _, slot := range subtractSlots(overrideSlots(before, ""), overrideSlots(after, "")) {
		changes = append(changes, DateOverride{slot, Inherit})
	}
	slices.SortFunc(changes, func(a, b DateOverride) int { return a.StartAt.Compare(b.StartAt) })
	return changes
}

func scanDateOverrides(rows *sql.Rows, err error) ([]DateOverride, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []DateOverride{}
	for rows.Next() {
		var start, end int64
		var state DateState
		if err := rows.Scan(&start, &end, &state); err != nil {
			return nil, err
		}
		result = append(result, DateOverride{slotFromUnix(start, end), state})
	}
	return result, rows.Err()
}

func dateOverrides(ctx context.Context, exec Executor, userID int64, window *Window) ([]DateOverride, error) {
	query := "SELECT start_at, end_at, state FROM calendar_date_overrides WHERE user_id = ?"
	args := []any{userID}
	if window != nil {
		query += " AND start_at < ? AND end_at > ?"
		args = append(args, ceilUnix(window.To), window.From.Unix())
	}
	return scanDateOverrides(exec.QueryContext(ctx, query+" ORDER BY start_at", args...))
}

func (s *Service) SetDateOverride(ctx context.Context, userID int64, change DateOverride) error {
	return sqlite.WithWrite(ctx, s.db, func(tx *sql.Conn) error {
		return writeDateOverride(ctx, tx, userID, change)
	})
}

func writeDateOverride(ctx context.Context, tx Executor, userID int64, change DateOverride) error {
	if !change.Valid() {
		return ErrInvalidDateOverride
	}
	neighbors, err := scanDateOverrides(tx.QueryContext(ctx, `
		DELETE FROM calendar_date_overrides WHERE user_id = ? AND start_at <= ? AND end_at >= ?
		RETURNING start_at, end_at, state`, userID, change.EndAt.Unix(), change.StartAt.Unix()))
	if err != nil {
		return err
	}
	for _, d := range change.ApplyTo(neighbors) {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO calendar_date_overrides (user_id, start_at, end_at, state) VALUES (?, ?, ?, ?)`,
			userID, d.StartAt.Unix(), d.EndAt.Unix(), d.State); err != nil {
			return err
		}
	}
	return nil
}
