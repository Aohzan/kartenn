package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/i18n"
)

var inviteToken = regexp.MustCompile(`http://localhost:8080/invites/([A-Z2-7]{26})`)

// loginAs logs a new browser in as another user of the provider: Alice is
// the provider's default user.
func (a *app) loginAs(t *testing.T, name string) *browser {
	t.Helper()
	claims := func(c map[string]any) {
		c["sub"] = "sub-" + name
		c["name"] = name
		c["email"] = strings.ToLower(name) + "@example.org"
	}
	a.provider.SetClaims(claims)
	a.provider.SetUserInfo(claims)
	defer a.provider.SetClaims(nil)
	defer a.provider.SetUserInfo(nil)
	b := a.browser(t)
	b.mustLogin()
	return b
}

// post sends a form, as a page of the app does.
func (b *browser) post(target string, form url.Values) *httptest.ResponseRecorder {
	b.t.Helper()
	req := httptest.NewRequestWithContext(b.t.Context(), http.MethodPost, target, strings.NewReader(form.Encode()))
	return b.send(req, http.Header{
		"Content-Type":   {"application/x-www-form-urlencoded"},
		"Sec-Fetch-Site": {"same-origin"},
	})
}

// page gets a page that must answer 200, and returns its body.
func (b *browser) page(target string) string {
	b.t.Helper()
	rec := b.do(http.MethodGet, target, nil)
	if rec.Code != http.StatusOK {
		b.t.Fatalf("GET %s: %d\n%s", target, rec.Code, rec.Body)
	}
	return rec.Body.String()
}

// mustSee checks a redirection to target.
func mustSee(t *testing.T, rec *httptest.ResponseRecorder, target string) {
	t.Helper()
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != target {
		t.Fatalf("got %d to %q, want a redirection to %q\n%s", rec.Code, rec.Header().Get("Location"), target, rec.Body)
	}
}

func (a *app) userID(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := a.db.QueryRowContext(t.Context(), "SELECT id FROM users WHERE name = $1", name).Scan(&id); err != nil {
		t.Fatalf("user %q: %v", name, err)
	}
	return id
}

// personalID returns the id of the personal wallet of a user.
func (a *app) personalID(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := a.db.QueryRowContext(t.Context(),
		"SELECT w.id FROM wallets w JOIN users u ON u.id = w.created_by WHERE w.personal AND u.name = $1", name).Scan(&id); err != nil {
		t.Fatalf("personal wallet of %q: %v", name, err)
	}
	return id
}

// roles returns the members of a wallet as name:role, from the database.
func (a *app) roles(t *testing.T, walletID int64) string {
	t.Helper()
	rows, err := a.db.QueryContext(t.Context(), `SELECT u.name, m.role FROM wallet_members m JOIN users u ON u.id = m.user_id
WHERE m.wallet_id = $1 ORDER BY u.name`, walletID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var name, role string
		if err := rows.Scan(&name, &role); err != nil {
			t.Fatal(err)
		}
		out = append(out, name+":"+role)
	}
	return strings.Join(out, " ")
}

