package profile

import (
	"context"
	"database/sql"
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

func (s *Service) Upsert(ctx context.Context, userID int64, input Input) (Profile, bool, error) {
	input, err := input.normalize()
	if err != nil {
		return Profile{}, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Profile{}, false, err
	}
	defer tx.Rollback()

	now := s.now().Unix()
	var createdAt, updatedAt int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO profiles (user_id, handle, nickname, bio, city, gender, avatar, expected_hourly_rate_cents, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING RETURNING created_at, updated_at
	`, userID, input.Handle, input.Nickname, input.Bio, input.City, input.Gender, input.Avatar, input.ExpectedHourlyRateCents, now, now).Scan(&createdAt, &updatedAt)
	created := err == nil
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `
			UPDATE profiles SET nickname = ?, bio = ?, city = ?, gender = ?, avatar = ?, expected_hourly_rate_cents = ?, updated_at = ?
			WHERE user_id = ? AND handle = ? RETURNING created_at, updated_at
		`, input.Nickname, input.Bio, input.City, input.Gender, input.Avatar, input.ExpectedHourlyRateCents, s.now().Unix(), userID, input.Handle).Scan(&createdAt, &updatedAt)
	}
	if errors.Is(err, sql.ErrNoRows) {
		hasProfile, err := Exists(ctx, tx, userID)
		if err != nil {
			return Profile{}, false, err
		}
		if hasProfile {
			return Profile{}, false, ErrHandleImmutable
		}
		return Profile{}, false, ErrHandleTaken
	}
	if err != nil {
		return Profile{}, false, err
	}
	if err := replaceTags(ctx, tx, userID, input.Tags); err != nil {
		return Profile{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Profile{}, false, err
	}
	return Profile{UserID: userID, Input: input, CreatedAt: time.Unix(createdAt, 0).UTC(), UpdatedAt: time.Unix(updatedAt, 0).UTC()}, created, nil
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

func GetInTx(ctx context.Context, tx *sql.Tx, userID int64) (Profile, error) {
	var p Profile
	var createdAt, updatedAt int64
	err := tx.QueryRowContext(ctx, `
		SELECT user_id, handle, nickname, bio, city, gender, avatar, expected_hourly_rate_cents, created_at, updated_at
		FROM profiles WHERE user_id = ?
	`, userID).Scan(&p.UserID, &p.Handle, &p.Nickname, &p.Bio, &p.City, &p.Gender, &p.Avatar, &p.ExpectedHourlyRateCents, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	p.CreatedAt = time.Unix(createdAt, 0).UTC()
	p.UpdatedAt = time.Unix(updatedAt, 0).UTC()

	rows, err := tx.QueryContext(ctx, "SELECT tag FROM profile_tags WHERE user_id = ? ORDER BY position", userID)
	if err != nil {
		return Profile{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return Profile{}, err
		}
		p.Tags = append(p.Tags, tag)
	}
	if err := rows.Err(); err != nil {
		return Profile{}, err
	}
	return p, nil
}

func replaceTags(ctx context.Context, tx *sql.Tx, userID int64, tags []string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM profile_tags WHERE user_id = ?", userID); err != nil {
		return err
	}
	for position, tag := range tags {
		if _, err := tx.ExecContext(ctx, "INSERT INTO profile_tags (user_id, position, tag) VALUES (?, ?, ?)", userID, position, tag); err != nil {
			return err
		}
	}
	return nil
}

func UpdateTags(ctx context.Context, tx *sql.Tx, userID int64, tags []string, now time.Time) error {
	tags, err := NormalizeTags(tags)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, "UPDATE profiles SET updated_at=? WHERE user_id=?", now.Unix(), userID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return replaceTags(ctx, tx, userID, tags)
}
