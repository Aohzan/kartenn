// Package catalog keeps the reference data shared by the whole instance:
// the brands of the cards, the providers that sell them at a discount and
// their offers, entered by hand. Any logged in user reads and edits them;
// the web layer logs every change with the user's id.
//
// Names are unique whatever their case, as the database's lower() folds
// them: ASCII letters only on SQLite.
package catalog

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxName is the length of a name, in characters.
const MaxName = 50

var (
	// ErrNotFound means that the brand, provider or offer does not exist.
	ErrNotFound = errors.New("not found")
	// ErrConflict means that it changed since the form was opened.
	ErrConflict = errors.New("changed meanwhile")
	// ErrInUse means that cards or offers still refer to the brand or the
	// provider, which is therefore not deleted.
	ErrInUse = errors.New("still in use")
)

// Invalid lists the invalid fields of an input: field name to problem, the
// end of a message key, such as "name" or "name.taken".
type Invalid map[string]string

func (inv Invalid) Error() string {
	fields := make([]string, 0, len(inv))
	for f := range inv {
		fields = append(fields, f)
	}
	return "invalid fields: " + strings.Join(fields, ", ")
}

// orNil returns inv, or nil when it is empty.
func (inv Invalid) orNil() error {
	if len(inv) == 0 {
		return nil
	}
	return inv
}

// CleanName trims a name and checks it: 1 to MaxName characters, on one
// line, without control nor format characters.
func CleanName(s string) (string, bool) {
	s, ok := cleanText(s, MaxName)
	return s, ok && s != ""
}

// inUse tells whether a row of one of the tables refers to the id in its
// column, after the lock of the row of id.
func inUse(ctx context.Context, tx *sql.Tx, id int64, column string, tables ...string) (bool, error) {
	for _, table := range tables {
		var used bool
		query := "SELECT EXISTS (SELECT 1 FROM " + table + " WHERE " + column + " = $1)" //nolint:gosec // G202: known names
		if err := tx.QueryRowContext(ctx, query, id).Scan(&used); err != nil || used {
			return used, err
		}
	}
	return false, nil
}

// cleanText trims a one-line text and checks it: at most max characters,
// without control nor format characters.
func cleanText(s string, maxLen int) (string, bool) {
	s = strings.TrimSpace(s)
	return s, utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxLen &&
		!strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) })
}

// Store keeps the catalog in the database.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// NewStore returns a store on db; now is the clock, nil for time.Now.
func NewStore(db *sql.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now}
}

// tx runs fn in a transaction, committed when fn returns no error.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// lock takes the row lock of a row of the table, as internal/wallet does
// for the wallets: transactions that check what refers to the row, or add
// a reference to it, take it first and see each other's changes.
func lock(ctx context.Context, tx *sql.Tx, table string, id int64) error {
	res, err := tx.ExecContext(ctx, "UPDATE "+table+" SET id = id WHERE id = $1", id) //nolint:gosec // G202: a known table
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

// updated checks that an UPDATE of a row at a version changed it: else the
// row is gone, or at another version.
func updated(ctx context.Context, tx *sql.Tx, res sql.Result, table string, id int64) error {
	n, err := res.RowsAffected()
	if err != nil || n > 0 {
		return err
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+table+" WHERE id = $1)", id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrConflict
	}
	return ErrNotFound
}

// uniqueViolation tells whether err is the violation of a unique index, by
// SQLite or PostgreSQL (SQLSTATE 23505).
func uniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "SQLSTATE 23505")
}