// createWallet creates a shared wallet through the form and returns its id.
func (b *browser) createWallet(name string) int64 {
	b.t.Helper()
	rec := b.post("/wallets", url.Values{"name": {name}})
	var id int64
	if _, err := fmt.Sscanf(rec.Header().Get("Location"), "/wallets/%d", &id); rec.Code != http.StatusSeeOther || err != nil {
		b.t.Fatalf("create wallet: %d to %q\n%s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	return id
}

// invite creates an invite link of a wallet and returns its token.
func (b *browser) invite(walletID int64) string {
	b.t.Helper()
	m := inviteToken.FindStringSubmatch(b.inviteCreated(walletID))
	if m == nil {
		b.t.Fatal("no invite link on the wallet page")
	}
	return m[1]
}

// inviteCreated creates an invite link of a wallet, follows the redirect
// and returns the wallet page that shows the link.
func (b *browser) inviteCreated(walletID int64) string {
	b.t.Helper()
	path := fmt.Sprintf("/wallets/%d", walletID)
	mustSee(b.t, b.post(path+"/invites", nil), path)
	return b.page(path)
}

// join opens an invite link and joins its wallet.
func (b *browser) join(token string) {
	b.t.Helper()
	b.page("/invites/" + token)
	rec := b.post("/invites/"+token, nil)
	if rec.Code != http.StatusSeeOther {
		b.t.Fatalf("join: %d\n%s", rec.Code, rec.Body)
	}
}

func TestPersonalWalletAtFirstLogin(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	alice.mustLogin()
	var n int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM wallets WHERE personal").Scan(&n); err != nil || n != 1 {
		t.Fatalf("personal wallets = %d (%v), want one after two logins", n, err)
	}
	page := alice.page("/wallets")
	for _, want := range []string{"<title>Partage · Kartenn</title>", "Personnel", "Vous seul", "Aucun portefeuille partagé", `aria-current="page">Partage</a>`} {
		if !strings.Contains(page, want) {
			t.Errorf("sharing page without %q:\n%s", want, page)
		}
	}
	home := alice.page("/")
	if !strings.Contains(home, `<a class="chip" href="/" aria-current="page">Tous</a>`) ||
		!strings.Contains(home, fmt.Sprintf(`href="/?wallet=%d">Personnel</a>`, a.personalID(t, "Alice"))) {
		t.Errorf("home without the wallet filter:\n%s", home)
	}
}

func TestShareAWalletWithAnInviteLink(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	foyer := alice.createWallet("  Foyer ")
	if page := alice.page(fmt.Sprintf("/wallets/%d", foyer)); !strings.Contains(page, `<h2 class="wallet-open-name" id="wallet-`) ||
		!strings.Contains(page, "Alice (vous)") || !strings.Contains(page, "Inviter par lien") {
		t.Fatalf("new wallet page:\n%s", page)
	}
	token := alice.invite(foyer)
	// A refresh shows the link no more, and creates no other one.
	if page := alice.page(fmt.Sprintf("/wallets/%d", foyer)); strings.Contains(page, token) || !strings.Contains(page, "Liens en attente") {
		t.Errorf("the link must be shown once, and listed as pending:\n%s", page)
	}
	var invites int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM wallet_invites").Scan(&invites); err != nil || invites != 1 {
		t.Errorf("invites = %d (%v), want 1", invites, err)
	}

	// Bob opens the link before logging in: the login comes back to it.
	bob := a.browser(t)
	invitePath := "/invites/" + token
	mustSee(t, bob.do(http.MethodGet, invitePath, nil), "/login?next="+url.QueryEscape(invitePath))
	a.provider.SetClaims(func(c map[string]any) { c["sub"], c["name"], c["email"] = "sub-bob", "Bob", "bob@example.org" })
	mustSee(t, bob.login(invitePath), invitePath)
	a.provider.SetClaims(nil)
	page := bob.page(invitePath)
	if !strings.Contains(page, "Invitation de Alice") || !strings.Contains(page, "Rejoindre « Foyer »") ||
		!strings.Contains(page, "Lien valable jusqu’au 08/12/2026.") {
		t.Fatalf("invite page:\n%s", page)
	}
	mustSee(t, bob.post(invitePath, nil), fmt.Sprintf("/wallets/%d", foyer))
	if got := a.roles(t, foyer); got != "Alice:owner Bob:member" {
		t.Errorf("members = %s", got)
	}
	page = bob.page(fmt.Sprintf("/wallets/%d", foyer))
	if !strings.Contains(page, "Bob (vous)") || !strings.Contains(page, "2 membres") || strings.Contains(page, "Inviter par lien") ||
		strings.Contains(page, "/promote") {
		t.Errorf("a member's view of the wallet:\n%s", page)
	}
	if home := bob.page(fmt.Sprintf("/?wallet=%d", foyer)); !strings.Contains(home, fmt.Sprintf(`href="/?wallet=%d" aria-current="page">Foyer</a>`, foyer)) {
		t.Errorf("home filtered on Foyer:\n%s", home)
	}

	// The link is used up.
	carol := a.loginAs(t, "Carol")
	rec := carol.do(http.MethodGet, invitePath, nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Ce lien a déjà servi") {
		t.Errorf("used link: %d\n%s", rec.Code, rec.Body)
	}
	if rec := carol.post(invitePath, nil); rec.Code != http.StatusNotFound {
		t.Errorf("join with a used link: %d, want 404", rec.Code)
	}
	if got := a.roles(t, foyer); got != "Alice:owner Bob:member" {
		t.Errorf("members after a used link = %s", got)
	}
	// A member who opens a link leaves it to the invited person.
	second := alice.invite(foyer)
	if page := bob.page("/invites/" + second); !strings.Contains(page, "Vous êtes déjà membre de « Foyer »") {
		t.Errorf("link opened by a member:\n%s", page)
	}
	carol.join(second)
	if got := a.roles(t, foyer); got != "Alice:owner Bob:member Carol:member" {
		t.Errorf("members = %s", got)
	}
}

