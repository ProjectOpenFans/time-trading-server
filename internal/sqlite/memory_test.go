package sqlite

import (
	"database/sql"
	"testing"
)

func TestMemoryDatabaseSurvivesPoolRecyclingAndStartsFresh(t *testing.T) {
	ctx := t.Context()
	for range 2 {
		err := WithMemory(ctx, func(db *sql.DB) error {
			db.SetMaxIdleConns(0)
			var file string
			var foreignKeys int
			if err := db.QueryRowContext(ctx, `
				SELECT file, foreign_keys FROM pragma_database_list, pragma_foreign_keys WHERE name = 'main'
			`).Scan(&file, &foreignKeys); err != nil {
				return err
			}
			if file != "" || foreignKeys != 1 {
				t.Fatalf("in-memory database: file=%q foreign_keys=%d", file, foreignKeys)
			}
			if _, err := db.ExecContext(ctx, "CREATE TABLE marker(id INTEGER)"); err != nil {
				return err
			}
			_, err := db.ExecContext(ctx, "INSERT INTO marker VALUES (1)")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
