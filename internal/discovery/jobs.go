package discovery

import (
	"context"
	"database/sql"
	"encoding/json"
)

type Valuation struct {
	SuggestedHourlyRateCents int64    `json:"suggested_hourly_rate_cents"`
	TagSuggestions           []string `json:"tag_suggestions,omitempty"`
	Explanation              string   `json:"explanation"`
}

func QueueValuation(ctx context.Context, tx *sql.Tx, sellerID int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE seller_listings SET valuation_revision = valuation_revision + 1 WHERE user_id=?`, sellerID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO discovery_jobs(kind,seller_id,seller_revision,valuation_city,valuation_tags)
		SELECT 'valuation', user_id, valuation_revision, (SELECT city FROM profiles WHERE user_id=l.user_id),
		    (SELECT json_group_array(tag ORDER BY position) FROM listing_tags WHERE user_id=l.user_id)
		FROM seller_listings l WHERE user_id=?`, sellerID)
	return err
}

func QueueCard(ctx context.Context, tx *sql.Tx, sellerID int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO discovery_jobs(kind,seller_id,seller_revision)
		SELECT 'card', user_id, card_revision FROM seller_listings WHERE user_id=?`, sellerID)
	return err
}

const queueFitSQL = `INSERT OR IGNORE INTO discovery_jobs(kind,seller_id,seller_revision,viewer_id,viewer_revision)
	SELECT 'fit', f.seller_id, s.card_revision, f.viewer_id, v.card_revision
	FROM discovery_fits f JOIN seller_listings s ON s.user_id=f.seller_id JOIN seller_listings v ON v.user_id=f.viewer_id
	WHERE (f.seller_revision<>s.card_revision OR f.viewer_revision<>v.card_revision) AND `

func CardChanged(ctx context.Context, tx *sql.Tx, sellerID int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE seller_listings SET card_revision=card_revision+1 WHERE user_id=?`, sellerID); err != nil {
		return err
	}
	if err := QueueCard(ctx, tx, sellerID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, queueFitSQL+`(f.viewer_id=? OR f.seller_id=?)`, sellerID, sellerID)
	return err
}

func RequestFits(ctx context.Context, tx *sql.Tx, viewerID int64, ids []int64) error {
	if viewerID == 0 || len(ids) == 0 {
		return nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO discovery_fits(viewer_id,seller_id)
		SELECT v.user_id,s.user_id FROM seller_listings v JOIN json_each(?) candidates
		JOIN seller_listings s ON s.user_id=candidates.value
		WHERE v.user_id=? AND s.user_id<>v.user_id ON CONFLICT DO NOTHING`, string(raw), viewerID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, queueFitSQL+`f.viewer_id=? AND f.seller_id IN (SELECT value FROM json_each(?))`, viewerID, string(raw))
	return err
}