func TestManageMembers(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob, carol := a.loginAs(t, "Bob"), a.loginAs(t, "Carol")
	foyer := alice.createWallet("Foyer")
	bob.join(alice.invite(foyer))
	carol.join(alice.invite(foyer))
	path := fmt.Sprintf("/wallets/%d", foyer)
	bobID, carolID := a.userID(t, "Bob"), a.userID(t, "Carol")

	// The last owner must promote someone before leaving.
	mustSee(t, alice.post(path+"/leave", nil), path+"?error=last_owner")
	if page := alice.page(path + "?error=last_owner"); !strings.Contains(page, "Vous êtes le dernier propriétaire") {
		t.Errorf("last owner message missing:\n%s", page)
	}
	if page := alice.page(path + "/leave"); !strings.Contains(page, "dernier propriétaire") || strings.Contains(page, `action="`+path+`/leave"`) {
		t.Errorf("leave page of the last owner:\n%s", page)
	}

	mustSee(t, alice.post(fmt.Sprintf("%s/members/%d/promote", path, bobID), nil), path)
	mustSee(t, bob.post(fmt.Sprintf("%s/members/%d/remove", path, carolID), nil), path)
	if got := a.roles(t, foyer); got != "Alice:owner Bob:owner" {
		t.Fatalf("members = %s", got)
	}
	if rec := carol.do(http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
		t.Errorf("removed member reads the wallet: %d, want 404", rec.Code)
	}

	if page := alice.page(path + "/leave"); !strings.Contains(page, "Quitter « Foyer » ?") || !strings.Contains(page, ">Quitter</button>") {
		t.Errorf("leave page:\n%s", page)
	}
	mustSee(t, alice.post(path+"/leave", nil), "/wallets")
	if got := a.roles(t, foyer); got != "Bob:owner" {
		t.Fatalf("members = %s", got)
	}
	// The last member deletes the wallet.
	if page := bob.page(path + "/leave"); !strings.Contains(page, "le portefeuille sera supprimé") {
		t.Errorf("leave page of the last member:\n%s", page)
	}
	mustSee(t, bob.post(path+"/leave", nil), "/wallets")
	var n int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM wallets WHERE id = $1", foyer).Scan(&n); err != nil || n != 0 {
		t.Errorf("wallet left by its last member: %d rows (%v), want deleted", n, err)
	}
}

func TestDeleteAWallet(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	foyer := alice.createWallet("Foyer")
	bob.join(alice.invite(foyer))
	path := fmt.Sprintf("/wallets/%d", foyer)
	if page := alice.page(path); !strings.Contains(page, `href="`+path+`/delete"`) {
		t.Errorf("owner's wallet page without the delete link:\n%s", page)
	}
	if page := bob.page(path); strings.Contains(page, path+"/delete") {
		t.Errorf("member's wallet page with the delete link:\n%s", page)
	}
	page := alice.page(path + "/delete")
	if !strings.Contains(page, "Supprimer « Foyer » ?") || !strings.Contains(page, "1 autre membre perdra l’accès") ||
		!strings.Contains(page, `action="`+path+`/delete"`) {
		t.Errorf("delete page:\n%s", page)
	}
	mustSee(t, alice.post(path+"/delete", nil), "/wallets")
	for name, b := range map[string]*browser{"owner": alice, "member": bob} {
		if rec := b.do(http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s reads the deleted wallet: %d, want 404", name, rec.Code)
		}
	}
	other := alice.createWallet("Seule")
	if page := alice.page(fmt.Sprintf("/wallets/%d/delete", other)); !strings.Contains(page, "Vous êtes son seul membre") {
		t.Errorf("delete page of a wallet without other member:\n%s", page)
	}
}

