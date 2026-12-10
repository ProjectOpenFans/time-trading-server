package profile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"time-trading-server/internal/discovery"
	"time-trading-server/internal/files"
)

type Service struct {
	db            *sql.DB
	now           func() time.Time
	dailyRotation bool
}

func NewService(db *sql.DB) *Service {
	return &Service{db: db, now: time.Now}
}

func (s *Service) SetDailyRotation(enabled bool) { s.dailyRotation = enabled }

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
	if input.AvatarFileID != nil {
		return ErrInvalidRequest
	}
	at := now.Unix()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO profiles (user_id, handle, nickname, city, gender, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(handle) DO NOTHING
	`, userID, input.Handle, input.Nickname, input.City, input.Gender, at, now.UnixMicro())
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Profile{}, err
	}
	defer tx.Rollback()
	p, err := UpdateIdentityInTx(ctx, tx, userID, input, s.now())
	if err != nil {
		return Profile{}, err
	}
	if err := tx.Commit(); err != nil {
		return Profile{}, err
	}
	return p, nil
}

func ValidateIdentity(ctx context.Context, tx *sql.Tx, userID int64, input Identity) (Identity, error) {
	input, err := input.normalize()
	if err != nil {
		return Identity{}, err
	}
	if input.AvatarFileID != nil {
		if _, err := files.Resolve(ctx, tx, files.Binding{UserID: userID, Purpose: files.Avatar}, []string{*input.AvatarFileID}); err != nil {
			if errors.Is(err, files.ErrInvalid) {
				return Identity{}, ErrInvalidRequest
			}
			return Identity{}, err
		}
	}
	return input, nil
}

func writeIdentity(ctx context.Context, tx *sql.Tx, userID int64, input Identity, now time.Time) error {
	input, err := ValidateIdentity(ctx, tx, userID, input)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE profiles SET nickname = ?, city = ?, gender = ?, avatar_file_id = ?, updated_at = max(updated_at, ?)
		WHERE user_id = ? AND handle = ?
	`, input.Nickname, input.City, input.Gender, input.AvatarFileID, now.UnixMicro(), userID, input.Handle)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		hasProfile, err := Exists(ctx, tx, userID)
		if err != nil {
			return err
		}
		if hasProfile {
			return ErrHandleImmutable
		}
		return ErrNotFound
	}
	return nil
}

func UpdateIdentityInTx(ctx context.Context, tx *sql.Tx, userID int64, input Identity, now time.Time) (Profile, error) {
	if err := writeIdentity(ctx, tx, userID, input, now); err != nil {
		return Profile{}, err
	}
	p, err := GetInTx(ctx, tx, userID)
	if err != nil {
		return Profile{}, err
	}
	if p.HasListed {
		if err := discovery.QueueValuation(ctx, tx, userID); err != nil {
			return Profile{}, err
		}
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

const publicProfileColumns = `p.user_id, p.handle, p.nickname, p.city, p.gender, p.avatar_file_id, p.avatar,
	l.user_id IS NOT NULL, coalesce(l.bio, ''), coalesce(l.attachments, '[]'), l.expected_hourly_rate_cents, p.created_at, p.updated_at`

const publicProfileFrom = ` FROM profiles p LEFT JOIN seller_listings l ON l.user_id = p.user_id`

const listedProfilesFrom = ` FROM seller_listings l JOIN profiles p ON p.user_id = l.user_id`

func scanPublicProfile(row interface{ Scan(...any) error }) (Profile, error) {
	var p Profile
	var createdAt, updatedAt int64
	var attachments []byte
	if err := row.Scan(&p.UserID, &p.Handle, &p.Nickname, &p.City, &p.Gender, &p.AvatarFileID, &p.Avatar,
		&p.HasListed, &p.Bio, &attachments, &p.ExpectedHourlyRateCents, &createdAt, &updatedAt); err != nil {
		return Profile{}, err
	}
	if err := json.Unmarshal(attachments, &p.Attachments); err != nil {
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
