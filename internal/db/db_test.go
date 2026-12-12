package db

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func openTest(t *testing.T) *sql.DB {
	t.Helper()
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "kartenn.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestOpenSetsWALAndForeignKeys(t *testing.T) {
	db := openTest(t)
	// Check several connections of the pool, not only the first one.
	db.SetMaxOpenConns(3)
	conns := make([]*sql.Conn, 3)
	for i := range conns {
		c, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		conns[i] = c
	}
	for i, c := range conns {
		var mode string
		var fk, timeout int
		if err := c.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&mode); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&fk); err != nil {
			t.Fatal(err)
		}
		if err := c.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&timeout); err != nil {
			t.Fatal(err)
		}
		if mode != "wal" || fk != 1 || timeout != 5000 {
			t.Errorf("connection %d: journal_mode=%s foreign_keys=%d busy_timeout=%d", i, mode, fk, timeout)
		}
	}
}

func TestOpenRejectsInvalidPaths(t *testing.T) {
	for _, path := range []string{"", "a?b.db", "a#b.db", "a%20b.db"} {
		if _, err := Open(t.Context(), path); err == nil {
			t.Errorf("Open(%q): want an error", path)
		}
	}
	if _, err := Open(t.Context(), filepath.Join(t.TempDir(), "missing", "kartenn.db")); err == nil {
		t.Error("Open in a missing folder: want an error")
	}
}

// TestNumberedPlaceholders checks that $N binds the Nth argument, in any
// order and more than once, as with PostgreSQL.
func TestNumberedPlaceholders(t *testing.T) {
	var a, b, again string
	if err := openTest(t).QueryRowContext(t.Context(), "SELECT $2, $1, $2", "one", "two").Scan(&a, &b, &again); err != nil {
		t.Fatal(err)
	}
	if a != "two" || b != "one" || again != "two" {
		t.Errorf("got %q %q %q, want two one two", a, b, again)
	}
}

func TestMigrateCreatesTheSchemaOnce(t *testing.T) {
	db := openTest(t)
	for range 2 {
		if err := Migrate(t.Context(), db); err != nil {
			t.Fatalf("Migrate: %v", err)
		}
	}

	var versions []int
	rows, err := db.QueryContext(t.Context(), "SELECT version FROM schema_migrations ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, v)
	}
	if !slices.Equal(versions, []int{1, 2, 3, 4, 5}) {
		t.Fatalf("applied versions = %v, want [1 2 3 4 5]", versions)
	}

	for _, table := range []string{"users", "sessions", "wallets", "wallet_members", "wallet_invites", "cards", "transactions", "attachments"} {
		var n int
		if err := db.QueryRowContext(t.Context(),
			"SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = $1", table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("table %s is missing", table)
		}
	}
}

func TestUsersAndSessions(t *testing.T) {
	ctx := t.Context()
	db := openTest(t)
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	res, err := db.ExecContext(ctx,
		"INSERT INTO users (email, name, oidc_issuer, oidc_sub) VALUES ($1, $2, $3, $4)",
		"ada@example.org", "Ada", "https://auth.example.org", "ada")
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := res.LastInsertId()

	if _, err := db.ExecContext(ctx,
		"INSERT INTO users (name, oidc_issuer, oidc_sub) VALUES ($1, $2, $3)",
		"Ada again", "https://auth.example.org", "ada"); err == nil {
		t.Error("same OIDC subject twice: want a unique constraint error")
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO users (name, oidc_issuer) VALUES ($1, $2)", "Half", "https://auth.example.org"); err == nil {
		t.Error("issuer without subject: want a check constraint error")
	}

	expires := time.Date(2027, 1, 2, 3, 4, 5, 0, time.FixedZone("CET", 3600))
	if _, err := db.ExecContext(ctx,
		"INSERT INTO sessions (id_hash, user_id, expires_at) VALUES ($1, $2, $3)",
		[]byte{1, 2, 3}, userID, expires); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO sessions (id_hash, user_id, expires_at) VALUES ($1, $2, $3)",
		[]byte{4}, userID+100, expires); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Errorf("session of a missing user: err = %v, want a foreign key error", err)
	}

	var gotExpires, created time.Time
	var isAdmin bool
	if err := db.QueryRowContext(ctx,
		"SELECT s.expires_at, u.created_at, u.is_admin FROM sessions s JOIN users u ON u.id = s.user_id").
		Scan(&gotExpires, &created, &isAdmin); err != nil {
		t.Fatal(err)
	}
	if !gotExpires.Equal(expires) || gotExpires.Location() != time.UTC {
		t.Errorf("expires_at = %v, want %v in UTC", gotExpires, expires)
	}
	if time.Since(created) > time.Minute || isAdmin {
		t.Errorf("defaults: created_at = %v, is_admin = %v", created, isAdmin)
	}

	if _, err := db.ExecContext(ctx, "DELETE FROM users WHERE id = $1", userID); err != nil {
		t.Fatal(err)
	}
	var sessions int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sessions").Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 {
		t.Errorf("sessions left after deleting their user: %d", sessions)
	}
}

