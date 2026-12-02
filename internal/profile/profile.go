package profile

import (
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrInvalidRequest  = errors.New("invalid profile input")
	ErrNotFound        = errors.New("profile not found")
	ErrHandleTaken     = errors.New("profile handle already taken")
	ErrHandleImmutable = errors.New("profile handle is immutable")
)

var handlePattern = regexp.MustCompile(`^[A-Za-z0-9]{3,10}$`)

type Identity struct {
	Handle   string `json:"handle"`
	Nickname string `json:"nickname"`
	Avatar   string `json:"avatar"`
	Gender   string `json:"gender"`
	City     string `json:"city"`
}

func SupportedCities() []string {
	return []string{"北京", "上海", "深圳", "杭州", "香港"}
}

type Input struct {
	Identity
	Bio                     string   `json:"bio"`
	Tags                    []string `json:"tags"`
	ExpectedHourlyRateCents *int64   `json:"expected_hourly_rate_cents,omitempty"`
}

type Profile struct {
	UserID int64 `json:"user_id"`
	Input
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
	for _, field := range []*string{&in.Nickname, &in.Avatar, &in.Gender, &in.City} {
		if hasForbiddenText(*field) {
			return Identity{}, ErrInvalidRequest
		}
		*field = strings.TrimSpace(*field)
	}
	if in.Nickname == "" || utf8.RuneCountInString(in.Nickname) > 30 || !validAvatar(in.Avatar) {
		return Identity{}, ErrInvalidRequest
	}
	if in.Gender != "male" && in.Gender != "female" {
		return Identity{}, ErrInvalidRequest
	}
	if !slices.Contains(SupportedCities(), in.City) {
		return Identity{}, ErrInvalidRequest
	}
	return in, nil
}

func (in Input) normalize() (Input, error) {
	identity, err := in.Identity.normalize()
	if err != nil {
		return Input{}, err
	}
	in.Identity = identity
	if hasForbiddenText(in.Bio) {
		return Input{}, ErrInvalidRequest
	}
	in.Bio = strings.TrimSpace(in.Bio)
	if utf8.RuneCountInString(in.Bio) > 40 {
		return Input{}, ErrInvalidRequest
	}
	if rate := in.ExpectedHourlyRateCents; rate != nil && (*rate < 1 || *rate > 100_000_000) {
		return Input{}, ErrInvalidRequest
	}
	if in.Tags != nil {
		in.Tags, err = NormalizeTags(in.Tags)
	}
	return in, err
}

func NormalizeTags(input []string) ([]string, error) {
	if len(input) < 1 || len(input) > 20 {
		return nil, ErrInvalidRequest
	}
	tags := make([]string, 0, len(input))
	seen := make(map[string]bool, len(input))
	for _, tag := range input {
		if hasForbiddenText(tag) {
			return nil, ErrInvalidRequest
		}
		tag = strings.TrimSpace(tag)
		if tag == "" || utf8.RuneCountInString(tag) > 20 || seen[tag] {
			return nil, ErrInvalidRequest
		}
		seen[tag] = true
		tags = append(tags, tag)
	}
	return tags, nil
}

func validAvatar(value string) bool {
	if len(value) > 2048 || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return false
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
		return false
	}
	if port := u.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return false
		}
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		addr, err := netip.ParseAddr(host)
		return err == nil && addr.Is6() && addr.Zone() == ""
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r) {
				return false
			}
		}
	}
	if strings.Trim(host, "0123456789.") == "" {
		return validNumericIPv4(host)
	}
	return true
}

func validNumericIPv4(host string) bool {
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return false
	}
	last := len(parts) - 1
	for _, part := range parts[:last] {
		if _, err := strconv.ParseUint(part, 0, 8); err != nil {
			return false
		}
	}
	remainingBits := 32 - 8*last
	_, err := strconv.ParseUint(parts[last], 0, remainingBits)
	return err == nil
}
