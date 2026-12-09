package calendar

import (
	"errors"
	"regexp"
	"slices"
	"strings"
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

func (slot Slot) intersection(other Slot) Slot {
	if slot.StartAt.Before(other.StartAt) {
		slot.StartAt = other.StartAt
	}
	if slot.EndAt.After(other.EndAt) {
		slot.EndAt = other.EndAt
	}
	return slot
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

type Rules struct {
	Availabilities []Availability `json:"availabilities"`
	DateOverrides  []DateOverride `json:"date_overrides"`
}

func (r Rules) openSlots() []Slot {
	open := make([]Slot, 0, len(r.Availabilities)+len(r.DateOverrides))
	for _, record := range r.Availabilities {
		open = append(open, record.Slot)
	}
	open = append(open, overrideSlots(r.DateOverrides, Available)...)
	slices.SortFunc(open, func(a, b Slot) int { return a.StartAt.Compare(b.StartAt) })
	return subtractSlots(MergeOrderedSlots(open), overrideSlots(r.DateOverrides, Unavailable))
}

func (r Rules) coverage(slot Slot) []Slot {
	window := Window{slot.StartAt, slot.EndAt}
	var within Rules
	for _, a := range r.Availabilities {
		within.Availabilities = a.appendOccurrences(within.Availabilities, window)
	}
	for _, d := range r.DateOverrides {
		if d.StartAt.Before(slot.EndAt) && d.EndAt.After(slot.StartAt) {
			within.DateOverrides = append(within.DateOverrides, d)
		}
	}
	return window.freeSlots(within.openSlots(), nil, time.Minute)
}

type Window struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func NextSevenDays(now time.Time) Window {
	return Window{From: now, To: beijingMidnight(now, 7)}
}

func beijingMidnight(now time.Time, daysAhead int) time.Time {
	local := now.In(time.FixedZone("北京时间", 8*60*60))
	return time.Date(local.Year(), local.Month(), local.Day()+daysAhead, 0, 0, 0, 0, local.Location())
}

func TotalMinutes(slots []Slot) int64 {
	var minutes int64
	for _, slot := range slots {
		minutes += int64(slot.EndAt.Sub(slot.StartAt) / time.Minute)
	}
	return minutes
}

func (slot Slot) Valid(maxDuration time.Duration) bool {
	duration := slot.EndAt.Sub(slot.StartAt)
	return duration >= minSlotDuration && duration <= maxDuration && slot.minuteAligned()
}

func (slot Slot) minuteAligned() bool {
	return slot.StartAt.Equal(slot.StartAt.Truncate(time.Minute)) && slot.EndAt.Equal(slot.EndAt.Truncate(time.Minute))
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
		if a.StartAt.Before(window.To) && a.EndAt.After(window.From) {
			return append(records, a)
		}
		return records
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
		slot = slot.intersection(Slot{from, to})
		if slot.EndAt.Sub(slot.StartAt) >= minimum {
			result = append(result, slot)
		}
	}
	return result
}

var calendarTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(\.\d{1,9})?([Zz]|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func ParseTime(value string) (time.Time, bool) {
	if !calendarTimestamp.MatchString(value) {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, strings.ToUpper(value))
	if err != nil {
		return time.Time{}, false
	}
	t = t.UTC()
	return t, t.Year() >= 0 && t.Year() <= 9999
}
