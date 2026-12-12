package wallet

import (
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/db"
)

// fixture is a store with users and a settable clock.
type fixture struct {
	t     *testing.T
	db    *sql.DB
	store *Store
	now   time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	database, err := db.Open(t.Context(), filepath.Join(t.TempDir(), "kartenn.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.Migrate(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, db: database, now: time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)}
	f.store = NewStore(database, func() time.Time { return f.now })
	return f
}

// user creates a user with a personal wallet.
func (f *fixture) user(name string) int64 {
	f.t.Helper()
	var id int64
	err := f.db.QueryRowContext(f.t.Context(),
		"INSERT INTO users (name, email, oidc_issuer, oidc_sub) VALUES ($1, $2, $3, $4) RETURNING id",
		name, strings.ToLower(name)+"@example.org", "https://auth.example.org", name).Scan(&id)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.EnsurePersonal(f.t.Context(), id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

// shared creates a shared wallet of owner with the members, who joined
// through invite links.
func (f *fixture) shared(name string, owner int64, members ...int64) int64 {
	f.t.Helper()
	id, err := f.store.Create(f.t.Context(), owner, name)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, m := range members {
		token, err := f.store.CreateInvite(f.t.Context(), owner, id)
		if err != nil {
			f.t.Fatal(err)
		}
		if _, err := f.store.Join(f.t.Context(), m, token); err != nil {
			f.t.Fatal(err)
		}
	}
	return id
}

// roles returns the members of a wallet as name:role, as user sees them.
func (f *fixture) roles(user, walletID int64) []string {
	f.t.Helper()
	w, err := f.store.Get(f.t.Context(), user, walletID)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, m := range w.Members {
		out = append(out, m.Name+":"+string(m.Role))
	}
	return out
}

func TestEnsurePersonalIsIdempotent(t *testing.T) {
	f := newFixture(t)
	alice := f.user("Alice")
	if err := f.store.EnsurePersonal(t.Context(), alice); err != nil {
		t.Fatal(err)
	}
	wallets, err := f.store.List(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(wallets) != 1 || !wallets[0].Personal || !wallets[0].IsOwner() || wallets[0].Name != "" ||
		len(wallets[0].Members) != 1 || wallets[0].Members[0].UserID != alice {
		t.Fatalf("wallets = %+v, want one personal wallet owned by Alice", wallets)
	}
	// The database refuses a second personal wallet too.
	if _, err := f.db.ExecContext(t.Context(),
		"INSERT INTO wallets (name, personal, created_by) VALUES ('', TRUE, $1)", alice); err == nil {
		t.Error("second personal wallet: want a unique constraint error")
	}
	if _, err := f.db.ExecContext(t.Context(),
		"INSERT INTO wallets (name, personal, created_by) VALUES ('', FALSE, $1)", alice); err == nil {
		t.Error("shared wallet without name: want a check constraint error")
	}
}

func TestCreateAndList(t *testing.T) {
	f := newFixture(t)
	alice, bob := f.user("Alice"), f.user("Bob")
	parents := f.shared("parents", alice)
	foyer := f.shared("  Foyer ", alice, bob)

	wallets, err := f.store.List(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, w := range wallets {
		names = append(names, w.Name)
	}
	if !slices.Equal(names, []string{"", "Foyer", "parents"}) {
		t.Errorf("wallets of Alice = %q, want the personal one, then by name", names)
	}
	if got := f.roles(alice, foyer); !slices.Equal(got, []string{"Alice:owner", "Bob:member"}) {
		t.Errorf("members of Foyer = %v", got)
	}

	wallets, err = f.store.List(t.Context(), bob)
	if err != nil {
		t.Fatal(err)
	}
	if len(wallets) != 2 || wallets[1].ID != foyer || wallets[1].IsOwner() || len(wallets[1].Members) != 2 {
		t.Errorf("wallets of Bob = %+v, want his personal one and Foyer as a member", wallets)
	}
	if _, err := f.store.Get(t.Context(), bob, parents); !errors.Is(err, ErrNotFound) {
		t.Errorf("Bob reads Parents: err = %v, want ErrNotFound", err)
	}
	if _, err := f.store.Get(t.Context(), bob, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing wallet: err = %v, want ErrNotFound", err)
	}
}

func TestCleanName(t *testing.T) {
	for name, want := range map[string]string{
		"Foyer":                              "Foyer",
		"  Vacances 2027 ":                   "Vacances 2027",
		strings.Repeat("é", MaxNameLength):   strings.Repeat("é", MaxNameLength),
		"":                                   "",
		"   ":                                "",
		strings.Repeat("a", MaxNameLength+1): "",
		"a\nb":                               "",
		"a\x00b":                             "",
		"\xff":                               "",
		"Foyer\u202e":                        "",
		"Wal\u200blet":                       "",
	} {
		got, err := CleanName(name)
		if got != want || (want == "") != errors.Is(err, ErrInvalidName) {
			t.Errorf("CleanName(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestInvites(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob, carol := f.user("Alice"), f.user("Bob"), f.user("Carol")
	foyer := f.shared("Foyer", alice, bob)

	token, err := f.store.CreateInvite(ctx, alice, foyer)
	if err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := f.db.QueryRowContext(ctx, "SELECT count(*) FROM wallet_invites WHERE token_hash = $1", []byte(token)).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("the token itself is stored (%v)", err)
	}

	p, err := f.store.Invite(ctx, carol, token)
	if err != nil || p.WalletID != foyer || p.WalletName != "Foyer" || p.InvitedBy != (Person{Name: "Alice", Email: "alice@example.org"}) || p.AlreadyMember ||
		!p.ExpiresAt.Equal(f.now.Add(InviteTTL)) {
		t.Fatalf("preview = %+v, %v", p, err)
	}
	if p, err := f.store.Invite(ctx, bob, token); err != nil || !p.AlreadyMember {
		t.Errorf("preview for Bob = %+v, %v; want AlreadyMember", p, err)
	}
	pending, err := f.store.Invites(ctx, alice, foyer)
	if err != nil || len(pending) != 1 || pending[0].CreatedBy.Name != "Alice" { // Bob's, used, is not listed
		t.Fatalf("pending invites = %+v, %v", pending, err)
	}

	// A member opening the link leaves it for the invited person.
	if id, err := f.store.Join(ctx, bob, token); err != nil || id != foyer {
		t.Fatalf("Bob joins again: %d, %v", id, err)
	}
	if id, err := f.store.Join(ctx, carol, token); err != nil || id != foyer {
		t.Fatalf("Carol joins: %d, %v", id, err)
	}
	if got := f.roles(carol, foyer); !slices.Contains(got, "Carol:member") {
		t.Errorf("members after Carol joined = %v", got)
	}
	// Single use.
	dave := f.user("Dave")
	if _, err := f.store.Join(ctx, dave, token); !errors.Is(err, ErrInvalidInvite) {
		t.Errorf("second use: err = %v, want ErrInvalidInvite", err)
	}
	if _, err := f.store.Invite(ctx, dave, token); !errors.Is(err, ErrInvalidInvite) {
		t.Errorf("preview of a used link: err = %v, want ErrInvalidInvite", err)
	}
	if _, err := f.store.Join(ctx, dave, "unknown"); !errors.Is(err, ErrInvalidInvite) {
		t.Errorf("unknown link: err = %v, want ErrInvalidInvite", err)
	}
}

func TestInviteExpires(t *testing.T) {
	f := newFixture(t)
	alice, bob := f.user("Alice"), f.user("Bob")
	foyer := f.shared("Foyer", alice)
	token, err := f.store.CreateInvite(t.Context(), alice, foyer)
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(InviteTTL)
	if _, err := f.store.Join(t.Context(), bob, token); !errors.Is(err, ErrInvalidInvite) {
		t.Errorf("expired link: err = %v, want ErrInvalidInvite", err)
	}
	if pending, err := f.store.Invites(t.Context(), alice, foyer); err != nil || len(pending) != 0 {
		t.Errorf("pending invites = %+v, %v; want none", pending, err)
	}
	// The next invite removes the expired ones.
	if _, err := f.store.CreateInvite(t.Context(), alice, foyer); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM wallet_invites").Scan(&n); err != nil || n != 1 {
		t.Errorf("invites = %d (%v), want only the new one", n, err)
	}
}

func TestRevokeInvite(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob, carol := f.user("Alice"), f.user("Bob"), f.user("Carol")
	foyer := f.shared("Foyer", alice, bob)
	other := f.shared("Other", carol)
	token, err := f.store.CreateInvite(ctx, alice, foyer)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := f.store.Invites(ctx, alice, foyer)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	id := pending[0].ID
	if err := f.store.RevokeInvite(ctx, bob, foyer, id); !errors.Is(err, ErrNotOwner) {
		t.Errorf("revoke by a member: err = %v, want ErrNotOwner", err)
	}
	if err := f.store.RevokeInvite(ctx, carol, other, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoke through another wallet: err = %v, want ErrNotFound", err)
	}
	if err := f.store.RevokeInvite(ctx, alice, foyer, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Join(ctx, carol, token); !errors.Is(err, ErrInvalidInvite) {
		t.Errorf("revoked link: err = %v, want ErrInvalidInvite", err)
	}
	if err := f.store.RevokeInvite(ctx, alice, foyer, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoke twice: err = %v, want ErrNotFound", err)
	}
}

func TestInvitesOfAFormerOwnerStopWorking(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob, carol, dave := f.user("Alice"), f.user("Bob"), f.user("Carol"), f.user("Dave")
	foyer := f.shared("Foyer", alice, bob, carol)
	if err := f.store.Promote(ctx, alice, foyer, bob); err != nil {
		t.Fatal(err)
	}
	removed, err := f.store.CreateInvite(ctx, bob, foyer)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Promote(ctx, alice, foyer, carol); err != nil {
		t.Fatal(err)
	}
	left, err := f.store.CreateInvite(ctx, carol, foyer)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.RemoveMember(ctx, alice, foyer, bob); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Leave(ctx, carol, foyer); err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{"removed owner": removed, "owner who left": left} {
		if _, err := f.store.Invite(ctx, dave, token); !errors.Is(err, ErrInvalidInvite) {
			t.Errorf("preview of a link of a %s: err = %v, want ErrInvalidInvite", name, err)
		}
		if _, err := f.store.Join(ctx, dave, token); !errors.Is(err, ErrInvalidInvite) {
			t.Errorf("link of a %s: err = %v, want ErrInvalidInvite", name, err)
		}
	}
	if pending, err := f.store.Invites(ctx, alice, foyer); err != nil || len(pending) != 0 {
		t.Errorf("pending invites = %+v, %v; want none", pending, err)
	}
}

func TestOnlyOwnersManage(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob, carol := f.user("Alice"), f.user("Bob"), f.user("Carol")
	foyer := f.shared("Foyer", alice, bob, carol)
	outsider := f.user("Eve")

	for name, call := range map[string]func(user int64) error{
		"invite": func(u int64) error { _, err := f.store.CreateInvite(ctx, u, foyer); return err },
		"list invites": func(u int64) error {
			_, err := f.store.Invites(ctx, u, foyer)
			return err
		},
		"remove":  func(u int64) error { return f.store.RemoveMember(ctx, u, foyer, carol) },
		"promote": func(u int64) error { return f.store.Promote(ctx, u, foyer, carol) },
	} {
		if err := call(bob); !errors.Is(err, ErrNotOwner) {
			t.Errorf("%s by a member: err = %v, want ErrNotOwner", name, err)
		}
		if err := call(outsider); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s by a non-member: err = %v, want ErrNotFound", name, err)
		}
	}
	if _, err := f.store.Leave(ctx, outsider, foyer); !errors.Is(err, ErrNotFound) {
		t.Errorf("leave by a non-member: err = %v, want ErrNotFound", err)
	}
	if got := f.roles(alice, foyer); !slices.Equal(got, []string{"Alice:owner", "Bob:member", "Carol:member"}) {
		t.Errorf("members = %v, want them unchanged", got)
	}
}

func TestPromoteAndRemove(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob, carol := f.user("Alice"), f.user("Bob"), f.user("Carol")
	foyer := f.shared("Foyer", alice, bob, carol)

	if err := f.store.Promote(ctx, alice, foyer, bob); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Promote(ctx, alice, foyer, bob); err != nil {
		t.Errorf("promote an owner: %v, want no change", err)
	}
	if got := f.roles(alice, foyer); !slices.Equal(got, []string{"Alice:owner", "Bob:owner", "Carol:member"}) {
		t.Errorf("members = %v", got)
	}
	// The new owner manages too, other owners included.
	if err := f.store.RemoveMember(ctx, bob, foyer, alice); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RemoveMember(ctx, bob, foyer, carol); err != nil {
		t.Fatal(err)
	}
	if got := f.roles(bob, foyer); !slices.Equal(got, []string{"Bob:owner"}) {
		t.Errorf("members = %v", got)
	}
	if _, err := f.store.Get(ctx, alice, foyer); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed owner reads the wallet: err = %v, want ErrNotFound", err)
	}
	if err := f.store.RemoveMember(ctx, bob, foyer, bob); !errors.Is(err, ErrNotFound) {
		t.Errorf("remove oneself: err = %v, want ErrNotFound", err)
	}
	if err := f.store.RemoveMember(ctx, bob, foyer, carol); !errors.Is(err, ErrNotFound) {
		t.Errorf("remove a former member: err = %v, want ErrNotFound", err)
	}
	if err := f.store.Promote(ctx, bob, foyer, carol); !errors.Is(err, ErrNotFound) {
		t.Errorf("promote a former member: err = %v, want ErrNotFound", err)
	}
}

func TestDemote(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob, carol := f.user("Alice"), f.user("Bob"), f.user("Carol")
	foyer := f.shared("Foyer", alice, bob, carol)

	if err := f.store.Demote(ctx, alice, foyer, alice); !errors.Is(err, ErrLastOwner) {
		t.Errorf("last owner demotes themselves: err = %v, want ErrLastOwner", err)
	}
	if err := f.store.Demote(ctx, alice, foyer, bob); err != nil {
		t.Errorf("demote a member: %v, want no change", err)
	}
	if err := f.store.Promote(ctx, alice, foyer, bob); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Demote(ctx, carol, foyer, bob); !errors.Is(err, ErrNotOwner) {
		t.Errorf("demote by a member: err = %v, want ErrNotOwner", err)
	}
	if err := f.store.Demote(ctx, bob, foyer, alice); err != nil {
		t.Fatal(err)
	}
	if got := f.roles(bob, foyer); !slices.Equal(got, []string{"Bob:owner", "Alice:member", "Carol:member"}) {
		t.Errorf("members = %v", got)
	}
	if err := f.store.Demote(ctx, bob, foyer, bob); !errors.Is(err, ErrLastOwner) {
		t.Errorf("new last owner demotes themselves: err = %v, want ErrLastOwner", err)
	}
	if err := f.store.Demote(ctx, bob, foyer, 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("demote a non-member: err = %v, want ErrNotFound", err)
	}
}

func TestDelete(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob, eve := f.user("Alice"), f.user("Bob"), f.user("Eve")
	foyer := f.shared("Foyer", alice, bob)
	if _, err := f.store.CreateInvite(ctx, alice, foyer); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Delete(ctx, eve, foyer); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete by a non-member: err = %v, want ErrNotFound", err)
	}
	if err := f.store.Delete(ctx, bob, foyer); !errors.Is(err, ErrNotOwner) {
		t.Errorf("delete by a member: err = %v, want ErrNotOwner", err)
	}
	if err := f.store.Deletable(ctx, bob, foyer); err != nil {
		t.Errorf("Deletable of an empty wallet: %v", err)
	}
	if err := f.store.Deletable(ctx, eve, foyer); !errors.Is(err, ErrNotFound) {
		t.Errorf("Deletable for a non-member: err = %v, want ErrNotFound", err)
	}
	if err := f.store.Delete(ctx, alice, foyer); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM wallets WHERE id = $1)
    + (SELECT count(*) FROM wallet_members WHERE wallet_id = $1) + (SELECT count(*) FROM wallet_invites)`, foyer).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows left of the deleted wallet: %d (%v)", n, err)
	}
	wallets, err := f.store.List(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Delete(ctx, alice, wallets[0].ID); !errors.Is(err, ErrPersonal) {
		t.Errorf("delete a personal wallet: err = %v, want ErrPersonal", err)
	}
}

func TestLeave(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, bob := f.user("Alice"), f.user("Bob")
	foyer := f.shared("Foyer", alice, bob)

	if _, err := f.store.Leave(ctx, alice, foyer); !errors.Is(err, ErrLastOwner) {
		t.Errorf("last owner leaves: err = %v, want ErrLastOwner", err)
	}
	if deleted, err := f.store.Leave(ctx, bob, foyer); err != nil || deleted {
		t.Fatalf("member leaves: deleted %v, %v", deleted, err)
	}
	if _, err := f.store.Get(ctx, bob, foyer); !errors.Is(err, ErrNotFound) {
		t.Errorf("Bob reads the wallet he left: err = %v, want ErrNotFound", err)
	}
	// The last member deletes the wallet, and its invites.
	if _, err := f.store.CreateInvite(ctx, alice, foyer); err != nil {
		t.Fatal(err)
	}
	if deleted, err := f.store.Leave(ctx, alice, foyer); err != nil || !deleted {
		t.Fatalf("last member leaves: deleted %v, %v", deleted, err)
	}
	var n int
	if err := f.db.QueryRowContext(ctx,
		"SELECT (SELECT count(*) FROM wallets WHERE id = $1) + (SELECT count(*) FROM wallet_invites)", foyer).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows left of the deleted wallet: %d (%v)", n, err)
	}
}

func TestPersonalWalletIsNotShared(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice := f.user("Alice")
	wallets, err := f.store.List(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	personal := wallets[0].ID
	if _, err := f.store.CreateInvite(ctx, alice, personal); !errors.Is(err, ErrPersonal) {
		t.Errorf("invite to a personal wallet: err = %v, want ErrPersonal", err)
	}
	if _, err := f.store.Leave(ctx, alice, personal); !errors.Is(err, ErrPersonal) {
		t.Errorf("leave a personal wallet: err = %v, want ErrPersonal", err)
	}
	// Even an invite written to the database directly does not open it.
	if _, err := f.db.ExecContext(ctx,
		"INSERT INTO wallet_invites (token_hash, wallet_id, expires_at) VALUES ($1, $2, $3)",
		hashToken("forged"), personal, f.now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	bob := f.user("Bob")
	if _, err := f.store.Join(ctx, bob, "forged"); !errors.Is(err, ErrInvalidInvite) {
		t.Errorf("join a personal wallet: err = %v, want ErrInvalidInvite", err)
	}
}

// TestAWalletWithCardsStays checks deletable: a wallet that holds a card,
// archived or not, is neither deleted nor left by its last member.
func TestAWalletWithCardsStays(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice := f.user("Alice")
	foyer := f.shared("Foyer", alice)
	var card int64
	if err := f.db.QueryRowContext(ctx, `INSERT INTO brands (name, name_key, color) VALUES ('Shop', 'shop', '#000000');
INSERT INTO cards (wallet_id, kind, brand_id, archived_at) VALUES ($1, 'loyalty', (SELECT id FROM brands), $2) RETURNING id`,
		foyer, f.now).Scan(&card); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Deletable(ctx, alice, foyer); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("Deletable = %v, want ErrNotEmpty", err)
	}
	if err := f.store.Delete(ctx, alice, foyer); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("Delete = %v, want ErrNotEmpty", err)
	}
	if _, err := f.store.Leave(ctx, alice, foyer); !errors.Is(err, ErrNotEmpty) {
		t.Errorf("Leave = %v, want ErrNotEmpty", err)
	}
	if _, err := f.store.Get(ctx, alice, foyer); err != nil {
		t.Errorf("the wallet is gone: %v", err)
	}
	if _, err := f.db.ExecContext(ctx, "DELETE FROM cards WHERE id = $1", card); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Delete(ctx, alice, foyer); err != nil {
		t.Errorf("Delete of the emptied wallet: %v", err)
	}
}
