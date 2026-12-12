// Package wallet keeps the wallets, their members and the invite links that
// add members. Every user has a personal wallet, for them alone; shared
// wallets have owners and members.
//
// Every method that acts on a wallet takes the acting user and checks their
// membership in the same transaction: a user who is not a member of a
// wallet gets ErrNotFound, as for a wallet that does not exist, so that
// wallet ids reveal nothing.
//
// Every transaction that changes the members of a wallet, or deletes it,
// first locks the wallet's row (see lockWallet), so that its checks, such as
// "a wallet keeps at least one owner", hold on a database whose
// transactions run concurrently. SQLite serializes them anyway.
package wallet

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// InviteTTL is how long an invite link stays valid.
	InviteTTL = 7 * 24 * time.Hour
	// MaxNameLength bounds the name of a wallet, in characters.
	MaxNameLength = 50
)

// Role is the role of a member in a wallet.
type Role string

// Roles of the members. Owners also invite, remove, promote and demote
// members, and delete the wallet.
const (
	RoleOwner  Role = "owner"
	RoleMember Role = "member"
)

var (
	// ErrNotFound means that the wallet, member or invite does not exist,
	// or that the user is not a member of the wallet.
	ErrNotFound = errors.New("not found")
	// ErrNotOwner means that only the owners of the wallet may do this.
	ErrNotOwner = errors.New("only the owners of the wallet may do this")
	// ErrPersonal means that a personal wallet is not shared, left nor
	// deleted.
	ErrPersonal = errors.New("a personal wallet is not shared")
	// ErrLastOwner means that the change would leave the wallet without
	// owner.
	ErrLastOwner = errors.New("a wallet keeps at least one owner")
	// ErrNotEmpty means that the wallet holds cards: it cannot be deleted.
	ErrNotEmpty = errors.New("the wallet holds cards")
	// ErrInvalidInvite means that the invite link is unknown, used,
	// expired or revoked, or that its creator no longer owns the wallet.
	ErrInvalidInvite = errors.New("invalid invite")
	// ErrInvalidName means that the name is empty, too long or has control
	// or format characters.
	ErrInvalidName = errors.New("invalid wallet name")
)

// Wallet is a wallet as one of its members sees it.
type Wallet struct {
	ID int64
	// Name is empty for a personal wallet.
	Name     string
	Personal bool
	// Role is the role of the user who asked for the wallet.
	Role Role
	// Members are the owners, then the members, by name.
	Members []Member
}

// IsOwner tells whether the user who asked for the wallet owns it.
func (w Wallet) IsOwner() bool { return w.Role == RoleOwner }

// Owners counts the owners of the wallet.
func (w Wallet) Owners() int {
	n := 0
	for _, m := range w.Members {
		if m.IsOwner() {
			n++
		}
	}
	return n
}

// Person is a user as others see them. Name may be empty, Email too.
type Person struct {
	Name  string
	Email string
}

// Member is a member of a wallet.
type Member struct {
	Person
	UserID int64
	Role   Role
}

// IsOwner tells whether the member owns the wallet.
func (m Member) IsOwner() bool { return m.Role == RoleOwner }

// Invite is a pending invite link of a wallet.
type Invite struct {
	ID int64
	// CreatedBy is the owner who created it.
	CreatedBy Person
	CreatedAt time.Time
	ExpiresAt time.Time
}

// InvitePreview is what an invite link shows before it is used.
type InvitePreview struct {
	WalletID   int64
	WalletName string
	// InvitedBy is the owner who created the link.
	InvitedBy Person
	ExpiresAt time.Time
	// AlreadyMember tells that the user who opened the link is a member of
	// the wallet already.
	AlreadyMember bool
}

// byOwner is the condition on an invite i that its creator still owns its
// wallet: the links of an owner who left, was removed or was demoted no
// longer work.
const byOwner = `EXISTS (SELECT 1 FROM wallet_members o
    WHERE o.wallet_id = i.wallet_id AND o.user_id = i.created_by AND o.role = 'owner')`

// Store keeps the wallets in the database.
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

// EnsurePersonal creates the personal wallet of the user unless it exists.
func (s *Store) EnsurePersonal(ctx context.Context, userID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		var id int64
		err := tx.QueryRowContext(ctx, "SELECT id FROM wallets WHERE personal AND created_by = $1", userID).Scan(&id)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read personal wallet: %w", err)
		}
		_, err = s.insert(ctx, tx, userID, "", true)
		return err
	})
}

