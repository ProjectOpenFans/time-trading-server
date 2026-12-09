package profile

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"time-trading-server/internal/files"
)

var (
	ErrInvalidRequest  = errors.New("invalid profile input")
	ErrNotFound        = errors.New("profile not found")
	ErrHandleTaken     = errors.New("profile handle already taken")
	ErrHandleImmutable = errors.New("profile handle is immutable")
)

var handlePattern = regexp.MustCompile(`^[A-Za-z0-9]{3,10}$`)

type Identity struct {
	Handle       string  `json:"handle"`
	Nickname     string  `json:"nickname"`
	AvatarFileID *string `json:"avatar_file_id,omitempty"`
	Gender       string  `json:"gender"`
	City         string  `json:"city"`
}

func SupportedCities() []string {
	return []string{"北京", "上海", "深圳", "杭州", "香港"}
}

func validGender(gender string) bool {
	return gender == "male" || gender == "female"
}

type Profile struct {
	UserID int64 `json:"user_id"`
	Identity
	Avatar      string       `json:"avatar"`
	Attachments []files.File `json:"attachments"`
	ListingFields
	HasListed bool      `json:"has_listed"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func hasForbiddenText(value string) bool {
	return !utf8.ValidString(value) || strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) >= 0
}

func normalizeHandle(value string) (string, error) {
	if !handlePattern.MatchString(value) || strings.Trim(value, "0123456789") == "" {
		return "", ErrInvalidRequest
	}
	return strings.ToUpper(value), nil
}

func (in Identity) normalize() (Identity, error) {
	handle, err := normalizeHandle(in.Handle)
	if err != nil {
		return Identity{}, err
	}
	in.Handle = handle
	for _, field := range []*string{&in.Nickname, &in.Gender, &in.City} {
		if hasForbiddenText(*field) {
			return Identity{}, ErrInvalidRequest
		}
		*field = strings.TrimSpace(*field)
	}
	if in.Nickname == "" || utf8.RuneCountInString(in.Nickname) > 30 || (in.AvatarFileID != nil && !files.ValidIDs([]string{*in.AvatarFileID}, 1)) {
		return Identity{}, ErrInvalidRequest
	}
	if !validGender(in.Gender) {
		return Identity{}, ErrInvalidRequest
	}
	if !slices.Contains(SupportedCities(), in.City) {
		return Identity{}, ErrInvalidRequest
	}
	return in, nil
}
