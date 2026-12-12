package card

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// MaxNote bounds the note of a transaction, in characters.
const MaxNote = 200

// SpendProblems lists every problem the Invalid of Spend may hold.
var SpendProblems = []string{"amount", "note", "on"}

var (
	// ErrKind means that the card's kind does not allow this: only gift
	// cards are spent, only vouchers are used.
	ErrKind = errors.New("not possible for this kind of card")
	// ErrEmpty means that the gift card has no balance left.
	ErrEmpty = errors.New("the card has no balance left")
	// ErrArchived means that the card is archived: unarchive it first.
	ErrArchived = errors.New("the card is archived")
)

// Transaction is a spending on a gift card.
type Transaction struct {
	ID int64
	// Amount is what was spent, in cents.
	Amount int64
	// On is the day of the spending, at 00:00 UTC.
	On   time.Time
	Note string
	// CreatedBy is the member who recorded it, 0 once deleted.
	CreatedBy     int64
	CreatedByName string
	CreatedAt     time.Time
}

// Spending is a spending to record.
type Spending struct {
	// Amount is in cents; more than the balance spends the balance.
	Amount int64
	// On is the day of the spending.
	On   time.Time
	Note string
}

// Spend records a spending on a gift card of a wallet of which the user is
// a member, and returns its transaction and the amount recorded: the
// balance when the spending exceeds it, as the checkout takes the rest
// from another payment.
func (s *Store) Spend(ctx context.Context, userID, cardID int64, sp Spending) (id, amount int64, err error) {
	inv := Invalid{}
	if sp.Amount <= 0 || sp.Amount > MaxAmount {
		inv["amount"] = "amount"
	}
	var ok bool
	if sp.Note, ok = cleanText(sp.Note, MaxNote); !ok {
		inv["note"] = "note"
	}
	if sp.On.IsZero() || sp.On.Year() < 2000 || sp.On.Year() > 9999 {
		inv["on"] = "on"
	}
	if len(inv) > 0 {
		return 0, 0, inv
	}
	y, m, d := sp.On.Date()
	sp.On = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)

	err = s.tx(ctx, func(tx *sql.Tx) error {
		c, err := s.lockCard(ctx, tx, userID, cardID)
		switch {
		case err != nil:
			return err
		case c.Kind != Gift:
			return ErrKind
		case c.Archived():
			return ErrArchived
		case c.Balance() == 0:
			return ErrEmpty
		}
		amount = min(sp.Amount, c.Balance())
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO transactions (card_id, amount, occurred_on, note, created_by, created_at) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id",
			cardID, amount, sp.On, sp.Note, userID, s.now().UTC()).Scan(&id); err != nil {
			return fmt.Errorf("record spending: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return id, amount, nil
}

// lockCard locks the row of a card until the end of the transaction, so
// that its balance holds while a spending is recorded, then reads it.
func (s *Store) lockCard(ctx context.Context, tx *sql.Tx, userID, cardID int64) (Card, error) {
	if _, err := tx.ExecContext(ctx, "UPDATE cards SET id = id WHERE id = $1", cardID); err != nil {
		return Card{}, fmt.Errorf("lock card: %w", err)
	}
	return s.get(ctx, tx, userID, cardID)
}

// spentOn sums the transactions of a card.
func spentOn(ctx context.Context, tx *sql.Tx, cardID int64) (int64, error) {
	var spent int64
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(sum(amount), 0) FROM transactions WHERE card_id = $1", cardID).Scan(&spent); err != nil {
		return 0, fmt.Errorf("sum transactions: %w", err)
	}
	return spent, nil
}

// Transactions returns the spending of a card of a wallet of which the user
// is a member, most recent first.
func (s *Store) Transactions(ctx context.Context, userID, cardID int64) ([]Transaction, error) {
	var list []Transaction
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.get(ctx, tx, userID, cardID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT t.id, t.amount, t.occurred_on, t.note, coalesce(t.created_by, 0),
    coalesce(u.name, ''), t.created_at
FROM transactions t LEFT JOIN users u ON u.id = t.created_by
WHERE t.card_id = $1
ORDER BY t.occurred_on DESC, t.id DESC`, cardID)
		if err != nil {
			return fmt.Errorf("list transactions: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var t Transaction
			if err := rows.Scan(&t.ID, &t.Amount, &t.On, &t.Note, &t.CreatedBy, &t.CreatedByName, &t.CreatedAt); err != nil {
				return fmt.Errorf("list transactions: %w", err)
			}
			t.On = t.On.UTC()
			list = append(list, t)
		}
		return rows.Err()
	})
	return list, err
}

// DeleteTransaction deletes a spending recorded by mistake on a card of a
// wallet of which the user is a member: the balance comes back. An
// archived card keeps its history.
func (s *Store) DeleteTransaction(ctx context.Context, userID, cardID, transactionID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		c, err := s.lockCard(ctx, tx, userID, cardID)
		if err != nil {
			return err
		}
		if c.Archived() {
			return ErrArchived
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM transactions WHERE id = $1 AND card_id = $2", transactionID, cardID)
		if err != nil {
			return fmt.Errorf("delete transaction: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// SetUsed marks a voucher of a wallet of which the user is a member as
// used, or as not used, unless it is archived.
func (s *Store) SetUsed(ctx context.Context, userID, cardID int64, used bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		c, err := s.lockCard(ctx, tx, userID, cardID)
		switch {
		case err != nil:
			return err
		case c.Kind != Voucher:
			return ErrKind
		case c.Archived():
			return ErrArchived
		case c.Used() == used:
			return nil
		}
		now := s.now().UTC()
		var at any
		if used {
			at = now
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE cards SET used_at = $1, version = version + 1, updated_at = $2 WHERE id = $3", at, now, cardID); err != nil {
			return fmt.Errorf("use voucher: %w", err)
		}
		return nil
	})
}
