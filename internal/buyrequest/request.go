package buyrequest

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/calendar"
)

var (
	ErrNotFound       = errors.New("buy request not found")
	ErrPublished      = errors.New("buy request already published")
	ErrUnauthorized   = errors.New("buy request needs a user")
	ErrInvalidRequest = errors.New("invalid buy request")
)

type FieldError string

func (e FieldError) Error() string { return string(e) }

const (
	ErrTarget             FieldError = "target_user_id"
	ErrTitle              FieldError = "title"
	ErrDetails            FieldError = "details"
	ErrAttachments        FieldError = "attachments"
	ErrDuration           FieldError = "duration_minutes"
	ErrExpectedTotalPrice FieldError = "expected_total_price_cents"
	ErrWindows            FieldError = "time_windows"
	ErrMeetingMode        FieldError = "meeting_mode"
	ErrLocation           FieldError = "location"
	Draft                            = "draft"
	Published                        = "published"
)

type Change[T any] struct {
	Set   bool
	Value T
}

func Set[T any](value T) Change[T] { return Change[T]{Set: true, Value: value} }

func (c *Change[T]) UnmarshalJSON(data []byte) error {
	var value T
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	*c = Set(value)
	return nil
}

func (c Change[T]) apply(dst *T) {
	if c.Set {
		*dst = c.Value
	}
}

type Attachment struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	SizeBytes *int64 `json:"size_bytes"`
}

func (a Attachment) valid() bool {
	if strings.TrimSpace(a.Name) == "" || a.SizeBytes == nil || *a.SizeBytes < 0 {
		return false
	}
	u, err := url.Parse(a.URL)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil
}

type Patch struct {
	Attachments              Change[[]Attachment]    `json:"attachments"`
	HourlyRateCents          Change[*int64]          `json:"hourly_rate_cents"`
	TargetUserID             Change[*int64]          `json:"target_user_id"`
	Title                    Change[string]          `json:"title"`
	Details                  Change[string]          `json:"details"`
	CounterpartyRequirements Change[string]          `json:"counterparty_requirements"`
	ExpectedTotalPriceCents  Change[*int64]          `json:"expected_total_price_cents"`
	DurationMinutes          Change[*int64]          `json:"duration_minutes"`
	TimeWindows              Change[[]calendar.Slot] `json:"time_windows"`
	MeetingMode              Change[string]          `json:"meeting_mode"`
	Location                 Change[string]          `json:"location"`
	PrivateNotes             Change[string]          `json:"private_notes"`
}

type BuyRequest struct {
	Attachments              []Attachment    `json:"attachments"`
	HourlyRateCents          *int64          `json:"hourly_rate_cents,omitempty"`
	ID                       int64           `json:"id"`
	BuyerID                  *int64          `json:"buyer_id"`
	TargetUserID             *int64          `json:"target_user_id"`
	Title                    string          `json:"title"`
	Details                  string          `json:"details"`
	CounterpartyRequirements string          `json:"counterparty_requirements"`
	ExpectedTotalPriceCents  *int64          `json:"expected_total_price_cents"`
	DurationMinutes          *int64          `json:"duration_minutes"`
	TimeWindows              []calendar.Slot `json:"time_windows"`
	MeetingMode              string          `json:"meeting_mode,omitempty"`
	Location                 string          `json:"location,omitempty"`
	PrivateNotes             string          `json:"private_notes"`
	Status                   string          `json:"status"`
	CreatedAt                time.Time       `json:"created_at"`
	UpdatedAt                time.Time       `json:"updated_at"`
	PublishedAt              *time.Time      `json:"published_at"`
	PublishedTerms           *PublishedTerms `json:"published_terms,omitempty"`
}

type PublishedTerms struct {
	HourlyRateCents  *int64   `json:"hourly_rate_cents"`
	PricingBasis     []string `json:"pricing_basis"`
	RateSource       string   `json:"rate_source,omitempty"`
	PricingConfirmed bool     `json:"pricing_confirmed"`
	TimeConfirmed    bool     `json:"time_confirmed"`
}

func (p Patch) apply(r *BuyRequest) error {
	p.TargetUserID.apply(&r.TargetUserID)
	p.Title.apply(&r.Title)
	p.HourlyRateCents.apply(&r.HourlyRateCents)
	if r.HourlyRateCents != nil && *r.HourlyRateCents <= 0 {
		return ErrHourlyRate
	}
	if p.Attachments.Set {
		if len(p.Attachments.Value) > 9 {
			return ErrAttachments
		}
		for _, a := range p.Attachments.Value {
			if !a.valid() {
				return ErrAttachments
			}
		}
		r.Attachments = append([]Attachment{}, p.Attachments.Value...)
	}
	p.Details.apply(&r.Details)
	p.CounterpartyRequirements.apply(&r.CounterpartyRequirements)
	p.ExpectedTotalPriceCents.apply(&r.ExpectedTotalPriceCents)
	p.DurationMinutes.apply(&r.DurationMinutes)
	p.MeetingMode.apply(&r.MeetingMode)
	p.Location.apply(&r.Location)
	p.PrivateNotes.apply(&r.PrivateNotes)
	r.Title = strings.TrimSpace(r.Title)
	if strings.ContainsAny(r.Title, "\n\r\x00") {
		return ErrTitle
	}
	if r.ExpectedTotalPriceCents != nil && *r.ExpectedTotalPriceCents <= 0 {
		return ErrExpectedTotalPrice
	}
	if r.DurationMinutes != nil && *r.DurationMinutes <= 0 {
		return ErrDuration
	}
	switch r.MeetingMode {
	case "offline":
		r.Location = strings.TrimSpace(r.Location)
	case "online", "":
		r.Location = ""
	default:
		return ErrMeetingMode
	}
	if p.TimeWindows.Set {
		windows, err := normalizeWindows(p.TimeWindows.Value)
		if err != nil {
			return err
		}
		r.TimeWindows = windows
	}
	return nil
}

func normalizeWindows(windows []calendar.Slot) ([]calendar.Slot, error) {
	ordered := slices.Clone(windows)
	for i, slot := range ordered {
		start, end := slot.StartAt.UTC(), slot.EndAt.UTC()
		if start.IsZero() || end.IsZero() || !end.After(start) ||
			start.Year() < 0 || end.Year() > 9999 ||
			!start.Equal(start.Truncate(time.Minute)) || !end.Equal(end.Truncate(time.Minute)) {
			return nil, ErrWindows
		}
		ordered[i] = calendar.Slot{StartAt: start, EndAt: end}
	}
	slices.SortFunc(ordered, func(a, b calendar.Slot) int { return a.StartAt.Compare(b.StartAt) })
	return calendar.MergeOrderedSlots(ordered), nil
}
