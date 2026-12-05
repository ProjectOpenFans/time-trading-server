package profile

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"slices"

	"time-trading-server/internal/calendar"
)

type ListSort string

const (
	SortDefault        ListSort = "default"
	SortAvailableToday ListSort = "available_today"
	SortNewlyListed    ListSort = "newly_listed"
	SortMostMinutes    ListSort = "minutes_7d_desc"
	SortHourlyRateAsc  ListSort = "hourly_rate_asc"
	SortHourlyRateDesc ListSort = "hourly_rate_desc"
)

type ListCriteria struct {
	Sort               ListSort `json:"sort"`
	City               string   `json:"city,omitempty"`
	Gender             string   `json:"gender,omitempty"`
	MinHourlyRateCents int64    `json:"min_hourly_rate_cents,omitempty"`
	MaxHourlyRateCents *int64   `json:"max_hourly_rate_cents,omitempty"`
}

type ListQuery struct {
	ListCriteria
	Limit  int
	Cursor string
}

func (q ListCriteria) valid() bool {
	switch q.Sort {
	case SortDefault, SortAvailableToday, SortNewlyListed, SortMostMinutes, SortHourlyRateAsc, SortHourlyRateDesc:
	default:
		return false
	}
	return (q.City == "" || slices.Contains(SupportedCities(), q.City)) &&
		(q.Gender == "" || validGender(q.Gender)) &&
		q.MinHourlyRateCents >= 0 && (q.MaxHourlyRateCents == nil || *q.MaxHourlyRateCents >= q.MinHourlyRateCents)
}

type listedSeller struct {
	UserID, CreatedAt, FirstListedAt, HourlyRateCents int64
	City, Gender                                      string
}

func (q ListCriteria) matches(s listedSeller) bool {
	return (q.City == "" || q.City == s.City) &&
		(q.Gender == "" || q.Gender == s.Gender) &&
		s.HourlyRateCents >= q.MinHourlyRateCents &&
		(q.MaxHourlyRateCents == nil || s.HourlyRateCents <= *q.MaxHourlyRateCents)
}

type listPosition struct {
	Value     int64 `json:"value"`
	CreatedAt int64 `json:"created_at"`
	UserID    int64 `json:"user_id"`
}

func (order ListSort) position(s listedSeller, free calendar.WeekAvailability) listPosition {
	p := listPosition{CreatedAt: s.CreatedAt, UserID: s.UserID}
	switch order {
	case SortAvailableToday:
		if free.AvailableToday {
			p.Value = 1
		}
	case SortNewlyListed:
		p.Value = s.FirstListedAt
	case SortMostMinutes:
		p.Value = free.Minutes
	case SortHourlyRateAsc, SortHourlyRateDesc:
		p.Value = s.HourlyRateCents
	}
	return p
}

func (order ListSort) compare(a, b listPosition) int {
	primary := cmp.Compare(b.Value, a.Value)
	if order == SortHourlyRateAsc {
		primary = cmp.Compare(a.Value, b.Value)
	}
	return cmp.Or(primary, cmp.Compare(b.CreatedAt, a.CreatedAt), cmp.Compare(b.UserID, a.UserID))
}

func (q ListQuery) pageIDs(sellers []listedSeller, free map[int64]calendar.WeekAvailability, after *listPosition) ([]int64, *string, error) {
	positions := make([]listPosition, 0, len(sellers))
	for _, seller := range sellers {
		if !q.matches(seller) {
			continue
		}
		p := q.Sort.position(seller, free[seller.UserID])
		if after == nil || q.Sort.compare(p, *after) > 0 {
			positions = append(positions, p)
		}
	}
	slices.SortFunc(positions, q.Sort.compare)
	var next *string
	if len(positions) > q.Limit {
		positions = positions[:q.Limit]
		token, err := q.cursorFor(positions[len(positions)-1])
		if err != nil {
			return nil, nil, err
		}
		next = &token
	}
	ids := make([]int64, len(positions))
	for i, p := range positions {
		ids[i] = p.UserID
	}
	return ids, next, nil
}

type listCursor struct {
	ListCriteria
	After listPosition `json:"after"`
}

func (q ListCriteria) cursorFor(p listPosition) (string, error) {
	raw, err := json.Marshal(listCursor{ListCriteria: q, After: p})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (q ListCriteria) readCursor(token string) (*listPosition, error) {
	if token == "" {
		return nil, nil
	}
	if len(token) > 1024 {
		return nil, ErrInvalidRequest
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	var c listCursor
	if err != nil || json.Unmarshal(raw, &c) != nil || c.After.UserID <= 0 {
		return nil, ErrInvalidRequest
	}
	expected, err := q.cursorFor(c.After)
	if err != nil {
		return nil, err
	}
	if expected != token {
		return nil, ErrInvalidRequest
	}
	return &c.After, nil
}
