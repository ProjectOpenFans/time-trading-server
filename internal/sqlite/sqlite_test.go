package sqlite

import (
	"path/filepath"
	"testing"
)

func TestOpenConfiguresEachConnection(t *testing.T) {
	ctx := t.Context()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for i := range 2 {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()

		var foreignKeys, busyTimeout int
		var journalMode string
		row := conn.QueryRowContext(ctx, `
			SELECT foreign_keys, timeout, journal_mode
			FROM pragma_foreign_keys, pragma_busy_timeout, pragma_journal_mode
		`)
		if err := row.Scan(&foreignKeys, &busyTimeout, &journalMode); err != nil {
			t.Fatal(err)
		}
		if foreignKeys != 1 || busyTimeout != 5000 || journalMode != "wal" {
			t.Fatalf("connection %d: foreign_keys=%d busy_timeout=%d journal_mode=%s", i+1, foreignKeys, busyTimeout, journalMode)
		}
	}
}

func TestOpenPreservesDataAcrossRestart(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "data", "time trading #1.db")
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "CREATE TABLE notes (body TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO notes (body) VALUES (?)", "before restart"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var body string
	if err := reopened.QueryRowContext(ctx, "SELECT body FROM notes").Scan(&body); err != nil {
		t.Fatal(err)
	}
	if body != "before restart" {
		t.Fatalf("unexpected stored value %q", body)
	}
}