// Create creates a shared wallet owned by the user, and returns its id.
func (s *Store) Create(ctx context.Context, userID int64, name string) (int64, error) {
	name, err := CleanName(name)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.tx(ctx, func(tx *sql.Tx) error {
		id, err = s.insert(ctx, tx, userID, name, false)
		return err
	})
	return id, err
}

// insert creates a wallet and makes the user its owner.
func (s *Store) insert(ctx context.Context, tx *sql.Tx, userID int64, name string, personal bool) (int64, error) {
	now := s.now().UTC()
	var id int64
	err := tx.QueryRowContext(ctx,
		"INSERT INTO wallets (name, personal, created_by, created_at) VALUES ($1, $2, $3, $4) RETURNING id",
		name, personal, userID, now).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("create wallet: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO wallet_members (wallet_id, user_id, role, joined_at) VALUES ($1, $2, $3, $4)",
		id, userID, RoleOwner, now); err != nil {
		return 0, fmt.Errorf("add owner: %w", err)
	}
	return id, nil
}

// CleanName trims a wallet name and checks it: 1 to MaxNameLength
// characters, without control characters (line breaks...) nor format
// characters (bidirectional overrides, zero-width characters...).
func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > MaxNameLength || !utf8.ValidString(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return "", ErrInvalidName
	}
	return name, nil
}

// List returns the wallets of the user, with their members: the personal
// wallet first, then the shared ones by name.
func (s *Store) List(ctx context.Context, userID int64) ([]Wallet, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.id, w.name, w.personal, m.role
FROM wallets w JOIN wallet_members m ON m.wallet_id = w.id
WHERE m.user_id = $1
ORDER BY w.personal DESC, lower(w.name), w.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("list wallets: %w", err)
	}
	wallets, err := scanWallets(rows)
	if err != nil {
		return nil, fmt.Errorf("list wallets: %w", err)
	}
	members, err := s.members(ctx, userID, 0)
	if err != nil {
		return nil, err
	}
	for i := range wallets {
		wallets[i].Members = members[wallets[i].ID]
	}
	return wallets, nil
}

// Get returns a wallet of the user, with its members.
func (s *Store) Get(ctx context.Context, userID, walletID int64) (Wallet, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.id, w.name, w.personal, m.role
FROM wallets w JOIN wallet_members m ON m.wallet_id = w.id
WHERE w.id = $1 AND m.user_id = $2`, walletID, userID)
	if err != nil {
		return Wallet{}, fmt.Errorf("read wallet: %w", err)
	}
	wallets, err := scanWallets(rows)
	if err != nil {
		return Wallet{}, fmt.Errorf("read wallet: %w", err)
	}
	if len(wallets) == 0 {
		return Wallet{}, ErrNotFound
	}
	w := wallets[0]
	members, err := s.members(ctx, userID, walletID)
	if err != nil {
		return Wallet{}, err
	}
	w.Members = members[w.ID]
	return w, nil
}

func scanWallets(rows *sql.Rows) ([]Wallet, error) {
	defer func() { _ = rows.Close() }()
	var wallets []Wallet
	for rows.Next() {
		var w Wallet
		if err := rows.Scan(&w.ID, &w.Name, &w.Personal, &w.Role); err != nil {
			return nil, err
		}
		wallets = append(wallets, w)
	}
	return wallets, rows.Err()
}

// members returns the members of the wallets of the user, or of one of
// them when walletID is not 0, by wallet: the owners first, then by name.
func (s *Store) members(ctx context.Context, userID, walletID int64) (map[int64][]Member, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.wallet_id, u.id, u.name, u.email, m.role
FROM wallet_members m JOIN users u ON u.id = m.user_id
WHERE m.wallet_id IN (SELECT wallet_id FROM wallet_members WHERE user_id = $1) AND ($2 = 0 OR m.wallet_id = $2)
ORDER BY m.wallet_id, CASE WHEN m.role = 'owner' THEN 0 ELSE 1 END, lower(u.name), u.id`, userID, walletID)
	if err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64][]Member{}
	for rows.Next() {
		var (
			walletID int64
			m        Member
			email    sql.NullString
		)
		if err := rows.Scan(&walletID, &m.UserID, &m.Name, &email, &m.Role); err != nil {
			return nil, fmt.Errorf("list members: %w", err)
		}
		m.Email = email.String
		out[walletID] = append(out[walletID], m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list members: %w", err)
	}
	return out, nil
}

