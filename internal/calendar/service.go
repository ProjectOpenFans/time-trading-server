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
const availabilityInWindow = `start_at < ? AND (end_at > ? OR kind = 'weekly')`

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
		WHERE user_id = ? AND `+availabilityInWindow,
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

func ReadRules(ctx context.Context, exec Executor, userID int64, window *Window) (Rules, error) {
	var r Rules
	var err error
	if window == nil {
		r.Availabilities, err = OpenRecords(ctx, exec, userID)
	} else {
		if !window.valid() {
			return Rules{}, ErrInvalidRequest
		}
		r.Availabilities, err = listAvailabilities(ctx, exec, userID, *window)
	}
	if err != nil {
		return Rules{}, err
	}
	r.DateOverrides, err = dateOverrides(ctx, exec, userID, window)
	return r, err
}

func (s *Service) AvailableSlots(ctx context.Context, userID int64, window Window) ([]Slot, error) {
	if !window.valid() {
		return nil, ErrInvalidRequest
	}
	now := s.now()
	if window.From.Before(now) {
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
	slots, err := PublicSlots(ctx, tx, userID, window, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return slots, nil
}

func PublicSlots(ctx context.Context, tx *sql.Tx, userID int64, window Window, now time.Time) ([]Slot, error) {
	if !window.valid() {
		return nil, ErrInvalidRequest
	}
	open, occupied, err := readCalendarSlots(ctx, tx, userID, window, now)
	if err != nil {
		return nil, err
	}
	return window.availableSlots(open, occupied...), nil
}

func readCalendarSlots(ctx context.Context, exec Executor, userID int64, window Window, now time.Time) ([]Slot, []Slot, error) {
	rules, err := ReadRules(ctx, exec, userID, &window)
	if err != nil {
		return nil, nil, err
	}
	occupied, err := readEventSlots(ctx, exec, userID, window, now)
	return rules.openSlots(), occupied, err
}

func (s *Service) HasAvailableMinutes(ctx context.Context, exec Executor, userID int64, window Window, minutes int64) (bool, error) {
	return hasAvailableMinutes(ctx, exec, userID, window, minutes, s.now())
}

func HasFutureAvailability(ctx context.Context, tx *sql.Tx, userID int64, now time.Time) (bool, error) {
	return hasAvailableMinutes(ctx, tx, userID, Window{From: CeilToMinute(now), To: lastCalendarMinute}, int64(minSlotDuration/time.Minute), now)
}

func hasAvailableMinutes(ctx context.Context, exec Executor, userID int64, window Window, minutes int64, now time.Time) (bool, error) {
	var continuousStart, lastEnd time.Time
	for from := window.From; from.Before(window.To); {
		earliest := from
		if lastEnd.Equal(from) {
			earliest = continuousStart
		}
		if (window.To.Unix()-earliest.Unix())/60 < minutes {
			return false, nil
		}
		to := from.Add(maxWindowSpan)
		if to.After(window.To) {
			to = window.To
		}
		part := Window{From: from, To: to}
		open, occupied, err := readCalendarSlots(ctx, exec, userID, part, now)
		if err != nil {
			return false, err
		}
		if len(open) == 0 && to.Before(window.To) {
			var next *int64
			err := exec.QueryRowContext(ctx, `WITH resume(at) AS (
				SELECT coalesce((SELECT end_at FROM calendar_date_overrides
					WHERE user_id = ?1 AND state = 'unavailable' AND start_at <= ?2 AND end_at > ?2), ?2)
			) SELECT min(max(start_at, at)) FROM resume CROSS JOIN (
				SELECT start_at FROM calendar_availabilities
				WHERE user_id = ?1 AND start_at < ?3 AND (end_at > ?2 OR kind = 'weekly')
				UNION ALL SELECT start_at FROM calendar_date_overrides
				WHERE user_id = ?1 AND state = 'available' AND start_at < ?3 AND end_at > ?2
			)`, userID, to.Unix(), ceilUnix(window.To)).Scan(&next)
			if err != nil || next == nil {
				return false, err
			}
			from = time.Unix(*next, 0).UTC()
			continue
		}
		for _, slot := range part.freeSlots(open, occupied, time.Minute) {
			if !slot.StartAt.Equal(lastEnd) {
				continuousStart = slot.StartAt
			}
			lastEnd = slot.EndAt
			if (lastEnd.Unix()-continuousStart.Unix())/60 >= minutes {
				return true, nil
			}
		}
		from = to
	}
	return false, nil
}

func readEventSlots(ctx context.Context, exec Executor, userID int64, window Window, now time.Time) ([]Slot, error) {
	rows, err := exec.QueryContext(ctx, "SELECT e.start_at, e.end_at"+eventWindowFilter, userID, ceilUnix(window.To), window.From.Unix(), now.UnixMicro())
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

func upsertAvailability(ctx context.Context, tx Executor, userID int64, id *int64, slot Slot, kind string, now time.Time) (Availability, error) {
	row := tx.QueryRowContext(ctx, `
		INSERT INTO calendar_availabilities (id, user_id, start_at, end_at, kind, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET start_at=excluded.start_at, end_at=excluded.end_at, kind=excluded.kind, updated_at=excluded.updated_at
		WHERE calendar_availabilities.user_id=excluded.user_id RETURNING `+availabilityColumns,
		id, userID, slot.StartAt.Unix(), slot.EndAt.Unix(), kind, now.Unix(), now.Unix())
	record, err := scanAvailability(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Availability{}, ErrAvailabilityNotFound
	}
	return record, err
}

func (s *Service) EnsureAvailability(ctx context.Context, tx Executor, userID int64, slot Slot, now time.Time) error {
	if !slot.Valid(maxAvailabilitySpan) {
		return ErrInvalidRequest
	}
	window := Window{slot.StartAt, slot.EndAt}
	rules, err := ReadRules(ctx, tx, userID, &window)
	if err != nil {
		return err
	}
	for i, d := range rules.DateOverrides {
		if d.State == Unavailable {
			reopened := DateOverride{slot.intersection(d.Slot), Available}
			if err := writeDateOverride(ctx, tx, userID, reopened); err != nil {
				return err
			}
			rules.DateOverrides[i] = reopened
		}
	}
	for _, gap := range subtractSlots([]Slot{slot}, rules.openSlots()) {
		if _, err := upsertAvailability(ctx, tx, userID, nil, gap, "offer_gap", now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) save(ctx context.Context, userID int64, id *int64, input AvailabilityInput) (Availability, error) {
	var record Availability
	err := s.editSchedule(ctx, userID, id != nil, func(tx Executor) error {
		var err error
		record, err = writeAvailability(ctx, tx, userID, id, input, s.now())
		if err != nil {
			return err
		}
		return checkOverlap(ctx, tx, userID, record)
	})
	if err != nil {
		return Availability{}, err
	}
	return record, nil
}

func (input AvailabilityInput) Valid() bool {
	return input.Slot.Valid(maxAvailabilitySpan) && (input.Repeat == "" || input.Repeat == Weekly)
}

func (input AvailabilityInput) kind() string {
	if input.Repeat == Weekly {
		return Weekly
	}
	return "once"
}

func writeAvailability(ctx context.Context, tx Executor, userID int64, id *int64, input AvailabilityInput, now time.Time) (Availability, error) {
	if !input.Valid() {
		return Availability{}, ErrInvalidRequest
	}
	kind := input.kind()
	start, end := input.StartAt.Unix(), input.EndAt.Unix()
	var err error
	var record Availability
	if id == nil {
		record, err = upsertAvailability(ctx, tx, userID, nil, input.Slot, kind, now)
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

	return record, nil
}

func checkOverlap(ctx context.Context, tx Executor, userID int64, record Availability) error {
	if record.Repeat != Weekly {
		var overlaps bool
		err := tx.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM calendar_availabilities
			WHERE user_id = ? AND id <> ? AND kind <> 'weekly' AND start_at < ? AND end_at > ?)`,
			userID, record.ID, record.EndAt.Unix(), record.StartAt.Unix()).Scan(&overlaps)
		if err != nil {
			return err
		}
		if overlaps {
			return ErrAvailabilityConflict
		}
	}
	return nil
}

