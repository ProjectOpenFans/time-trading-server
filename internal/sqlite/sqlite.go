package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

const connectionOptions = "_busy_timeout=5000&_foreign_keys=on"

func Open(ctx context.Context, path string) (*sql.DB, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}

	dsn := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(absPath),
		RawQuery: connectionOptions,
	}
	return open(ctx, dsn.String())
}

func WithMemory(ctx context.Context, use func(*sql.DB) error) error {
	dsn := "file:test-" + rand.Text() + "?mode=memory&cache=shared&" + connectionOptions
	db, err := open(ctx, dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	lifetime, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("hold in-memory database open: %w", err)
	}
	defer lifetime.Close()
	return use(db)
}

func open(ctx context.Context, dsn string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize database: %w", err)
	}
	return db, nil
}
