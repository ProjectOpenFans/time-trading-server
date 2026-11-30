package sqlite

import (
	"path/filepath"
	"testing"
)

func TestProfileHandleDatabaseConstraints(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "handles.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id, email, password_hash, created_at, updated_at)
		VALUES (1, 'a@example.com', 'hash', 0, 0), (2, 'b@example.com', 'hash', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO profiles (user_id, handle, nickname, city, gender, avatar, created_at, updated_at)
		VALUES (?, ?, '小明', '上海', 'male', 'https://example.com/a.png', 0, 0)`
	if _, err := db.ExecContext(ctx, insert, 1, "TOM7"); err != nil {
		t.Fatal(err)
	}
	for _, handle := range []any{nil, "TOM7", "abc", "007", "AB", "ABCDEFGHIJK", "A_B", "TOM\x00X", []byte("BOB")} {
		if _, err := db.ExecContext(ctx, insert, 2, handle); err == nil {
			t.Fatalf("database accepted handle %q", handle)
		}
	}
	if _, err := db.ExecContext(ctx, insert, 2, "BOB"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE profiles SET handle = 'TOM8' WHERE user_id = 1"); err == nil {
		t.Fatal("database accepted a change to an assigned handle")
	}
}
