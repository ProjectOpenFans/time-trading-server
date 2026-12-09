package calendar

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type WeekAvailability struct {
	Minutes        int64
	AvailableToday bool
	Earliest       time.Time
}

func WeekAvailabilityByUser(ctx context.Context, tx *sql.Tx, userIDs []int64, now time.Time) (map[int64]WeekAvailability, error) {
	byUser := make(map[int64]WeekAvailability, len(userIDs))
	if len(userIDs) == 0 {
		return byUser, nil
	}
	ids, err := json.Marshal(userIDs)
	if err != nil {
		return nil, err
	}
	window := NextSevenDays(now)
	tomorrow := beijingMidnight(now, 1)
	from, to := window.From.Unix(), window.To.Unix()
	rows, err := tx.QueryContext(ctx, `
		WITH users_in_scope(id) AS (SELECT value FROM json_each(?))
		SELECT user_id, start_at, end_at, kind FROM calendar_availabilities
		WHERE user_id IN (SELECT id FROM users_in_scope) AND `+availabilityInWindow+`
		UNION ALL
		SELECT user_id, start_at, end_at, state FROM calendar_date_overrides
		WHERE user_id IN (SELECT id FROM users_in_scope) AND start_at < ? AND end_at > ?
		UNION ALL
		SELECT e.user_id, e.start_at, e.end_at, 'booking'`+bookingEventsFrom+`
		WHERE e.user_id IN (SELECT id FROM users_in_scope) AND `+occupiedInWindow+`
		ORDER BY user_id, start_at`, string(ids), to, from, to, from, to, from, now.UnixMicro())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var currentID int64
	var rules Rules
	var occupied []Slot
	saveAvailability := func() {
		if currentID != 0 {
			free := window.availableSlots(rules.openSlots(), occupied...)
			week := WeekAvailability{
				Minutes:        TotalMinutes(free),
				AvailableToday: len(free) > 0 && tomorrow.Sub(free[0].StartAt) >= minSlotDuration,
			}
			if len(free) > 0 {
				week.Earliest = free[0].StartAt
			}
			byUser[currentID] = week
		}
	}
	for rows.Next() {
		var userID, start, end int64
		var kind string
		if err := rows.Scan(&userID, &start, &end, &kind); err != nil {
			return nil, err
		}
		if userID != currentID {
			saveAvailability()
			currentID = userID
			rules = Rules{}
			occupied = nil
		}
		slot := slotFromUnix(start, end)
		switch kind {
		case "booking":
			occupied = append(occupied, slot)
		case string(Available), string(Unavailable):
			rules.DateOverrides = append(rules.DateOverrides, DateOverride{slot, DateState(kind)})
		default:
			a := Availability{AvailabilityInput: AvailabilityInput{Slot: slot, Repeat: kind}}
			rules.Availabilities = a.appendOccurrences(rules.Availabilities, window)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	saveAvailability()
	return byUser, nil
}
