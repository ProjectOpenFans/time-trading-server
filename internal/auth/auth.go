package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"time-trading-server/internal/profile"
)

const SessionLifetime = 30 * 24 * time.Hour

var (
	ErrInvalidRequest     = errors.New("invalid authentication input")
	ErrEmailTaken         = errors.New("email already registered")
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrUnauthorized       = errors.New("invalid session")
)

type User struct {
	ID        int64     `json:"id"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
}

type Credentials struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type Registration struct {
	Credentials
	profile.Identity
}

type Session struct {
	User  User
	Token string `json:"-"`
}

func (c Credentials) validate() (string, error) {
	if len(c.Password) == 0 || len(c.Password) > 72 || !utf8.ValidString(c.Password) {
		return "", ErrInvalidRequest
	}
	email := strings.ToLower(strings.TrimSpace(c.Email))
	if len(email) == 0 || len(email) > 254 {
		return "", ErrInvalidRequest
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return "", ErrInvalidRequest
	}
	domain := email[strings.LastIndexByte(email, '@')+1:]
	if !strings.Contains(domain, ".") || strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") {
		return "", ErrInvalidRequest
	}
	return email, nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func GuestTokenHash(token string) string {
	if token == "" {
		return ""
	}
	return tokenHash(token)
}

func GuestHashesJSON(tokens []string) string {
	hashes := make([]string, len(tokens))
	for i, token := range tokens {
		hashes[i] = GuestTokenHash(token)
	}
	raw, _ := json.Marshal(hashes)
	return string(raw)
}
