package calendar

import (
	"context"
	"database/sql"
	"time"
)

func OpenRecords(ctx context.Context, exec Executor, userID int64) ([]Availability, error) {
	rows, err := exec.QueryContext(ctx, "SELECT "+availabilityColumns+" FROM calendar_availabilities WHERE user_id=? ORDER BY start_at,id", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	records := []Availability{}
	for rows.Next() {
		a, err := scanAvailability(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, a)
	}
	return records, rows.Err()
}

type Edit struct {
	ID     int64              `json:"id"`
	Before *AvailabilityInput `json:"before,omitempty"`
	After  *AvailabilityInput `json:"after,omitempty"`
}

func SameInput(a, b AvailabilityInput) bool {
	return a.StartAt.Equal(b.StartAt) && a.EndAt.Equal(b.EndAt) && a.Repeat == b.Repeat
}

func ApplyEdits(ctx context.Context, tx *sql.Tx, userID int64, edits []Edit, now time.Time) error {
	var written []Availability
	for _, edit := range edits {
		var id *int64
		if edit.ID > 0 {
			a, err := scanAvailability(tx.QueryRowContext(ctx, "SELECT "+availabilityColumns+" FROM calendar_availabilities WHERE user_id=? AND id=?", userID, edit.ID))
			if err == sql.ErrNoRows {
				return ErrAvailabilityConflict
			}
			if err != nil {
				return err
			}
			if edit.Before == nil || !SameInput(a.AvailabilityInput, *edit.Before) {
				return ErrAvailabilityConflict
			}
			id = &edit.ID
		}
		if edit.After == nil {
			if id == nil {
				return ErrInvalidRequest
			}
			if err := deleteRecord(ctx, tx, userID, *id); err != nil {
				return err
			}
			continue
		}
		a, err := writeAvailability(ctx, tx, userID, id, *edit.After, now)
		if err != nil {
			return err
		}
		written = append(written, a)
	}
	for _, a := range written {
		if err := checkOverlap(ctx, tx, userID, a); err != nil {
			return err
		}
	}
	return nil
}

func HasFutureAvailability(ctx context.Context, tx *sql.Tx, userID int64, records []AvailabilityInput, now time.Time) (bool, error) {
	cutoff := CeilToMinute(now)
	for _, record := range records {
		if record.Repeat == Weekly {
			return true, nil
		}
		from := record.StartAt
		if from.Before(cutoff) {
			from = cutoff
		}
		if record.EndAt.Sub(from) < minSlotDuration {
			continue
		}
		free, err := PublicSlots(ctx, tx, userID, Window{From: from, To: record.EndAt})
		if err != nil {
			return false, err
		}
		if len(free) > 0 {
			return true, nil
		}
	}
	return false, nil
}