// CreateInvite creates an invite link to a shared wallet of which the user
// is an owner, and returns its token, to be given to the invited person
// only: the database keeps its SHA-256. It also removes the expired
// invites.
func (s *Store) CreateInvite(ctx context.Context, userID, walletID int64) (string, error) {
	token := rand.Text()
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := lockWallet(ctx, tx, walletID); err != nil {
			return err
		}
		if err := requireOwner(ctx, tx, walletID, userID, true); err != nil {
			return err
		}
		now := s.now().UTC()
		if _, err := tx.ExecContext(ctx, "DELETE FROM wallet_invites WHERE expires_at <= $1", now); err != nil {
			return fmt.Errorf("remove expired invites: %w", err)
		}
		_, err := tx.ExecContext(ctx,
			"INSERT INTO wallet_invites (token_hash, wallet_id, created_by, created_at, expires_at) VALUES ($1, $2, $3, $4, $5)",
			hashToken(token), walletID, userID, now, now.Add(InviteTTL).Truncate(time.Second))
		if err != nil {
			return fmt.Errorf("create invite: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// Invites returns the pending invites of a wallet of which the user is an
// owner, oldest first.
func (s *Store) Invites(ctx context.Context, userID, walletID int64) ([]Invite, error) {
	var invites []Invite
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := requireOwner(ctx, tx, walletID, userID, false); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT i.id, u.name, u.email, i.created_at, i.expires_at
FROM wallet_invites i JOIN users u ON u.id = i.created_by
WHERE i.wallet_id = $1 AND i.used_at IS NULL AND i.expires_at > $2 AND `+byOwner+`
ORDER BY i.created_at, i.id`, walletID, s.now().UTC())
		if err != nil {
			return fmt.Errorf("list invites: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var (
				inv   Invite
				email sql.NullString
			)
			if err := rows.Scan(&inv.ID, &inv.CreatedBy.Name, &email, &inv.CreatedAt, &inv.ExpiresAt); err != nil {
				return fmt.Errorf("list invites: %w", err)
			}
			inv.CreatedBy.Email = email.String
			invites = append(invites, inv)
		}
		return rows.Err()
	})
	return invites, err
}

// RevokeInvite deletes a pending invite of a wallet of which the user is an
// owner: its link no longer works.
func (s *Store) RevokeInvite(ctx context.Context, userID, walletID, inviteID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := lockWallet(ctx, tx, walletID); err != nil {
			return err
		}
		if err := requireOwner(ctx, tx, walletID, userID, false); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			"DELETE FROM wallet_invites WHERE id = $1 AND wallet_id = $2 AND used_at IS NULL", inviteID, walletID)
		if err != nil {
			return fmt.Errorf("revoke invite: %w", err)
		}
		return affected(res)
	})
}

// validInvite selects the wallet of a valid invite i, its link $1 at time
// $2, and whether the user $3 is a member of the wallet already.
const validInvite = `
FROM wallet_invites i
JOIN wallets w ON w.id = i.wallet_id
JOIN users u ON u.id = i.created_by
WHERE i.token_hash = $1 AND i.used_at IS NULL AND i.expires_at > $2 AND NOT w.personal AND ` + byOwner

// Invite returns what the invite link of token leads to, for the user who
// opened it. A link works only while its creator owns the wallet.
func (s *Store) Invite(ctx context.Context, userID int64, token string) (InvitePreview, error) {
	var (
		p     InvitePreview
		email sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `SELECT w.id, w.name, u.name, u.email, i.expires_at,
    EXISTS (SELECT 1 FROM wallet_members m WHERE m.wallet_id = w.id AND m.user_id = $3)`+validInvite,
		hashToken(token), s.now().UTC(), userID,
	).Scan(&p.WalletID, &p.WalletName, &p.InvitedBy.Name, &email, &p.ExpiresAt, &p.AlreadyMember)
	if errors.Is(err, sql.ErrNoRows) {
		return InvitePreview{}, ErrInvalidInvite
	}
	if err != nil {
		return InvitePreview{}, fmt.Errorf("read invite: %w", err)
	}
	p.InvitedBy.Email = email.String
	return p, nil
}

// Join makes the user a member of the wallet of an invite link, which is
// then used up, and returns the wallet's id. A user who is a member of the
// wallet already leaves the link unused.
func (s *Store) Join(ctx context.Context, userID int64, token string) (int64, error) {
	var walletID int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		// The wallet first, to lock it before checking the invite.
		err := tx.QueryRowContext(ctx, "SELECT wallet_id FROM wallet_invites WHERE token_hash = $1", hashToken(token)).Scan(&walletID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidInvite
		}
		if err != nil {
			return fmt.Errorf("read invite: %w", err)
		}
		if err := lockWallet(ctx, tx, walletID); err != nil {
			return err
		}
		now := s.now().UTC()
		var (
			inviteID int64
			member   bool
		)
		err = tx.QueryRowContext(ctx, `SELECT i.id,
    EXISTS (SELECT 1 FROM wallet_members m WHERE m.wallet_id = w.id AND m.user_id = $3)`+validInvite,
			hashToken(token), now, userID).Scan(&inviteID, &member)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvalidInvite
		}
		if err != nil {
			return fmt.Errorf("read invite: %w", err)
		}
		if member {
			return nil
		}
		res, err := tx.ExecContext(ctx,
			"UPDATE wallet_invites SET used_at = $1, used_by = $2 WHERE id = $3 AND used_at IS NULL", now, userID, inviteID)
		if err != nil {
			return fmt.Errorf("use invite: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return ErrInvalidInvite
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO wallet_members (wallet_id, user_id, role, joined_at) VALUES ($1, $2, $3, $4)",
			walletID, userID, RoleMember, now); err != nil {
			return fmt.Errorf("add member: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return walletID, nil
}

// Leave removes the user from a shared wallet. The last owner leaves only
// after promoting another member; the last member deletes the wallet, when
// it may be deleted (see deletable), and deleted is then true.
func (s *Store) Leave(ctx context.Context, userID, walletID int64) (deleted bool, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		if err := lockWallet(ctx, tx, walletID); err != nil {
			return err
		}
		role, personal, err := membership(ctx, tx, walletID, userID)
		if err != nil {
			return err
		}
		if personal {
			return ErrPersonal
		}
		members, owners, err := countMembers(ctx, tx, walletID)
		if err != nil {
			return err
		}
		if members == 1 {
			if err := deleteWallet(ctx, tx, walletID); err != nil {
				return err
			}
			deleted = true
			return nil
		}
		if role == RoleOwner && owners == 1 {
			return ErrLastOwner
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM wallet_members WHERE wallet_id = $1 AND user_id = $2", walletID, userID); err != nil {
			return fmt.Errorf("leave wallet: %w", err)
		}
		return nil
	})
	return deleted, err
}

// Delete deletes a shared wallet of which the user is an owner, when it may
// be deleted (see deletable): its members lose it.
func (s *Store) Delete(ctx context.Context, userID, walletID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := lockWallet(ctx, tx, walletID); err != nil {
			return err
		}
		if err := requireOwner(ctx, tx, walletID, userID, true); err != nil {
			return err
		}
		return deleteWallet(ctx, tx, walletID)
	})
}

// Deletable tells whether a wallet of the user may be deleted, by an owner
// or by its last member leaving: nil, ErrNotEmpty or ErrNotFound.
func (s *Store) Deletable(ctx context.Context, userID, walletID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, _, err := membership(ctx, tx, walletID, userID); err != nil {
			return err
		}
		return deletable(ctx, tx, walletID)
	})
}

// deletable is the one place that decides whether a wallet may be deleted:
// a wallet that holds cards, archived ones included, may not.
func deletable(ctx context.Context, tx *sql.Tx, walletID int64) error {
	var cards bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM cards WHERE wallet_id = $1)", walletID).Scan(&cards); err != nil {
		return fmt.Errorf("count cards: %w", err)
	}
	if cards {
		return ErrNotEmpty
	}
	return nil
}

// deleteWallet deletes a wallet that deletable allows; its members and
// invites go with it.
func deleteWallet(ctx context.Context, tx *sql.Tx, walletID int64) error {
	if err := deletable(ctx, tx, walletID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM wallets WHERE id = $1", walletID); err != nil {
		return fmt.Errorf("delete wallet: %w", err)
	}
	return nil
}

// RemoveMember removes another member from a wallet of which the user is an
// owner. To remove oneself, see Leave.
func (s *Store) RemoveMember(ctx context.Context, userID, walletID, memberID int64) error {
	if memberID == userID {
		return ErrNotFound
	}
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := lockWallet(ctx, tx, walletID); err != nil {
			return err
		}
		if err := requireOwner(ctx, tx, walletID, userID, false); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			"DELETE FROM wallet_members WHERE wallet_id = $1 AND user_id = $2", walletID, memberID)
		if err != nil {
			return fmt.Errorf("remove member: %w", err)
		}
		return affected(res)
	})
}

// Promote makes a member of a wallet of which the user is an owner an owner
// too. Promoting an owner changes nothing.
func (s *Store) Promote(ctx context.Context, userID, walletID, memberID int64) error {
	return s.setRole(ctx, userID, walletID, memberID, RoleOwner)
}

// Demote makes an owner of a wallet of which the user is an owner a member,
// the user included, unless they are the last owner. Demoting a member
// changes nothing.
func (s *Store) Demote(ctx context.Context, userID, walletID, memberID int64) error {
	return s.setRole(ctx, userID, walletID, memberID, RoleMember)
}

func (s *Store) setRole(ctx context.Context, userID, walletID, memberID int64, role Role) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if err := lockWallet(ctx, tx, walletID); err != nil {
			return err
		}
		if err := requireOwner(ctx, tx, walletID, userID, false); err != nil {
			return err
		}
		current, _, err := membership(ctx, tx, walletID, memberID)
		if err != nil || current == role {
			return err
		}
		if role == RoleMember {
			if _, owners, err := countMembers(ctx, tx, walletID); err != nil {
				return err
			} else if owners == 1 {
				return ErrLastOwner
			}
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE wallet_members SET role = $1 WHERE wallet_id = $2 AND user_id = $3", role, walletID, memberID); err != nil {
			return fmt.Errorf("change role: %w", err)
		}
		return nil
	})
}

// Lock locks the row of a wallet in tx, as the transactions of this
// package do, for a change that depends on the wallet's existence or
// members, such as adding a card to it. ErrNotFound when the wallet does
// not exist.
func Lock(ctx context.Context, tx *sql.Tx, walletID int64) error {
	return lockWallet(ctx, tx, walletID)
}

// RoleIn returns the role of the user in a wallet, read in tx;
// ErrNotFound when the user is not a member.
func RoleIn(ctx context.Context, tx *sql.Tx, walletID, userID int64) (Role, error) {
	role, _, err := membership(ctx, tx, walletID, userID)
	return role, err
}

// lockWallet locks the row of a wallet until the end of the transaction,
// with a write that changes nothing: on PostgreSQL, a concurrent
// transaction on the same wallet then waits, and the checks of each see
// the changes of the other. ErrNotFound when the wallet does not exist.
func lockWallet(ctx context.Context, tx *sql.Tx, walletID int64) error {
	res, err := tx.ExecContext(ctx, "UPDATE wallets SET id = id WHERE id = $1", walletID)
	if err != nil {
		return fmt.Errorf("lock wallet: %w", err)
	}
	return affected(res)
}

// membership returns the role of the user in a wallet and whether the
// wallet is personal; ErrNotFound when the user is not a member.
func membership(ctx context.Context, tx *sql.Tx, walletID, userID int64) (Role, bool, error) {
	var (
		role     Role
		personal bool
	)
	err := tx.QueryRowContext(ctx, `SELECT m.role, w.personal
FROM wallet_members m JOIN wallets w ON w.id = m.wallet_id
WHERE m.wallet_id = $1 AND m.user_id = $2`, walletID, userID).Scan(&role, &personal)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, ErrNotFound
	}
	if err != nil {
		return "", false, fmt.Errorf("read membership: %w", err)
	}
	return role, personal, nil
}

// countMembers counts the members of a wallet, owners included, and its
// owners.
func countMembers(ctx context.Context, tx *sql.Tx, walletID int64) (members, owners int, err error) {
	err = tx.QueryRowContext(ctx,
		"SELECT count(*), coalesce(sum(CASE WHEN role = 'owner' THEN 1 ELSE 0 END), 0) FROM wallet_members WHERE wallet_id = $1",
		walletID).Scan(&members, &owners)
	if err != nil {
		return 0, 0, fmt.Errorf("count members: %w", err)
	}
	return members, owners, nil
}

// requireOwner checks that the user owns the wallet, and with shared, that
// the wallet is not personal.
func requireOwner(ctx context.Context, tx *sql.Tx, walletID, userID int64, shared bool) error {
	role, personal, err := membership(ctx, tx, walletID, userID)
	switch {
	case err != nil:
		return err
	case role != RoleOwner:
		return ErrNotOwner
	case shared && personal:
		return ErrPersonal
	}
	return nil
}

// affected returns ErrNotFound when the statement changed no row.
func affected(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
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

func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}
