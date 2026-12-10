package calendar

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

var ErrOccupiedTime = errors.New("profile edit affects an occupied slot")

func (r *Rules) SetOpening(slot Slot, weekly, open bool) (bool, error) {
	if !slot.Valid(24 * time.Hour) {
		return false, ErrInvalidRequest
	}
	if !weekly {
		covered := r.coverage(slot)
		parts, state := covered, Unavailable
		if open {
			parts, state = subtractSlots([]Slot{slot}, covered), Available
		}
		for _, part := range parts {
			r.DateOverrides = (DateOverride{part, state}).ApplyTo(r.DateOverrides)
		}
		return len(parts) != 0, nil
	}
	var remaining []Availability
	var weeklyRules Rules
	var nextID int64 = -1
	for _, record := range r.Availabilities {
		nextID = min(nextID, record.ID-1)
		if record.Repeat == Weekly {
			weeklyRules.Availabilities = append(weeklyRules.Availabilities, record)
		}
	}
	if open {
		parts := subtractSlots([]Slot{slot}, weeklyRules.coverage(slot))
		for _, part := range parts {
			if !part.Valid(24 * time.Hour) {
				return false, ErrInvalidRequest
			}
			r.Availabilities = append(r.Availabilities, Availability{ID: nextID, AvailabilityInput: AvailabilityInput{Slot: part, Repeat: Weekly}})
			nextID--
		}
		return len(parts) != 0, nil
	}
	changed := false
	for _, record := range r.Availabilities {
		if record.Repeat != Weekly {
			remaining = append(remaining, record)
			continue
		}
		const week = 7 * 24 * time.Hour
		offset := (slot.StartAt.Unix() - record.StartAt.Unix()) % int64(week/time.Second)
		if offset > 0 {
			offset -= int64(week / time.Second)
		}
		var cuts []Slot
		for start := record.StartAt.Add(time.Duration(offset) * time.Second); start.Before(record.EndAt); start = start.Add(week) {
			cuts = append(cuts, Slot{start, start.Add(slot.EndAt.Sub(slot.StartAt))})
		}
		parts := subtractSlots([]Slot{record.Slot}, cuts)
		if len(parts) == 1 && parts[0] == record.Slot {
			remaining = append(remaining, record)
			continue
		}
		changed = true
		for i, part := range parts {
			if !part.Valid(maxAvailabilitySpan) {
				return false, ErrInvalidRequest
			}
			piece := record
			piece.Slot = part
			if i > 0 {
				piece.ID = nextID
				nextID--
			}
			remaining = append(remaining, piece)
		}
	}
	r.Availabilities = remaining
	return changed, nil
}

func ApplyProfileEdits(ctx context.Context, tx *sql.Tx, userID int64, before Rules, edits []Edit, dates []DateOverride, now time.Time) error {
	if len(edits)+len(dates) == 0 {
		return nil
	}
	if err := ApplyEdits(ctx, tx, userID, edits, dates, now); err != nil {
		return err
	}
	after, err := ReadRules(ctx, tx, userID, nil)
	if err != nil {
		return err
	}
	occupied, err := readEventSlots(ctx, tx, userID, Window{now, lastCalendarMinute}, now)
	if err != nil {
		return err
	}
	for _, slot := range occupied {
		if !slices.Equal(before.coverage(slot), after.coverage(slot)) {
			return ErrOccupiedTime
		}
	}
	return nil
}
