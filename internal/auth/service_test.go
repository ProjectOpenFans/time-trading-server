package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"time-trading-server/internal/profile"
	"time-trading-server/internal/sqlite"
)

func testRegistration(credentials Credentials, handle string) Registration {
	return Registration{
		Credentials: credentials,
		Identity: profile.Identity{
			Handle: handle, Nickname: "小明", Avatar: "https://example.com/avatar.png", Gender: "male", City: "上海",
		},
	}
}

func newTestService(t *testing.T) *Service {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewService(db)
}

func TestEmailValidation(t *testing.T) {
	password := "a test passphrase"
	for _, email := range []string{"", "user", "User <a@example.com>", "a@localhost", "a@.example.com", "a@example.com.", strings.Repeat("a", 244) + "@example.com"} {
		_, err := (Credentials{Email: email, Password: password}).validate()
		if !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("email %q: got %v", email, err)
		}
	}
}

func TestPasswordLimits(t *testing.T) {
	s := newTestService(t)
	for i, tc := range []struct {
		name, password string
		valid          bool
	}{
		{"7 code points", strings.Repeat("中", 7), false},
		{"8 code points", strings.Repeat("中", 8), true},
		{"72 bytes", strings.Repeat("中", 24), true},
		{"73 bytes", strings.Repeat("中", 24) + "x", false},
		{"whitespace", strings.Repeat("　", 15), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := Credentials{Email: fmt.Sprintf("u%d@example.com", i), Password: tc.password}
			_, err := s.Register(t.Context(), testRegistration(input, fmt.Sprintf("USER%d", i)))
			if tc.valid {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("registration error = %v", err)
			}
		})
	}
}

func TestStoredCredentials(t *testing.T) {
	s := newTestService(t)
	input := Credentials{Email: "  UsEr@Example.COM ", Password: "  test passphrase  "}
	session, err := s.Register(t.Context(), testRegistration(input, "MING"))
	if err != nil {
		t.Fatal(err)
	}
	if session.User.Email != "user@example.com" {
		t.Fatalf("email = %q", session.User.Email)
	}
	var passwordHash, storedToken string
	err = s.db.QueryRow(`
		SELECT password_hash, token_hash FROM users JOIN sessions ON sessions.user_id = users.id
		WHERE users.id = ?
	`, session.User.ID).Scan(&passwordHash, &storedToken)
	if err != nil {
		t.Fatal(err)
	}
	cost, err := bcrypt.Cost([]byte(passwordHash))
	if err != nil || cost != bcrypt.DefaultCost {
		t.Fatalf("password hash cost = %d, error = %v", cost, err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(input.Password)); err != nil {
		t.Fatal(err)
	}
	secret, err := base64.RawURLEncoding.DecodeString(session.Token)
	if err != nil || len(secret) != 32 {
		t.Fatalf("token length = %d, error = %v", len(secret), err)
	}
	if storedToken != fmt.Sprintf("%x", sha256.Sum256([]byte(session.Token))) {
		t.Fatal("stored token digest differs")
	}
	input.Password = strings.TrimSpace(input.Password)
	if _, err := s.Login(t.Context(), input); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("trimmed password: %v", err)
	}
}

func TestSessionLifetime(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	start := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	now := start
	s.now = func() time.Time { return now }
	input := Credentials{Email: "user@example.com", Password: "a test passphrase"}
	first, err := s.Register(ctx, testRegistration(input, "MING"))
	if err != nil {
		t.Fatal(err)
	}
	now = start.Add(time.Hour)
	second, err := s.Login(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if second.Token == first.Token || second.User != first.User {
		t.Fatal("expected distinct sessions for the same user")
	}
	now = start.Add(30 * 24 * time.Hour).Add(-time.Second)
	if _, err := s.Authenticate(ctx, first.Token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if _, err := s.Authenticate(ctx, first.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("at expiry: %v", err)
	}
	var count int
	if err := s.db.QueryRow("SELECT count(*) FROM sessions").Scan(&count); err != nil || count != 2 {
		t.Fatalf("after authentication: count = %d, error = %v", count, err)
	}
	third, err := s.Login(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("SELECT count(*) FROM sessions").Scan(&count); err != nil || count != 2 {
		t.Fatalf("after issuance: count = %d, error = %v", count, err)
	}
	if err := s.Logout(ctx, second.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, second.Token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked session: %v", err)
	}
	if _, err := s.Authenticate(ctx, third.Token); err != nil {
		t.Fatal(err)
	}
}