func TestDemoteAnOwner(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	foyer := alice.createWallet("Foyer")
	bob.join(alice.invite(foyer))
	path := fmt.Sprintf("/wallets/%d", foyer)
	aliceID, bobID := a.userID(t, "Alice"), a.userID(t, "Bob")

	if page := alice.page(path); strings.Contains(page, "/demote") {
		t.Errorf("the last owner is offered to demote:\n%s", page)
	}
	mustSee(t, alice.post(fmt.Sprintf("%s/members/%d/demote", path, aliceID), nil), path+"?error=last_owner")
	mustSee(t, alice.post(fmt.Sprintf("%s/members/%d/promote", path, bobID), nil), path)
	page := alice.page(path)
	for _, id := range []int64{aliceID, bobID} {
		if !strings.Contains(page, fmt.Sprintf(`action="%s/members/%d/demote"`, path, id)) {
			t.Errorf("no demote button for user %d among two owners:\n%s", id, page)
		}
	}
	mustSee(t, alice.post(fmt.Sprintf("%s/members/%d/demote", path, aliceID), nil), path)
	if got := a.roles(t, foyer); got != "Alice:member Bob:owner" {
		t.Errorf("members = %s", got)
	}
	if rec := alice.post(fmt.Sprintf("%s/members/%d/demote", path, bobID), nil); rec.Code != http.StatusForbidden {
		t.Errorf("a former owner demotes: %d, want 403", rec.Code)
	}
}

func TestInviteCookieShowsTheLinkOnce(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	foyer, parents := alice.createWallet("Foyer"), alice.createWallet("Parents")
	rec := alice.post(fmt.Sprintf("/wallets/%d/invites", foyer), nil)
	c := setCookie(rec, inviteCookie)
	if c == nil || !c.HttpOnly || c.MaxAge != int(inviteCookieTTL.Seconds()) || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("invite cookie = %+v", c)
	}
	// Another wallet's page does not show it, and leaves it.
	if page := alice.page(fmt.Sprintf("/wallets/%d", parents)); inviteToken.MatchString(page) {
		t.Errorf("the link shows on another wallet:\n%s", page)
	}
	if page := alice.page(fmt.Sprintf("/wallets/%d", foyer)); !inviteToken.MatchString(page) {
		t.Errorf("the link is missing:\n%s", page)
	}
	if _, ok := alice.cookies[inviteCookie]; ok {
		t.Error("the invite cookie must be cleared once the link is shown")
	}
}

func TestDatesUseTheTimeZone(t *testing.T) {
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		zone *time.Location
		want string
	}{{nil, "08/12/2026"}, {paris, "09/12/2026"}} {
		a := newApp(t, appOptions{timeZone: tt.zone})
		a.clock.Add(14 * time.Hour) // 23:30 UTC, 00:30 in Paris
		alice := a.browser(t)
		alice.mustLogin()
		foyer := alice.createWallet("Foyer")
		alice.invite(foyer)
		if page := alice.page(fmt.Sprintf("/wallets/%d", foyer)); !strings.Contains(page, "valable jusqu’au "+tt.want) {
			t.Errorf("%v: want the expiry on %s:\n%s", tt.zone, tt.want, page)
		}
	}
}

func TestPeopleWithoutNameShowTheirEmail(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	foyer := alice.createWallet("Foyer")
	token := alice.invite(foyer)
	if _, err := a.db.ExecContext(t.Context(), "UPDATE users SET name = '' WHERE name = 'Alice'"); err != nil {
		t.Fatal(err)
	}
	if page := bob.page("/invites/" + token); !strings.Contains(page, "Invitation de alice@example.org") {
		t.Errorf("invite page without the creator's email:\n%s", page)
	}
	bob.join(token)
	if _, err := a.db.ExecContext(t.Context(), "UPDATE users SET email = NULL WHERE email = 'alice@example.org'"); err != nil {
		t.Fatal(err)
	}
	if page := bob.page(fmt.Sprintf("/wallets/%d", foyer)); !strings.Contains(page, "Sans nom") || strings.Contains(page, ">?<") {
		t.Errorf("member without name nor email:\n%s", page)
	}
}

