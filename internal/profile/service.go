package profile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type Service struct {
	db  *sql.DB
	now func() time.Time
}

func NewService(db *sql.DB) *Service {
	return &Service{db: db, now: time.Now}
}

func Exists(ctx context.Context, tx *sql.Tx, userID int64) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM profiles WHERE user_id = ?)", userID).Scan(&exists)
	return exists, err
}

func (s *Service) HandleAvailable(ctx context.Context, handle string) (bool, error) {
	handle, err := normalizeHandle(handle)
	if err != nil {
		return false, err
	}
	var available bool
	err = s.db.QueryRowContext(ctx, "SELECT NOT EXISTS (SELECT 1 FROM profiles WHERE handle = ?)", handle).Scan(&available)
	return available, err
}

func CreateInTx(ctx context.Context, tx *sql.Tx, userID int64, input Identity, now time.Time) error {
	input, err := input.normalize()
	if err != nil {
		return err
	}
	at := now.Unix()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO profiles (user_id, handle, nickname, city, gender, avatar, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(handle) DO NOTHING
	`, userID, input.Handle, input.Nickname, input.City, input.Gender, input.Avatar, at, now.UnixMicro())
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrHandleTaken
	}
	return nil
}

func (s *Service) Update(ctx context.Context, userID int64, input Identity) (Profile, error) {
	input, err := input.normalize()
	if err != nil {
		return Profile{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Profile{}, err
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		UPDATE profiles SET nickname = ?, city = ?, gender = ?, avatar = ?, updated_at = max(updated_at, ?)
		WHERE user_id = ? AND handle = ?
	`, input.Nickname, input.City, input.Gender, input.Avatar, s.now().UnixMicro(), userID, input.Handle)
	if err != nil {
		return Profile{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Profile{}, err
	}
	if count == 0 {
		hasProfile, err := Exists(ctx, tx, userID)
		if err != nil {
			return Profile{}, err
		}
		if hasProfile {
			return Profile{}, ErrHandleImmutable
		}
		return Profile{}, ErrNotFound
	}
	p, err := GetInTx(ctx, tx, userID)
	if err != nil {
		return Profile{}, err
	}
	if err := tx.Commit(); err != nil {
		return Profile{}, err
	}
	return p, nil
}

func (s *Service) GetByUserID(ctx context.Context, userID int64) (Profile, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Profile{}, err
	}
	defer tx.Rollback()

	p, err := GetInTx(ctx, tx, userID)
	if err != nil {
		return Profile{}, err
	}
	if err := tx.Commit(); err != nil {
		return Profile{}, err
	}
	return p, nil
}

const publicProfileColumns = `p.user_id, p.handle, p.nickname, p.city, p.gender, p.avatar,
	l.user_id IS NOT NULL, coalesce(l.bio, ''), coalesce(l.attachment_urls, '[]'), l.expected_hourly_rate_cents, p.created_at, p.updated_at`

const publicProfileFrom = ` FROM profiles p LEFT JOIN seller_listings l ON l.user_id = p.user_id`

const listedProfilesFrom = ` FROM seller_listings l JOIN profiles p ON p.user_id = l.user_id`

func scanPublicProfile(row interface{ Scan(...any) error }) (Profile, error) {
	var p Profile
	var createdAt, updatedAt int64
	var urls []byte
	if err := row.Scan(&p.UserID, &p.Handle, &p.Nickname, &p.City, &p.Gender, &p.Avatar,
		&p.HasListed, &p.Bio, &urls, &p.ExpectedHourlyRateCents, &createdAt, &updatedAt); err != nil {
		return Profile{}, err
	}
	if err := json.Unmarshal(urls, &p.AttachmentURLs); err != nil {
		return Profile{}, err
	}
	p.CreatedAt = time.Unix(createdAt, 0).UTC()
	p.UpdatedAt = time.UnixMicro(updatedAt).UTC()
	p.Tags = []string{}
	return p, nil
}

func GetInTx(ctx context.Context, tx *sql.Tx, userID int64) (Profile, error) {
	p, err := scanPublicProfile(tx.QueryRowContext(ctx, "SELECT "+publicProfileColumns+publicProfileFrom+" WHERE p.user_id = ?", userID))
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	if p.HasListed {
		p.Tags, err = readTags(ctx, tx, userID)
	}
	return p, err
}
