// Package db opens the SQLite database of Kartenn and keeps its schema up to
// date with embedded, versioned migrations.
//
// SQL outside the migrations stays portable to PostgreSQL, which may come
// later with its own migrations folder: queries use numbered placeholders
// ($1, $2...), which the SQLite driver binds by position as pgx does.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"

	_ "modernc.org/sqlite" // database/sql driver "sqlite", pure Go
)

// connParams apply to every connection of the pool.
var connParams = url.Values{
	"_pragma": {
		"journal_mode(WAL)",
		"foreign_keys(1)",
		"busy_timeout(5000)",
		// Safe with WAL: a power loss may lose the last commits, never corrupt.
		"synchronous(NORMAL)",
	},
	// Take the write lock at BEGIN, so a transaction never fails with
	// SQLITE_BUSY when it upgrades from reading to writing.
	"_txlock": {"immediate"},
	// Times are written in UTC, as YYYY-MM-DD HH:MM:SS.SSS+00:00.
	"_time_format": {"sqlite"},
	"_timezone":    {"UTC"},
	// TIMESTAMP columns scan into time.Time.
	"_texttotime": {"true"},
}

// Open opens the SQLite database file at path, creating it if needed, and
// checks that WAL and foreign keys are on.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	if path == "" || strings.ContainsAny(path, "?#%") {
		return nil, fmt.Errorf("invalid database path %q", path)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+connParams.Encode())
	if err != nil {
		return nil, err
	}
	if err := check(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return db, nil
}

func check(ctx context.Context, db *sql.DB) error {
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return err
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("journal mode is %q, want wal", mode)
	}
	var fk bool
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil {
		return err
	}
	if !fk {
		return errors.New("foreign keys are off")
	}
	return nil
}