func TestRevokeAnInvite(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	foyer := alice.createWallet("Foyer")
	token := alice.invite(foyer)
	var inviteID int64
	if err := a.db.QueryRowContext(t.Context(), "SELECT id FROM wallet_invites").Scan(&inviteID); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/wallets/%d", foyer)
	mustSee(t, alice.post(fmt.Sprintf("%s/invites/%d/revoke", path, inviteID), nil), path)
	if page := alice.page(path); strings.Contains(page, "Liens en attente") {
		t.Errorf("revoked link still listed:\n%s", page)
	}
	bob := a.loginAs(t, "Bob")
	if rec := bob.post("/invites/"+token, nil); rec.Code != http.StatusNotFound {
		t.Errorf("revoked link: %d, want 404", rec.Code)
	}
}

// TestWalletAuthorization checks every wallet route: a non-member gets 404,
// as for a wallet that does not exist; a member gets 403 for the actions of
// owners; nothing changes.
func TestWalletAuthorization(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob, eve := a.loginAs(t, "Bob"), a.loginAs(t, "Eve")
	foyer := alice.createWallet("Foyer")
	bob.join(alice.invite(foyer))
	alice.invite(foyer)
	var inviteID int64
	if err := a.db.QueryRowContext(t.Context(), "SELECT id FROM wallet_invites WHERE used_at IS NULL").Scan(&inviteID); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/wallets/%d", foyer)
	aliceID, bobID := a.userID(t, "Alice"), a.userID(t, "Bob")
	alicePersonal := a.personalID(t, "Alice")

	type request struct{ method, target string }
	reads := []request{
		{http.MethodGet, path},
		{http.MethodGet, path + "/leave"},
		{http.MethodGet, path + "/delete"},
		{http.MethodGet, fmt.Sprintf("/?wallet=%d", foyer)},
		{http.MethodGet, fmt.Sprintf("/wallets/%d", alicePersonal)},
	}
	ownerActions := []request{
		{http.MethodPost, path + "/invites"},
		{http.MethodPost, fmt.Sprintf("%s/invites/%d/revoke", path, inviteID)},
		{http.MethodPost, fmt.Sprintf("%s/members/%d/promote", path, bobID)},
		{http.MethodPost, fmt.Sprintf("%s/members/%d/demote", path, aliceID)},
		{http.MethodPost, fmt.Sprintf("%s/members/%d/remove", path, aliceID)},
		{http.MethodPost, path + "/delete"},
	}
	send := func(b *browser, r request) *httptest.ResponseRecorder {
		if r.method == http.MethodPost {
			return b.post(r.target, nil)
		}
		return b.do(r.method, r.target, nil)
	}

	for _, r := range append(append(reads, ownerActions...), request{http.MethodPost, path + "/leave"},
		request{http.MethodPost, fmt.Sprintf("/wallets/%d/invites", alicePersonal)}) {
		if rec := send(eve, r); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Page introuvable") {
			t.Errorf("non-member %s %s: %d, want 404", r.method, r.target, rec.Code)
		}
	}
	for _, r := range append(ownerActions, request{http.MethodGet, path + "/delete"}) {
		if rec := send(bob, r); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Réservé aux propriétaires") {
			t.Errorf("member %s %s: %d, want 403", r.method, r.target, rec.Code)
		}
	}
	// Unknown and malformed ids are not found either.
	for _, target := range []string{"/wallets/9999", "/wallets/0", "/wallets/abc", "/wallets/01", "/?wallet=x", "/?wallet=9999"} {
		if rec := alice.do(http.MethodGet, target, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", target, rec.Code)
		}
	}
	if got := a.roles(t, foyer); got != "Alice:owner Bob:member" {
		t.Errorf("members = %s, want them unchanged", got)
	}
	var pending int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM wallet_invites WHERE used_at IS NULL").Scan(&pending); err != nil || pending != 1 {
		t.Errorf("pending invites = %d (%v), want 1", pending, err)
	}

	// The personal wallet is neither shared nor left, even by its owner.
	for _, r := range []request{
		{http.MethodPost, fmt.Sprintf("/wallets/%d/invites", alicePersonal)},
		{http.MethodGet, fmt.Sprintf("/wallets/%d/leave", alicePersonal)},
		{http.MethodPost, fmt.Sprintf("/wallets/%d/leave", alicePersonal)},
		{http.MethodGet, fmt.Sprintf("/wallets/%d/delete", alicePersonal)},
		{http.MethodPost, fmt.Sprintf("/wallets/%d/delete", alicePersonal)},
	} {
		if rec := send(alice, r); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Portefeuille personnel") {
			t.Errorf("owner %s %s: %d, want 403", r.method, r.target, rec.Code)
		}
	}

	// Anonymous requests go to the login page; cross-site ones are refused.
	anonymous := a.browser(t)
	for _, r := range append(reads, ownerActions...) {
		if rec := send(anonymous, r); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Errorf("anonymous %s %s: %d to %q", r.method, r.target, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := alice.do(http.MethodPost, "/wallets", http.Header{"Sec-Fetch-Site": {"cross-site"}}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site wallet creation: %d, want 403", rec.Code)
	}
}

func TestCreateWalletChecksTheName(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	if page := alice.page("/wallets/new"); !strings.Contains(page, `maxlength="50"`) || !strings.Contains(page, `action="/wallets"`) {
		t.Errorf("new wallet form:\n%s", page)
	}
	for _, name := range []string{"", "   ", strings.Repeat("a", 51), "a\nb"} {
		rec := alice.post("/wallets", url.Values{"name": {name}})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Donnez un nom de 1 à 50 caractères") ||
			!strings.Contains(rec.Body.String(), `aria-invalid="true"`) {
			t.Errorf("name %q: %d\n%s", name, rec.Code, rec.Body)
		}
	}
	var n int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM wallets WHERE NOT personal").Scan(&n); err != nil || n != 0 {
		t.Errorf("shared wallets = %d (%v), want none", n, err)
	}
}

