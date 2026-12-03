package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
)

func WithWrite(ctx context.Context, db *sql.DB, apply func(*sql.Conn) error) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		discardConn(conn)
		return err
	}
	cleanup := context.WithoutCancel(ctx)
	committed := false
	defer func() {
		if !committed {
			if _, err := conn.ExecContext(cleanup, "ROLLBACK"); err != nil {
				discardConn(conn)
			}
		}
	}()
	if err := apply(conn); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := conn.ExecContext(cleanup, "COMMIT"); err != nil {
		return err
	}
	committed = true
	return nil
}

func discardConn(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}
