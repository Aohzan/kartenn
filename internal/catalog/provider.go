package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/Aohzan/kartenn/internal/naming"
)

// Limits of the providers' texts, in characters.
const (
	MaxURL   = 200
	MaxTerms = 200
)

// ProviderProblems lists every problem an Invalid of a provider may hold,
// for the tests of the messages.
var ProviderProblems = []string{"name", "name.taken", "url", "fees", "limits"}

// Provider sells cards of several brands at a discount: a bank, a works
// council platform...
type Provider struct {
	ID   int64
	Name string
	// URL is the provider's site, empty when unknown.
	URL string
	// Fees and Limits are free text, as the user wrote them.
	Fees, Limits string
	// Offers counts the provider's offers, one per brand; Cards the cards
	// bought from it, in every wallet of the instance.
	Offers, Cards int
	Version       int
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// ProviderInput is a provider as the form gives it.
type ProviderInput struct {
	Name, URL, Fees, Limits string
}

func (in *ProviderInput) clean() Invalid {
	inv := Invalid{}
	var ok bool
	if in.Name, ok = CleanName(in.Name); !ok {
		inv["name"] = "name"
	}
	if in.URL, ok = cleanText(in.URL, MaxURL); !ok || !validURL(in.URL) {
		inv["url"] = "url"
	}
	if in.Fees, ok = cleanText(in.Fees, MaxTerms); !ok {
		inv["fees"] = "fees"
	}
	if in.Limits, ok = cleanText(in.Limits, MaxTerms); !ok {
		inv["limits"] = "limits"
	}
	return inv
}

// validURL tells whether s is empty or an http or https URL: the pages
// link to it.
func validURL(s string) bool {
	if s == "" {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil
}

const providerColumns = `p.id, p.name, p.url, p.fees, p.limits,
    (SELECT count(*) FROM offers o WHERE o.provider_id = p.id),
    (SELECT count(*) FROM cards c WHERE c.provider_id = p.id), p.version, p.created_at, p.updated_at`

func scanProvider(row interface{ Scan(...any) error }) (Provider, error) {
	var p Provider
	err := row.Scan(&p.ID, &p.Name, &p.URL, &p.Fees, &p.Limits, &p.Offers, &p.Cards, &p.Version, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

// Providers returns every provider, by name.
func (s *Store) Providers(ctx context.Context) ([]Provider, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+providerColumns+" FROM providers p ORDER BY p.name_key, p.id")
	if err != nil {
		return nil, fmt.Errorf("list providers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var list []Provider
	for rows.Next() {
		p, err := scanProvider(rows)
		if err != nil {
			return nil, fmt.Errorf("list providers: %w", err)
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

// Provider returns a provider.
func (s *Store) Provider(ctx context.Context, id int64) (Provider, error) {
	p, err := scanProvider(s.db.QueryRowContext(ctx, "SELECT "+providerColumns+" FROM providers p WHERE p.id = $1", id))
	if errors.Is(err, sql.ErrNoRows) {
		return Provider{}, ErrNotFound
	}
	if err != nil {
		return Provider{}, fmt.Errorf("read provider: %w", err)
	}
	return p, nil
}

// CreateProvider creates a provider and returns its id.
func (s *Store) CreateProvider(ctx context.Context, userID int64, in ProviderInput) (int64, error) {
	if err := in.clean().orNil(); err != nil {
		return 0, err
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `INSERT INTO providers (name, name_key, url, fees, limits,
    created_by, updated_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $6, $7, $7) ON CONFLICT DO NOTHING RETURNING id`,
			in.Name, naming.Key(in.Name), in.URL, in.Fees, in.Limits, userID, s.now().UTC()).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return Invalid{"name": "name.taken"}
		}
		if err != nil {
			return fmt.Errorf("create provider: %w", err)
		}
		return nil
	})
	return id, err
}

// UpdateProvider changes a provider, unless it changed since version, and
// returns it as it was.
func (s *Store) UpdateProvider(ctx context.Context, userID, id int64, version int, in ProviderInput) (Provider, error) {
	if err := in.clean().orNil(); err != nil {
		return Provider{}, err
	}
	var old Provider
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if old, err = lockProvider(ctx, tx, id); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE providers SET name = $1, name_key = $2, url = $3, fees = $4, limits = $5,
    version = version + 1, updated_by = $6, updated_at = $7
WHERE id = $8 AND version = $9`,
			in.Name, naming.Key(in.Name), in.URL, in.Fees, in.Limits, userID, s.now().UTC(), id, version)
		if uniqueViolation(err) {
			return Invalid{"name": "name.taken"}
		}
		if err != nil {
			return fmt.Errorf("update provider: %w", err)
		}
		return updated(ctx, tx, res, "providers", id)
	})
	return old, err
}

// LockProvider locks a provider, which DeleteProvider then cannot delete
// before tx ends; ErrNotFound when there is none. Called by the
// transactions that link cards to their provider, after their brand.
func LockProvider(ctx context.Context, tx *sql.Tx, id int64) error {
	return lock(ctx, tx, "providers", id)
}

// lockProvider locks a provider and returns it.
func lockProvider(ctx context.Context, tx *sql.Tx, id int64) (Provider, error) {
	if err := lock(ctx, tx, "providers", id); err != nil {
		return Provider{}, err
	}
	p, err := scanProvider(tx.QueryRowContext(ctx, "SELECT "+providerColumns+" FROM providers p WHERE p.id = $1", id))
	if err != nil {
		return Provider{}, fmt.Errorf("read provider: %w", err)
	}
	return p, nil
}

// DeleteProvider deletes a provider that no offer nor card refers to, and
// returns it.
func (s *Store) DeleteProvider(ctx context.Context, id int64) (Provider, error) {
	var old Provider
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var err error
		if old, err = lockProvider(ctx, tx, id); err != nil {
			return err
		}
		if used, err := inUse(ctx, tx, id, "provider_id", "offers", "cards"); err != nil {
			return fmt.Errorf("delete provider: %w", err)
		} else if used {
			return ErrInUse
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM providers WHERE id = $1", id); err != nil {
			return fmt.Errorf("delete provider: %w", err)
		}
		return nil
	})
	return old, err
}
