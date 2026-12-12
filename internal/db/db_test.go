package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Aohzan/kartenn/internal/naming"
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
	if !slices.Equal(versions, []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14}) {
		t.Fatalf("applied versions = %v, want [1 2 3 4 5 6 7 8 9 10 11 12 13]", versions)
	}

	for _, table := range []string{"users", "sessions", "wallets", "wallet_members", "wallet_invites", "cards", "transactions", "attachments", "brands", "providers", "offers", "push_vapid", "push_subs", "notify_prefs", "notifications", "notify_runs"} {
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

// migrateUpTo applies the embedded migrations up to the version, included.
func migrateUpTo(t *testing.T, db *sql.DB, version int) {
	t.Helper()
	sub, err := fs.Sub(sqliteMigrations, "migrations/sqlite")
	if err != nil {
		t.Fatal(err)
	}
	all, err := readMigrations(sub)
	if err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{}
	for _, m := range all {
		if m.version <= version {
			fsys[m.name] = &fstest.MapFile{Data: []byte(m.sql)}
		}
	}
	if err := migrate(t.Context(), db, fsys); err != nil {
		t.Fatal(err)
	}
}

func TestBrandsMigrationLinksTheCards(t *testing.T) {
	ctx := t.Context()
	db := openTest(t)
	migrateUpTo(t, db, 5)
	var user, walletID int64
	if err := db.QueryRowContext(ctx, "INSERT INTO users (name, oidc_issuer, oidc_sub) VALUES ('Ada', 'https://auth.example.org', 'ada') RETURNING id").
		Scan(&user); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "INSERT INTO wallets (name, personal, created_by) VALUES ('', TRUE, $1) RETURNING id", user).
		Scan(&walletID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ brand, format string }{
		{"Ikea", "none"}, {"Fnac", "ean13"}, {"IKEA", "code128"}, {"ikea", "none"},
		{"École", "none"}, {"E\u0301COLE", "none"}, {"Leroy Merlin", "none"}, {"leroy  merlin", "ean13"},
	} {
		if _, err := db.ExecContext(ctx, "INSERT INTO cards (wallet_id, kind, brand, barcode_format, created_by) VALUES ($1, 'loyalty', $2, $3, $4)",
			walletID, c.brand, c.format, user); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT b.name, b.barcode_format, b.color, count(c.id), coalesce(b.created_by, 0), b.implicit
FROM brands b LEFT JOIN cards c ON c.brand_id = b.id GROUP BY b.id ORDER BY b.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var (
			name, format, color string
			cards               int
			by                  int64
			implicit            bool
		)
		if err := rows.Scan(&name, &format, &color, &cards, &by, &implicit); err != nil {
			t.Fatal(err)
		}
		// The color the cards had before brands existed.
		if color != naming.DefaultColor(name) || by != user || !implicit {
			t.Errorf("brand %s: color %q, created by %d, implicit %v", name, color, by, implicit)
		}
		got = append(got, fmt.Sprintf("%s %s %d", name, format, cards))
	}
	if want := []string{"Ikea code128 3", "Fnac ean13 1", "École none 2", "Leroy Merlin ean13 2"}; !slices.Equal(got, want) {
		t.Errorf("brands = %q, want %q", got, want)
	}
	var unlinked int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM cards WHERE brand_id IS NULL").Scan(&unlinked); err != nil || unlinked != 0 {
		t.Errorf("%d cards without a brand (%v)", unlinked, err)
	}
}

func TestLogoUploadsMigrationKeepsTheUploads(t *testing.T) {
	ctx := t.Context()
	db := openTest(t)
	migrateUpTo(t, db, 12)
	for _, q := range []string{
		"INSERT INTO users (id, name, oidc_issuer, oidc_sub) VALUES (1, 'Ada', 'https://auth.example.org', 'ada')",
		"INSERT INTO wallets (id, name, personal, created_by) VALUES (1, '', TRUE, 1)",
		"INSERT INTO brands (id, name, name_key, color) VALUES (1, 'Ikea', 'ikea', '#0058a3')",
		"INSERT INTO cards (id, wallet_id, kind, brand_id, created_by) VALUES (1, 1, 'voucher', 1, 1)",
		"INSERT INTO api_keys (id, user_id, name, prefix, secret_hash, can_write, created_at) VALUES (1, 1, 'test', 'abcdefgh', x'00', TRUE, '2026-12-01 09:00:00')",
		"INSERT INTO api_uploads (key_id, card_id, token_hash, expires_at, created_at) VALUES (1, 1, x'01', '2026-12-01 10:00:00', '2026-12-01 09:45:00')",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var (
		card  int64
		brand sql.NullInt64
	)
	if err := db.QueryRowContext(ctx, "SELECT card_id, brand_id FROM api_uploads").Scan(&card, &brand); err != nil || card != 1 || brand.Valid {
		t.Errorf("upload = card %d, brand %v, %v", card, brand, err)
	}
	// The foreign keys of the rebuilt table hold.
	if _, err := db.ExecContext(ctx, "DELETE FROM cards WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM api_uploads").Scan(&n); err != nil || n != 0 {
		t.Errorf("uploads left: %d, %v", n, err)
	}
}

func TestLogoHashMigrationHashesTheLogos(t *testing.T) {
	ctx := t.Context()
	db := openTest(t)
	migrateUpTo(t, db, 13)
	for _, q := range []string{
		"INSERT INTO brands (id, name, name_key, color, logo, logo_type) VALUES (1, 'Ikea', 'ikea', '#0058a3', x'89504e47', 'image/png')",
		"INSERT INTO brands (id, name, name_key, color) VALUES (2, 'Fnac', 'fnac', '#e1a925')",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]string{1: naming.LogoHash([]byte("\x89PNG")), 2: ""} {
		var hash string
		if err := db.QueryRowContext(ctx, "SELECT logo_hash FROM brands WHERE id = $1", id).Scan(&hash); err != nil || hash != want {
			t.Errorf("brand %d: logo_hash %q, want %q (%v)", id, hash, want, err)
		}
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
