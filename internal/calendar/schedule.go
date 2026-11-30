package calendar

import (
	"errors"
	"time"
)

const (
	quarterHour         = 15 * time.Minute
	maxAvailabilitySpan = 31 * 24 * time.Hour
	maxWindowSpan       = 62 * 24 * time.Hour
)

var (
	ErrInvalidRequest       = errors.New("invalid calendar request")
	ErrAvailabilityNotFound = errors.New("availability not found")
	ErrAvailabilityConflict = errors.New("availability overlaps another availability")
)

type Slot struct {
	StartAt time.Time `json:"start_at"`
	EndAt   time.Time `json:"end_at"`
}

type Availability struct {
	ID int64 `json:"id"`
	Slot
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Window struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (slot Slot) valid() bool {
	return OnQuarterHour(slot.StartAt) && OnQuarterHour(slot.EndAt) &&
		slot.StartAt.Before(slot.EndAt) && slot.EndAt.Sub(slot.StartAt) <= maxAvailabilitySpan
}

func (w Window) valid() bool {
	return w.From.Before(w.To) && w.To.Sub(w.From) <= maxWindowSpan
}

func OnQuarterHour(t time.Time) bool {
	return t.Nanosecond() == 0 && t.Unix()%int64(quarterHour/time.Second) == 0
}

func CeilToQuarterHour(t time.Time) time.Time {
	return ceilToQuarterHour(t)
}

func ceilToQuarterHour(t time.Time) time.Time {
	floor := t.UTC().Truncate(quarterHour)
	if t.Equal(floor) {
		return floor
	}
	return floor.Add(quarterHour)
}

func ceilUnix(t time.Time) int64 {
	seconds := t.Unix()
	if t.Nanosecond() != 0 {
		seconds++
	}
	return seconds
}

func mergeSlots(ordered []Slot) []Slot {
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
	for _, open := range mergeSlots(ordered) {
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
	free := subtractSlots(mergeSlots(ordered), occupied)
	result := make([]Slot, 0, len(free))
	for _, slot := range free {
		if slot.StartAt.Before(w.From) {
			slot.StartAt = w.From.UTC()
		}
		if slot.EndAt.After(w.To) {
			slot.EndAt = w.To.UTC()
		}
		if slot.EndAt.Sub(slot.StartAt) >= quarterHour {
			result = append(result, slot)
		}
	}
	return result
}
