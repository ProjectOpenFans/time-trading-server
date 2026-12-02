package sqlite

import (
	"path/filepath"
	"testing"
)

func TestListingHourlyRateDatabaseLimit(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "rates.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `
		INSERT INTO users (id, email, password_hash, created_at, updated_at) VALUES (1, 'a@example.com', 'hash', 0, 0);
		INSERT INTO profiles (user_id, handle, nickname, city, gender, avatar, created_at, updated_at)
		VALUES (1, 'MING', '小明', '上海', 'male', 'https://example.com/a.png', 0, 0);
		INSERT INTO seller_listings (user_id, first_listed_at, updated_at, expected_hourly_rate_cents) VALUES (1, 0, 0, 20000);
		INSERT INTO listing_tags (user_id, position, tag) VALUES (1, 0, '音乐');
	`); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var rate int64
	var tag string
	if err := reopened.QueryRowContext(ctx, `
		SELECT expected_hourly_rate_cents, tag FROM seller_listings
		JOIN listing_tags USING (user_id) WHERE user_id = 1
	`).Scan(&rate, &tag); err != nil {
		t.Fatal(err)
	}
	if rate != 20000 {
		t.Fatalf("stored hourly rate = %d, want 20000", rate)
	}
	if tag != "音乐" {
		t.Fatalf("stored tag = %q, want 音乐", tag)
	}
	const update = "UPDATE seller_listings SET expected_hourly_rate_cents = ? WHERE user_id = 1"
	if _, err := reopened.ExecContext(ctx, update, 100_000_000); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ExecContext(ctx, update, 100_000_001); err == nil {
		t.Fatal("database accepted a rate above the maximum")
	}
	if _, err := reopened.ExecContext(ctx, update, nil); err == nil {
		t.Fatal("database accepted a missing rate")
	}
}
