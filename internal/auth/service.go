package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"time-trading-server/internal/profile"
)

const dummyPasswordHash = "$2y$10$bo5fB9QPZ9egYtwpYHHQdO4nb1GlO4j3e3oGfR/u.1MqvdZ9r1fia"

type Service struct {
	db  *sql.DB
	now func() time.Time
}

func NewService(db *sql.DB) *Service {
	return &Service{db: db, now: time.Now}
}

func (s *Service) Register(ctx context.Context, input Registration) (Session, error) {
	return s.RegisterWithClaim(ctx, input, nil)
}

type GuestClaim func(context.Context, *sql.Tx, int64) error

func (s *Service) RegisterWithClaim(ctx context.Context, input Registration, claim GuestClaim) (Session, error) {
	email, err := input.Credentials.validate()
	if err != nil {
		return Session{}, err
	}
	if utf8.RuneCountInString(input.Password) < 8 || strings.TrimSpace(input.Password) == "" {
		return Session{}, ErrInvalidRequest
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		return Session{}, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, err
	}
	defer tx.Rollback()
	now := s.now().UTC().Truncate(time.Second)
	user := User{Email: email, CreatedAt: now}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO users (email, password_hash, created_at, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(email) DO NOTHING RETURNING id
	`, email, string(hash), now.Unix(), now.Unix()).Scan(&user.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrEmailTaken
	}
	if err != nil {
		return Session{}, err
	}
	if err := profile.CreateInTx(ctx, tx, user.ID, profile.Input{Identity: input.Identity}, now); err != nil {
		return Session{}, err
	}
	return commitSession(ctx, tx, user, string(hash), now.Unix(), claim)
}

func (s *Service) Login(ctx context.Context, credentials Credentials) (Session, error) {
	return s.LoginWithClaim(ctx, credentials, nil)
}

func (s *Service) LoginWithClaim(ctx context.Context, credentials Credentials, claim GuestClaim) (Session, error) {
	email, err := credentials.validate()
	if err != nil {
		return Session{}, err
	}
	var user User
	var hash string
	var createdAt int64
	err = s.db.QueryRowContext(ctx, `
		SELECT id, email, password_hash, created_at FROM users WHERE email = ?
	`, email).Scan(&user.ID, &user.Email, &hash, &createdAt)
	missing := errors.Is(err, sql.ErrNoRows)
	if err != nil && !missing {
		return Session{}, err
	}
	if missing {
		hash = dummyPasswordHash
	}
	err = bcrypt.CompareHashAndPassword([]byte(hash), []byte(credentials.Password))
	if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
		return Session{}, ErrInvalidCredentials
	}
	if err != nil {
		return Session{}, err
	}
	if missing {
		return Session{}, ErrInvalidCredentials
	}

	user.CreatedAt = time.Unix(createdAt, 0).UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Session{}, err
	}
	defer tx.Rollback()
	return commitSession(ctx, tx, user, hash, s.now().Unix(), claim)
}

func commitSession(ctx context.Context, tx *sql.Tx, user User, hash string, now int64, claim GuestClaim) (Session, error) {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return Session{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", now); err != nil {
		return Session{}, err
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO sessions (token_hash, user_id, expires_at, created_at)
		SELECT ?, id, ?, ? FROM users WHERE id = ? AND password_hash = ?
	`, tokenHash(token), now+int64(SessionLifetime/time.Second), now, user.ID, hash)
	if err != nil {
		return Session{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Session{}, err
	}
	if count == 0 {
		return Session{}, ErrInvalidCredentials
	}
	if claim != nil {
		if err := claim(ctx, tx, user.ID); err != nil {
			return Session{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Session{}, err
	}
	return Session{User: user, Token: token}, nil
}

func (s *Service) Authenticate(ctx context.Context, token string) (User, error) {
	if token == "" {
		return User{}, ErrUnauthorized
	}
	var user User
	var createdAt int64
	err := s.db.QueryRowContext(ctx, `
		SELECT u.id, u.email, u.created_at FROM sessions AS s
		JOIN users AS u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?
	`, tokenHash(token), s.now().Unix()).Scan(&user.ID, &user.Email, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrUnauthorized
	}
	if err != nil {
		return User{}, err
	}
	user.CreatedAt = time.Unix(createdAt, 0).UTC()
	return user, nil
}

func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash(token))
	return err
}
