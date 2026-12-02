package calendar

import (
	"errors"
	"time"
)

const (
	minSlotDuration     = 5 * time.Minute
	maxAvailabilitySpan = 31 * 24 * time.Hour
	maxWindowSpan       = 62 * 24 * time.Hour
	Weekly              = "weekly"
)

var (
	lastCalendarMinute      = time.Date(9999, 12, 31, 23, 59, 0, 0, time.UTC)
	ErrInvalidRequest       = errors.New("invalid calendar request")
	ErrAvailabilityNotFound = errors.New("availability not found")
	ErrAvailabilityConflict = errors.New("availability overlaps another availability")
)

type Slot struct {
	StartAt time.Time `json:"start_at"`
	EndAt   time.Time `json:"end_at"`
}

type AvailabilityInput struct {
	Slot
	Repeat string `json:"repeat,omitempty"`
}

type Availability struct {
	ID int64 `json:"id"`
	AvailabilityInput
	FirstSlot *Slot     `json:"first_slot,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Window struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (slot Slot) Valid(maxDuration time.Duration) bool {
	duration := slot.EndAt.Sub(slot.StartAt)
	return duration >= minSlotDuration && duration <= maxDuration &&
		slot.StartAt.Equal(slot.StartAt.Truncate(time.Minute)) && slot.EndAt.Equal(slot.EndAt.Truncate(time.Minute))
}

func (w Window) valid() bool {
	return w.From.Before(w.To) && w.To.Sub(w.From) <= maxWindowSpan
}

func CeilToMinute(t time.Time) time.Time {
	floor := t.UTC().Truncate(time.Minute)
	if t.Equal(floor) {
		return floor
	}
	return floor.Add(time.Minute)
}

func ceilUnix(t time.Time) int64 {
	seconds := t.Unix()
	if t.Nanosecond() != 0 {
		seconds++
	}
	return seconds
}

func (a Availability) appendOccurrences(records []Availability, window Window) []Availability {
	if a.Repeat != Weekly {
		return append(records, a)
	}
	const weekSeconds = 7 * 24 * 60 * 60
	lastRFC3339Minute := lastCalendarMinute.Unix()
	until := min(ceilUnix(window.To), lastRFC3339Minute)
	from := window.From.Unix()
	if from >= until {
		return records
	}
	start, end := a.StartAt.Unix(), a.EndAt.Unix()
	if end <= from {
		weeks := (from-end)/weekSeconds + 1
		start += weeks * weekSeconds
		end += weeks * weekSeconds
	}
	for start < until {
		a.Slot = slotFromUnix(start, min(end, lastRFC3339Minute))
		records = append(records, a)
		start += weekSeconds
		end += weekSeconds
	}
	return records
}

func MergeOrderedSlots(ordered []Slot) []Slot {
	merged := make([]Slot, 0, len(ordered))
	for _, slot := range ordered {
		if len(merged) == 0 || slot.StartAt.After(merged[len(merged)-1].EndAt) {
			merged = append(merged, slot)
			continue
		}
		last := &merged[len(merged)-1]
		if slot.EndAt.After(last.EndAt) {
			last.EndAt = slot.EndAt
		}
	}
	return merged
}

func coversSlot(ordered []Slot, requested Slot) bool {
	for _, open := range MergeOrderedSlots(ordered) {
		if !open.StartAt.After(requested.StartAt) && !open.EndAt.Before(requested.EndAt) {
			return true
		}
	}
	return false
}

func subtractSlots(open, occupied []Slot) []Slot {
	free := make([]Slot, 0, len(open))
	next := 0
	for _, slot := range open {
		for next < len(occupied) && occupied[next].StartAt.Before(slot.EndAt) {
			event := occupied[next]
			if !event.EndAt.After(slot.StartAt) {
				next++
				continue
			}
			if slot.StartAt.Before(event.StartAt) {
				free = append(free, Slot{slot.StartAt, event.StartAt})
			}
			if !event.EndAt.Before(slot.EndAt) {
				slot.StartAt = slot.EndAt
				break
			}
			slot.StartAt = event.EndAt
			next++
		}
		if slot.StartAt.Before(slot.EndAt) {
			free = append(free, slot)
		}
	}
	return free
}

func (w Window) availableSlots(ordered []Slot, occupied ...Slot) []Slot {
	return w.freeSlots(ordered, occupied, minSlotDuration)
}

func (w Window) freeSlots(ordered, occupied []Slot, minimum time.Duration) []Slot {
	from := CeilToMinute(w.From)
	to := w.To.UTC().Truncate(time.Minute)
	free := subtractSlots(MergeOrderedSlots(ordered), occupied)
	result := make([]Slot, 0, len(free))
	for _, slot := range free {
		if slot.StartAt.Before(from) {
			slot.StartAt = from
		}
		if slot.EndAt.After(to) {
			slot.EndAt = to
		}
		if slot.EndAt.Sub(slot.StartAt) >= minimum {
			result = append(result, slot)
		}
	}
	return result
}
