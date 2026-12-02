package profile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
		SELECT bio, attachment_urls, trading_preferences, expected_hourly_rate_cents, first_listed_at, updated_at
		FROM seller_listings WHERE user_id=?
	`, userID).Scan(&l.Bio, &attachments, &preferences, &l.ExpectedHourlyRateCents, &firstListed, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Listing{}, ErrListingRequired
	}
	if err != nil {
		return Listing{}, err
	}
	l.FirstListedAt = time.Unix(firstListed, 0).UTC()
	l.UpdatedAt = time.Unix(updated, 0).UTC()
	if err := json.Unmarshal(attachments, &l.AttachmentURLs); err != nil {
		return Listing{}, err
	}
	if err := json.Unmarshal(preferences, &l.TradingPreferences); err != nil {
		return Listing{}, err
	}
	l.Tags, err = readTags(ctx, tx, userID)
	return l, err
}

func applyListingChanges(ctx context.Context, tx *sql.Tx, userID int64, changes listingChanges, now time.Time) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE seller_listings SET bio=coalesce(?, bio), attachment_urls=coalesce(?, attachment_urls),
			trading_preferences=coalesce(?, trading_preferences), expected_hourly_rate_cents=coalesce(?, expected_hourly_rate_cents),
			updated_at=?
		WHERE user_id=?
	`, changes.bio, changes.attachments, changes.preferences, changes.rate, now.Unix(), userID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return ErrListingRequired
	}
	if changes.tags != nil {
		return replaceTags(ctx, tx, userID, changes.tags)
	}
	return nil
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
