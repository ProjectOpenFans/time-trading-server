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
	ID    int64              `json:"id"`
	After *AvailabilityInput `json:"after,omitempty"`
}

func SameInput(a, b AvailabilityInput) bool {
	return a.StartAt.Equal(b.StartAt) && a.EndAt.Equal(b.EndAt) && a.Repeat == b.Repeat
}

func ApplyEdits(ctx context.Context, tx *sql.Tx, userID int64, edits []Edit, dates []DateOverride, now time.Time) error {
	if len(edits) == 0 && len(dates) == 0 {
		return nil
	}
	return protectBookingSlots(ctx, tx, userID, now, func() error {
		if err := writeEdits(ctx, tx, userID, edits, now); err != nil {
			return err
		}
		for _, d := range dates {
			if err := writeDateOverride(ctx, tx, userID, d); err != nil {
				return err
			}
		}
		return nil
	})
}

func writeEdits(ctx context.Context, tx *sql.Tx, userID int64, edits []Edit, now time.Time) error {
	var written []Availability
	for _, edit := range edits {
		if edit.After == nil {
			if edit.ID <= 0 {
				return ErrInvalidRequest
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM calendar_availabilities WHERE id=? AND user_id=?", edit.ID, userID); err != nil {
				return err
			}
			continue
		}
		if !edit.After.Valid() {
			return ErrInvalidRequest
		}
		var id *int64
		if edit.ID > 0 {
			id = &edit.ID
		}
		a, err := upsertAvailability(ctx, tx, userID, id, edit.After.Slot, edit.After.kind(), now)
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
