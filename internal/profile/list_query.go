package profile

import (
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
	ViewerID int64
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
	UserID, FirstListedAt, HourlyRateCents, GuideCents int64
	City, Gender, Lane                                 string
	HasAvatar, FitCurrent                              bool
	TagCount, Look, Clear, Fit                         int64
	Week                                               calendar.WeekAvailability
	Total                                              int64
}

func (q ListCriteria) matches(s listedSeller) bool {
	return (q.City == "" || q.City == s.City) &&
		(q.Gender == "" || q.Gender == s.Gender) &&
		s.HourlyRateCents >= q.MinHourlyRateCents &&
		(q.MaxHourlyRateCents == nil || s.HourlyRateCents <= *q.MaxHourlyRateCents)
}
