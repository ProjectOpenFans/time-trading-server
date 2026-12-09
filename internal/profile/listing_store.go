package profile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

func commitListing(ctx context.Context, tx *sql.Tx, userID int64) (Listing, error) {
	l, err := readListing(ctx, tx, userID)
	if err != nil {
		return Listing{}, err
	}
	if err := tx.Commit(); err != nil {
		return Listing{}, err
	}
	return l, nil
}

func readListing(ctx context.Context, tx *sql.Tx, userID int64) (Listing, error) {
	var l Listing
	var firstListed, updated int64
	var attachments, preferences []byte
	err := tx.QueryRowContext(ctx, `
		SELECT bio, attachments, trading_preferences, expected_hourly_rate_cents, first_listed_at, updated_at
		FROM seller_listings WHERE user_id=?
	`, userID).Scan(&l.Bio, &attachments, &preferences, &l.ExpectedHourlyRateCents, &firstListed, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Listing{}, ErrListingRequired
	}
	if err != nil {
		return Listing{}, err
	}
	l.FirstListedAt = time.UnixMicro(firstListed).UTC()
	l.UpdatedAt = time.UnixMicro(updated).UTC()
	if err := json.Unmarshal(attachments, &l.Attachments); err != nil {
		return Listing{}, err
	}
	if err := json.Unmarshal(preferences, &l.TradingPreferences); err != nil {
		return Listing{}, err
	}
	l.Tags, err = readTags(ctx, tx, userID)
	return l, err
}

func applyListingChanges(ctx context.Context, tx *sql.Tx, userID int64, changes listingChanges, now time.Time) error {
	var bio, attachments string
	var rate int64
	err := tx.QueryRowContext(ctx, `
		UPDATE seller_listings SET trading_preferences=coalesce(?, trading_preferences), updated_at=max(updated_at, ?)
		WHERE user_id=? RETURNING bio, attachments, expected_hourly_rate_cents
	`, changes.preferences, now.UnixMicro(), userID).Scan(&bio, &attachments, &rate)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrListingRequired
	}
	if err != nil {
		return err
	}
	publicChanged := changes.bio != nil && *changes.bio != bio ||
		changes.attachments != nil && *changes.attachments != attachments ||
		changes.rate != nil && *changes.rate != rate
	if publicChanged {
		_, err := tx.ExecContext(ctx, `UPDATE seller_listings SET bio=coalesce(?, bio), attachments=coalesce(?, attachments),
			expected_hourly_rate_cents=coalesce(?, expected_hourly_rate_cents) WHERE user_id=?`, changes.bio, changes.attachments, changes.rate, userID)
		if err != nil {
			return err
		}
	}
	if changes.tags != nil {
		tags, err := readTags(ctx, tx, userID)
		if err != nil {
			return err
		}
		if !slices.Equal(tags, changes.tags) {
			if err := replaceTags(ctx, tx, userID, changes.tags); err != nil {
				return err
			}
			publicChanged = true
		}
	}
	if publicChanged {
		return touchPublicProfile(ctx, tx, userID, now)
	}
	return nil
}

func touchPublicProfile(ctx context.Context, tx *sql.Tx, userID int64, now time.Time) error {
	_, err := tx.ExecContext(ctx, "UPDATE profiles SET updated_at=max(updated_at, ?) WHERE user_id=?", now.UnixMicro(), userID)
	return err
}

func readTags(ctx context.Context, tx *sql.Tx, userID int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT tag FROM listing_tags WHERE user_id=? ORDER BY position", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tags := []string{}
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}
	return tags, rows.Err()
}

func replaceTags(ctx context.Context, tx *sql.Tx, userID int64, tags []string) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM listing_tags WHERE user_id=?", userID); err != nil {
		return err
	}
	for position, tag := range tags {
		if _, err := tx.ExecContext(ctx, "INSERT INTO listing_tags (user_id, position, tag) VALUES (?, ?, ?)", userID, position, tag); err != nil {
			return err
		}
	}
	return nil
}