func TestWalletPagesHaveNoInlineScriptOrStyle(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	foyer := alice.createWallet("Foyer")
	bob.join(alice.invite(foyer))
	created := alice.inviteCreated(foyer)
	token := inviteToken.FindStringSubmatch(created)[1]
	pages := map[string]string{
		"invite created": created,
		"wallets":        alice.page("/wallets"),
		"wallet":         alice.page(fmt.Sprintf("/wallets/%d", foyer)),
		"leave":          bob.page(fmt.Sprintf("/wallets/%d/leave", foyer)),
		"delete":         alice.page(fmt.Sprintf("/wallets/%d/delete", foyer)),
		"new":            alice.page("/wallets/new"),
		"invite":         a.loginAs(t, "Carol").page("/invites/" + token),
		"home":           alice.page(fmt.Sprintf("/?wallet=%d", foyer)),
	}
	for name, body := range pages {
		for _, bad := range []string{"<script>", "<style", " style=", " onclick=", " onload="} {
			if strings.Contains(body, bad) {
				t.Errorf("%s page contains %q, which the CSP blocks", name, bad)
			}
		}
	}
	if !strings.Contains(created, `data-copy="invite-url"`) || !regexp.MustCompile(`<script src="/static/[0-9a-f]+/js/copy\.js" defer>`).MatchString(created) {
		t.Errorf("invite page without its copy button:\n%s", created)
	}
}

func TestWalletPagesAreTranslated(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	foyer := alice.createWallet("Foyer")
	en := http.Header{"Accept-Language": {"en"}}
	rec := alice.do(http.MethodGet, fmt.Sprintf("/wallets/%d", foyer), en)
	for _, want := range []string{"<title>Sharing · Kartenn</title>", "Alice (you)", "1 member", "Invite with a link", "valid 7 days"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("English wallet page without %q:\n%s", want, rec.Body)
		}
	}
}

// TestWalletMessagesAreKnown checks the catalog keys that the Go code, not
// a template, chooses.
func TestWalletMessagesAreKnown(t *testing.T) {
	b, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"wallets.new.invalid"}
	for _, key := range walletNotices {
		keys = append(keys, key)
	}
	for _, page := range []errorPage{notOwnerPage, personalPage} {
		keys = append(keys, page.Title, page.Text)
	}
	for _, key := range keys {
		for _, lang := range b.Langs() {
			if !b.Locale(lang).Has(key) {
				t.Errorf("key %q is missing from the %s catalog", key, lang)
			}
		}
	}
}

func TestInitials(t *testing.T) {
	for name, want := range map[string]string{
		"Alice":             "A",
		"alice b.":          "AB",
		"Élodie de Brest":   "ÉD",
		"  ":                "?",
		"alice@example.org": "A",
		"(Bob)":             "?",
	} {
		if got := initials(name); got != want {
			t.Errorf("initials(%q) = %q, want %q", name, got, want)
		}
	}
}
