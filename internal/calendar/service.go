package calendar

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

type Service struct {
	db  *sql.DB
	now func() time.Time
}

func NewService(db *sql.DB) *Service {
	return NewServiceWithClock(db, time.Now)
}

func NewServiceWithClock(db *sql.DB, now func() time.Time) *Service {
	return &Service{db: db, now: now}
}

const availabilityColumns = "id, start_at, end_at, kind, created_at, updated_at"

func scanAvailability(row interface{ Scan(...any) error }) (Availability, error) {
	var a Availability
	var start, end, created, updated int64
	var kind string
	if err := row.Scan(&a.ID, &start, &end, &kind, &created, &updated); err != nil {
		return Availability{}, err
	}
	a.Slot = slotFromUnix(start, end)
	if kind == Weekly {
		first := a.Slot
		a.FirstSlot = &first
		a.Repeat = Weekly
	}
	a.CreatedAt = time.Unix(created, 0).UTC()
	a.UpdatedAt = time.Unix(updated, 0).UTC()
	return a, nil
}

func slotFromUnix(start, end int64) Slot {
	return Slot{StartAt: time.Unix(start, 0).UTC(), EndAt: time.Unix(end, 0).UTC()}
}

func (s *Service) List(ctx context.Context, userID int64, window Window) ([]Availability, error) {
	if !window.valid() {
		return nil, ErrInvalidRequest
	}
	return listAvailabilities(ctx, s.db, userID, window)
}

func listAvailabilities(ctx context.Context, exec Executor, userID int64, window Window) ([]Availability, error) {
	rows, err := exec.QueryContext(ctx, `SELECT `+availabilityColumns+` FROM calendar_availabilities
		WHERE user_id = ? AND start_at < ? AND (end_at > ? OR kind = 'weekly')`,
		userID, ceilUnix(window.To), window.From.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []Availability{}
	for rows.Next() {
		record, err := scanAvailability(rows)
		if err != nil {
			return nil, err
		}
		records = record.appendOccurrences(records, window)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortFunc(records, func(a, b Availability) int {
		if order := a.StartAt.Compare(b.StartAt); order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return records, nil
}

func readOpenSlots(ctx context.Context, exec Executor, userID int64, window Window) ([]Slot, error) {
	records, err := listAvailabilities(ctx, exec, userID, window)
	if err != nil {
		return nil, err
	}
	slots := make([]Slot, len(records))
	for i, record := range records {
		slots[i] = record.Slot
	}
	return slots, nil
}

func (s *Service) AvailableSlots(ctx context.Context, userID int64, window Window) ([]Slot, error) {
	if !window.valid() {
		return nil, ErrInvalidRequest
	}
	if now := s.now(); window.From.Before(now) {
		window.From = now
	}
	if window.To.Sub(window.From) < minSlotDuration {
		return []Slot{}, nil
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	open, err := readOpenSlots(ctx, tx, userID, window)
	if err != nil {
		return nil, err
	}
	occupied, err := readEventSlots(ctx, tx, userID, window)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return window.availableSlots(open, occupied...), nil
}

func readEventSlots(ctx context.Context, exec Executor, userID int64, window Window) ([]Slot, error) {
	rows, err := exec.QueryContext(ctx, "SELECT start_at, end_at"+eventWindowFilter, userID, ceilUnix(window.To), window.From.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ordered []Slot
	for rows.Next() {
		var start, end int64
		if err := rows.Scan(&start, &end); err != nil {
			return nil, err
		}
		ordered = append(ordered, slotFromUnix(start, end))
	}
	return ordered, rows.Err()
}

func (s *Service) Create(ctx context.Context, userID int64, input AvailabilityInput) (Availability, error) {
	return s.save(ctx, userID, nil, input)
}

func (s *Service) Update(ctx context.Context, userID, id int64, input AvailabilityInput) (Availability, error) {
	return s.save(ctx, userID, &id, input)
}

func insertAvailability(ctx context.Context, tx Executor, userID int64, slot Slot, kind string, now time.Time) (Availability, error) {
	row := tx.QueryRowContext(ctx, `
		INSERT INTO calendar_availabilities (user_id, start_at, end_at, kind, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?) RETURNING `+availabilityColumns,
		userID, slot.StartAt.Unix(), slot.EndAt.Unix(), kind, now.Unix(), now.Unix())
	return scanAvailability(row)
}

func (s *Service) EnsureAvailability(ctx context.Context, tx Executor, userID int64, slot Slot, now time.Time) error {
	if !slot.Valid(maxAvailabilitySpan) {
		return ErrInvalidRequest
	}
	open, err := readOpenSlots(ctx, tx, userID, Window{slot.StartAt, slot.EndAt})
	if err != nil {
		return err
	}
	for _, gap := range subtractSlots([]Slot{slot}, mergeSlots(open)) {
		if _, err := insertAvailability(ctx, tx, userID, gap, "offer_gap", now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) save(ctx context.Context, userID int64, id *int64, input AvailabilityInput) (Availability, error) {
	if !input.Slot.Valid(maxAvailabilitySpan) || (input.Repeat != "" && input.Repeat != Weekly) {
		return Availability{}, ErrInvalidRequest
	}
	kind := "once"
	if input.Repeat == Weekly {
		kind = Weekly
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Availability{}, err
	}
	defer tx.Rollback()

	start, end := input.StartAt.Unix(), input.EndAt.Unix()
	now := s.now()
	var record Availability
	if id == nil {
		record, err = insertAvailability(ctx, tx, userID, input.Slot, kind, now)
	} else {
		row := tx.QueryRowContext(ctx, `
			UPDATE calendar_availabilities SET start_at = ?, end_at = ?, kind = ?, updated_at = ?
			WHERE id = ? AND user_id = ? RETURNING `+availabilityColumns, start, end, kind, now.Unix(), *id, userID)
		record, err = scanAvailability(row)
		if errors.Is(err, sql.ErrNoRows) {
			return Availability{}, ErrAvailabilityNotFound
		}
	}
	if err != nil {
		return Availability{}, err
	}

	if kind == "once" {
		var overlaps bool
		err = tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM calendar_availabilities
			WHERE user_id = ? AND id <> ? AND kind <> 'weekly' AND start_at < ? AND end_at > ?)`,
			userID, record.ID, end, start).Scan(&overlaps)
		if err != nil {
			return Availability{}, err
		}
		if overlaps {
			return Availability{}, ErrAvailabilityConflict
		}
	}
	if err := tx.Commit(); err != nil {
		return Availability{}, err
	}
	return record, nil
}

func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	result, err := s.db.ExecContext(ctx, "DELETE FROM calendar_availabilities WHERE id = ? AND user_id = ?", id, userID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrAvailabilityNotFound
	}
	return nil
}
