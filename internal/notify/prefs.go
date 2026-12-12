package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
)

// Thresholds are the days before the expiry of a card when a reminder
// goes, most distant first.
var Thresholds = []int{30, 7, 1}

// prefColumns are the columns of notify_prefs, by threshold.
var prefColumns = map[int]string{30: "expiry_30", 7: "expiry_7", 1: "expiry_1"}

// Prefs tells, by threshold, whether the user wants its reminders.
type Prefs map[int]bool

// defaultPrefs turns every threshold on.
func defaultPrefs() Prefs {
	p := Prefs{}
	for _, days := range Thresholds {
		p[days] = true
	}
	return p
}

// Prefs returns the reminder settings of the user, every threshold on by
// default.
func (s *Store) Prefs(ctx context.Context, userID int64) (Prefs, error) {
	p := defaultPrefs()
	var d30, d7, d1 bool
	err := s.db.QueryRowContext(ctx, "SELECT expiry_30, expiry_7, expiry_1 FROM notify_prefs WHERE user_id = $1", userID).
		Scan(&d30, &d7, &d1)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read reminder settings: %w", err)
	}
	p[30], p[7], p[1] = d30, d7, d1
	return p, nil
}

// SetPref turns the reminders of a threshold on or off for the user.
func (s *Store) SetPref(ctx context.Context, userID int64, days int, on bool) error {
	column, ok := prefColumns[days]
	if !ok {
		return fmt.Errorf("no reminder %d days before the expiry", days)
	}
	// The column comes from prefColumns, never from the input.
	query := `INSERT INTO notify_prefs (user_id, ` + column + `, updated_at) VALUES ($1, $2, $3)
ON CONFLICT (user_id) DO UPDATE SET ` + column + ` = excluded.` + column + `, updated_at = excluded.updated_at` //nolint:gosec // G202: a known column
	if _, err := s.db.ExecContext(ctx, query, userID, on, s.now().UTC()); err != nil {
		return fmt.Errorf("save reminder settings: %w", err)
	}
	slog.InfoContext(ctx, "reminder setting changed", "user", userID, "days", days, "on", on)
	return nil
}