func (s *Service) Delete(ctx context.Context, userID, id int64) error {
	return s.editSchedule(ctx, userID, true, func(tx Executor) error {
		return deleteRecord(ctx, tx, userID, id)
	})
}

func deleteRecord(ctx context.Context, exec Executor, userID, id int64) error {
	result, err := exec.ExecContext(ctx, "DELETE FROM calendar_availabilities WHERE id = ? AND user_id = ?", id, userID)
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

func NegotiationSlots(ctx context.Context, db Executor, buyer, seller int64, window Window, now time.Time) ([]Slot, error) {
	earliest := now.Truncate(time.Minute).Add(time.Minute)
	if window.From.Before(earliest) {
		window.From = earliest
	}
	if !window.From.Before(window.To) {
		return []Slot{}, nil
	}
	open, occupied, err := readCalendarSlots(ctx, db, seller, window, now)
	if err != nil {
		return nil, err
	}
	buyerEvents, err := readEventSlots(ctx, db, buyer, window, now)
	if err != nil {
		return nil, err
	}
	slots := window.availableSlots(subtractSlots(open, occupied), buyerEvents...)
	days := []Slot{}
	for _, slot := range slots {
		for slot.StartAt.Before(slot.EndAt) {
			end := beijingMidnight(slot.StartAt, 1)
			if end.After(slot.EndAt) {
				end = slot.EndAt
			}
			if end.Sub(slot.StartAt) >= minSlotDuration {
				days = append(days, Slot{slot.StartAt, end})
			}
			slot.StartAt = end
		}
	}
	return days, nil
}