// TestWalletsMigrationGivesExistingUsersAPersonalWallet migrates a
// database of version 1 that already has users.
func TestWalletsMigrationGivesExistingUsersAPersonalWallet(t *testing.T) {
	ctx := t.Context()
	db := openTest(t)
	first, err := fs.ReadFile(sqliteMigrations, "migrations/sqlite/0001_users_sessions.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db, fstest.MapFS{"0001_users_sessions.sql": {Data: first}}); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"ada", "bob"} {
		if _, err := db.ExecContext(ctx,
			"INSERT INTO users (name, oidc_issuer, oidc_sub) VALUES ($1, $2, $3)", sub, "https://auth.example.org", sub); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var wallets, owners int
	if err := db.QueryRowContext(ctx, `SELECT count(DISTINCT w.id), count(*)
FROM wallets w JOIN wallet_members m ON m.wallet_id = w.id AND m.user_id = w.created_by AND m.role = 'owner'
WHERE w.personal`).Scan(&wallets, &owners); err != nil {
		t.Fatal(err)
	}
	if wallets != 2 || owners != 2 {
		t.Errorf("personal wallets = %d with %d owners, want one per user", wallets, owners)
	}
}

func TestMigrateRollsBackAFailedMigration(t *testing.T) {
	db := openTest(t)
	fsys := fstest.MapFS{
		"0001_good.sql": {Data: []byte("CREATE TABLE a (id INTEGER PRIMARY KEY);")},
		"0002_bad.sql":  {Data: []byte("CREATE TABLE b (id INTEGER PRIMARY KEY); INSERT INTO missing VALUES (1);")},
	}
	if err := migrate(t.Context(), db, fsys); err == nil || !strings.Contains(err.Error(), "0002_bad.sql") {
		t.Fatalf("err = %v, want the failing migration named", err)
	}
	var n int
	if err := db.QueryRowContext(t.Context(),
		"SELECT count(*) FROM sqlite_schema WHERE name IN ('a', 'b')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("%d tables of a and b, want only a: the failed migration must roll back", n)
	}
}

func TestMigrateRejectsInvalidSets(t *testing.T) {
	tests := map[string]fstest.MapFS{
		"bad name":          {"1_init.sql": {Data: []byte("SELECT 1;")}},
		"duplicate version": {"0001_a.sql": {Data: []byte("SELECT 1;")}, "0001_b.sql": {Data: []byte("SELECT 1;")}},
	}
	for name, fsys := range tests {
		t.Run(name, func(t *testing.T) {
			if err := migrate(t.Context(), openTest(t), fsys); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestMigrateRefusesADowngrade(t *testing.T) {
	db := openTest(t)
	newer := fstest.MapFS{
		"0001_a.sql": {Data: []byte("CREATE TABLE a (id INTEGER);")},
		"0002_b.sql": {Data: []byte("CREATE TABLE b (id INTEGER);")},
	}
	if err := migrate(context.Background(), db, newer); err != nil {
		t.Fatal(err)
	}
	delete(newer, "0002_b.sql")
	if err := migrate(context.Background(), db, newer); err == nil {
		t.Fatal("database newer than the binary: want an error")
	}
}
