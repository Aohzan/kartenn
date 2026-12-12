package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/card"
	"github.com/Aohzan/kartenn/internal/i18n"
)

// Made-up codes, in the shapes of real gift cards: a 19-digit number and a
// 4-digit PIN.
const (
	testNumber = "1234567890123456789"
	testPIN    = "0042"
)

// giftForm is the card form of a gift card in a wallet.
func giftForm(walletID int64) url.Values {
	return url.Values{
		"kind": {"gift"}, "brand": {"Ikea"}, "face_value": {"30"}, "price_paid": {"27,60"},
		"expires_on": {"2027-11-04"}, "number": {"1234 5678 9012 3456 789"}, "pin": {testPIN},
		"barcode_format": {"code128"}, "wallet": {fmt.Sprint(walletID)},
	}
}

// createCard posts the card form and returns the id of the new card.
func (b *browser) createCard(form url.Values) int64 {
	b.t.Helper()
	rec := b.post("/cards", form)
	var id int64
	if _, err := fmt.Sscanf(rec.Header().Get("Location"), "/cards/%d", &id); rec.Code != http.StatusSeeOther || err != nil {
		b.t.Fatalf("create card: %d to %q\n%s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	return id
}

func TestCreateAndViewACard(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	personal := a.personalID(t, "Alice")

	form := alice.page(fmt.Sprintf("/cards/new?wallet=%d&kind=voucher", personal))
	for _, want := range []string{
		`<title>Nouvelle carte · Kartenn</title>`, `id="kind-voucher" value="voucher" checked`,
		fmt.Sprintf(`value="%d" checked`, personal), `<option value="code128" selected>Code 128</option>`,
		`action="/cards"`, `aria-current="page"><svg`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("new card form without %q:\n%s", want, form)
		}
	}

	id := alice.createCard(giftForm(personal))
	page := alice.page(cardPath(id))
	for _, want := range []string{
		"<title>Ikea · Kartenn</title>", "•••• 6789", "30,00\u00a0€", "restants sur 30,00\u00a0€ · Carte cadeau",
		"27,60\u00a0€", "8\u00a0%", "Expire le 04/11/2027", "dans 338 j", "Personnel", "Ajoutée par Alice le 01/12/2026.",
		fmt.Sprintf(`action="/cards/%d/archive"`, id), fmt.Sprintf(`href="/cards/%d/delete"`, id),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("card page without %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, testNumber) || strings.Contains(page, "1234 5678") || strings.Contains(page, testPIN) {
		t.Errorf("the card page shows the codes:\n%s", page)
	}

	home := alice.page("/")
	for _, want := range []string{"30,00\u00a0€", "1 carte", "2,40\u00a0€ économisés", fmt.Sprintf(`href="/cards/%d"`, id), "Expire dans 338 jours"} {
		if !strings.Contains(home, want) {
			t.Errorf("home without %q:\n%s", want, home)
		}
	}
	if strings.Contains(home, testNumber) || strings.Contains(home, testPIN) {
		t.Errorf("home shows the codes:\n%s", home)
	}

	// The edit form holds the codes, for the members.
	edit := alice.page(cardPath(id) + "/edit")
	for _, want := range []string{`value="` + testNumber + `"`, `value="` + testPIN + `"`, `name="version" value="1"`, `value="27.60"`, `value="2027-11-04"`} {
		if !strings.Contains(edit, want) {
			t.Errorf("edit form without %q:\n%s", want, edit)
		}
	}
}

func TestCardFormErrors(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	personal := a.personalID(t, "Alice")
	for name, c := range map[string]struct {
		field, value, want string
	}{
		"brand":       {"brand", " ", "Donnez une enseigne"},
		"face value":  {"face_value", "12,345", "Donnez un montant positif"},
		"no value":    {"face_value", "", "Donnez un montant positif"},
		"price":       {"price_paid", "-3", "Donnez un montant, comme 47,50"},
		"date":        {"expires_on", "04/11/2027", "Donnez une date"},
		"EAN-13":      {"barcode_format", "ean13", "Cette valeur ne peut pas être dessinée"},
		"format":      {"barcode_format", "code11", "Choisissez un format"},
		"wallet":      {"wallet", "x", "Choisissez un de vos portefeuilles"},
		"kind":        {"kind", "coupon", "Choisissez carte cadeau"},
		"long number": {"number", strings.Repeat("9", 65), "Le numéro a 64 caractères au plus"},
	} {
		form := giftForm(personal)
		form.Set(c.field, c.value)
		rec := alice.post("/cards", form)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) ||
			!strings.Contains(rec.Body.String(), "Certains champs sont à corriger") {
			t.Errorf("%s: %d\n%s", name, rec.Code, rec.Body)
		}
		// The form keeps what was typed.
		if !strings.Contains(rec.Body.String(), `value="Ikea"`) && c.field != "brand" {
			t.Errorf("%s: the form lost the brand", name)
		}
	}
	var n int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM cards").Scan(&n); err != nil || n != 0 {
		t.Errorf("cards = %d (%v), want none", n, err)
	}
	// A loyalty card ignores the value fields, and needs its number.
	form := giftForm(personal)
	form.Set("kind", "loyalty")
	form.Set("face_value", "abc")
	id := alice.createCard(form)
	if page := alice.page(cardPath(id)); !strings.Contains(page, "Carte de fidélité") || strings.Contains(page, "Remise") {
		t.Errorf("loyalty card page:\n%s", page)
	}
	form.Set("number", "")
	if rec := alice.post("/cards", form); !strings.Contains(rec.Body.String(), "Une carte de fidélité a besoin de son numéro") {
		t.Errorf("loyalty card without number: %d\n%s", rec.Code, rec.Body)
	}
}

func TestEditACard(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	foyer := alice.createWallet("Foyer")
	bob.join(alice.invite(foyer))
	id := alice.createCard(giftForm(a.personalID(t, "Alice")))

	// Alice moves the card to Foyer: Bob sees it.
	form := giftForm(foyer)
	form.Set("brand", "IKEA Rennes")
	form.Set("kind", "voucher") // ignored: a card keeps its kind
	form.Set("version", "1")
	mustSee(t, alice.post(cardPath(id), form), cardPath(id))
	page := bob.page(cardPath(id))
	if !strings.Contains(page, "IKEA Rennes") || !strings.Contains(page, "Carte cadeau") || !strings.Contains(page, "Foyer") {
		t.Errorf("Bob's view of the moved card:\n%s", page)
	}

	// Bob saves a form opened before Alice's change: a conflict.
	form.Set("brand", "Ikea Cesson")
	rec := bob.post(cardPath(id), form)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Un autre membre a modifié cette carte") ||
		!strings.Contains(rec.Body.String(), `name="version" value="2"`) || !strings.Contains(rec.Body.String(), `value="Ikea Cesson"`) {
		t.Errorf("conflict: %d\n%s", rec.Code, rec.Body)
	}
	// Saving again overwrites knowingly.
	form.Set("version", "2")
	mustSee(t, bob.post(cardPath(id), form), cardPath(id))
	if page := alice.page(cardPath(id)); !strings.Contains(page, "Ikea Cesson") {
		t.Errorf("after the second save:\n%s", page)
	}
}

func TestOnlyTheCreatorAndOwnersMoveACard(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	foyer := alice.createWallet("Foyer")
	bob.join(alice.invite(foyer))
	id := alice.createCard(giftForm(foyer))
	bobPersonal := a.personalID(t, "Bob")

	// Bob's form offers the card's wallet only.
	form := bob.page(cardPath(id) + "/edit")
	if !strings.Contains(form, fmt.Sprintf(`id="wallet-%d"`, foyer)) || strings.Contains(form, fmt.Sprintf(`id="wallet-%d"`, bobPersonal)) {
		t.Errorf("Bob's edit form offers other wallets:\n%s", form)
	}
	if form := alice.page(cardPath(id) + "/edit"); !strings.Contains(form, fmt.Sprintf(`id="wallet-%d"`, a.personalID(t, "Alice"))) {
		t.Errorf("Alice's edit form does not offer her wallets:\n%s", form)
	}
	edit := giftForm(bobPersonal)
	edit.Set("version", "1")
	rec := bob.post(cardPath(id), edit)
	if body := rec.Body.String(); rec.Code != http.StatusBadRequest || !strings.Contains(body, `id="wallet-error"`) ||
		!strings.Contains(body, `aria-describedby="wallet-error"`) || !strings.Contains(body, "Seuls la personne qui a ajouté la carte") {
		t.Errorf("Bob moves the card: %d\n%s", rec.Code, body)
	}
}

func TestExpiryOnTheHomePage(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	form := giftForm(a.personalID(t, "Alice"))
	form.Set("expires_on", "2026-12-01")
	id := alice.createCard(form)
	if home := alice.page("/"); !strings.Contains(home, "Expire aujourd’hui") {
		t.Errorf("home without the expiry of today:\n%s", home)
	}
	if page := alice.page(cardPath(id)); !strings.Contains(page, `aria-label="Solde : 30,00`+"\u00a0"+`€ sur 30,00`) {
		t.Errorf("card page without the progress label:\n%s", page)
	}
	form.Set("expires_on", "1999-12-31")
	if rec := alice.post("/cards", form); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `id="expires_on-error"`) {
		t.Errorf("expiry in 1999: %d\n%s", rec.Code, rec.Body)
	}
}

func TestArchiveAndDeleteACard(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	foyer := alice.createWallet("Foyer")
	bob.join(alice.invite(foyer))
	byAlice := alice.createCard(giftForm(foyer))

	// Any member archives; the card leaves the home page for the archived one.
	mustSee(t, bob.post(cardPath(byAlice)+"/archive", nil), cardPath(byAlice))
	if home := alice.page("/"); strings.Contains(home, cardPath(byAlice)) {
		t.Errorf("home lists the archived card:\n%s", home)
	}
	if page := alice.page("/?archived=1"); !strings.Contains(page, cardPath(byAlice)) || !strings.Contains(page, "Cartes archivées") {
		t.Errorf("archived cards:\n%s", page)
	}
	if page := alice.page(cardPath(byAlice)); !strings.Contains(page, "Carte archivée le 01/12/2026.") || !strings.Contains(page, "/unarchive") {
		t.Errorf("archived card page:\n%s", page)
	}

	// A wallet that holds a card, even archived, is not deleted.
	if page := alice.page(fmt.Sprintf("/wallets/%d/delete", foyer)); !strings.Contains(page, "Ce portefeuille contient des cartes") {
		t.Errorf("delete page of a wallet with cards:\n%s", page)
	}
	mustSee(t, alice.post(fmt.Sprintf("/wallets/%d/delete", foyer), nil), fmt.Sprintf("/wallets/%d?error=not_empty", foyer))

	mustSee(t, bob.post(cardPath(byAlice)+"/unarchive", nil), cardPath(byAlice))
	if home := alice.page("/"); !strings.Contains(home, cardPath(byAlice)) {
		t.Errorf("home without the unarchived card:\n%s", home)
	}

	// Deleting is for the creator and the owners.
	if page := bob.page(cardPath(byAlice)); strings.Contains(page, "/delete") {
		t.Errorf("Bob is offered to delete Alice's card:\n%s", page)
	}
	byBob := bob.createCard(giftForm(foyer))
	if page := bob.page(cardPath(byBob) + "/delete"); !strings.Contains(page, "Supprimer la carte Ikea ?") {
		t.Errorf("delete page:\n%s", page)
	}
	mustSee(t, bob.post(cardPath(byBob)+"/delete", nil), "/")
	mustSee(t, alice.post(cardPath(byAlice)+"/delete", nil), "/")
	var n int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM cards").Scan(&n); err != nil || n != 0 {
		t.Errorf("cards = %d (%v), want none", n, err)
	}
	if rec := alice.do(http.MethodGet, cardPath(byAlice), nil); rec.Code != http.StatusNotFound {
		t.Errorf("deleted card: %d, want 404", rec.Code)
	}
	mustSee(t, alice.post(fmt.Sprintf("/wallets/%d/delete", foyer), nil), "/wallets")
}

func TestDuplicateNumbers(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	eve := a.loginAs(t, "Eve")
	personal := a.personalID(t, "Alice")
	first := alice.createCard(giftForm(personal))
	if page := alice.page(cardPath(first)); strings.Contains(page, "même numéro") {
		t.Errorf("a single card is a duplicate:\n%s", page)
	}
	form := giftForm(personal)
	form.Set("number", "1234-5678-9012-3456-789")
	second := alice.createCard(form)
	page := alice.page(cardPath(second))
	if !strings.Contains(page, "1 autre carte porte le même numéro") || !strings.Contains(page, fmt.Sprintf(`href="/cards/%d"`, first)) {
		t.Errorf("duplicate warning:\n%s", page)
	}
	// Eve's card with the same number tells nothing about Alice's.
	evesCard := eve.createCard(giftForm(a.personalID(t, "Eve")))
	if page := eve.page(cardPath(evesCard)); strings.Contains(page, "même numéro") {
		t.Errorf("Eve learns about Alice's cards:\n%s", page)
	}
}

func TestCardsWithoutEncryptionKey(t *testing.T) {
	a := newApp(t, appOptions{noKey: true})
	alice := a.browser(t)
	alice.mustLogin()
	rec := alice.do(http.MethodGet, "/cards/new", nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "KARTENN_ENCRYPTION_KEY") ||
		strings.Contains(rec.Body.String(), `action="/cards"`) {
		t.Errorf("new card without key: %d\n%s", rec.Code, rec.Body)
	}
	if rec := alice.post("/cards", giftForm(a.personalID(t, "Alice"))); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("create without key: %d, want 503", rec.Code)
	}
}

// cardRequest is a request of a card route.
type cardRequest struct{ method, target string }

// cardRoutes are the routes of a card, without the form ones.
func cardRoutes(id int64) []cardRequest {
	p := cardPath(id)
	return []cardRequest{
		{http.MethodGet, p},
		{http.MethodGet, p + "/edit"},
		{http.MethodGet, p + "/delete"},
		{http.MethodPost, p + "/archive"},
		{http.MethodPost, p + "/unarchive"},
		{http.MethodPost, p + "/delete"},
	}
}

func send(b *browser, r cardRequest, form url.Values) *httptest.ResponseRecorder {
	if r.method == http.MethodPost {
		return b.post(r.target, form)
	}
	return b.do(r.method, r.target, nil)
}

// TestCardAuthorization checks every card route: a non-member of the
// card's wallet gets 404, as for a card that does not exist; nothing
// changes.
func TestCardAuthorization(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob, eve := a.loginAs(t, "Bob"), a.loginAs(t, "Eve")
	foyer := alice.createWallet("Foyer")
	bob.join(alice.invite(foyer))
	id := alice.createCard(giftForm(foyer))
	evePersonal := a.personalID(t, "Eve")

	edit := giftForm(foyer)
	edit.Set("version", "1")
	routes := append(cardRoutes(id), cardRequest{http.MethodPost, cardPath(id)})
	for _, r := range routes {
		if rec := send(eve, r, edit); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Page introuvable") {
			t.Errorf("non-member %s %s: %d, want 404", r.method, r.target, rec.Code)
		}
	}
	// Nor can Eve add a card to Foyer, or move Alice's card to her wallet.
	if rec := eve.post("/cards", giftForm(foyer)); rec.Code != http.StatusNotFound {
		t.Errorf("non-member creates a card in the wallet: %d, want 404", rec.Code)
	}
	if rec := alice.post(cardPath(id), giftForm(evePersonal)); rec.Code != http.StatusNotFound {
		t.Errorf("move to another's wallet: %d, want 404", rec.Code)
	}
	// A member who did not create the card does not delete it.
	for _, r := range []cardRequest{{http.MethodGet, cardPath(id) + "/delete"}, {http.MethodPost, cardPath(id) + "/delete"}} {
		if rec := send(bob, r, nil); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Suppression réservée") {
			t.Errorf("member %s %s: %d, want 403", r.method, r.target, rec.Code)
		}
	}
	var version int
	var walletID int64
	if err := a.db.QueryRowContext(t.Context(), "SELECT version, wallet_id FROM cards WHERE id = $1", id).Scan(&version, &walletID); err != nil ||
		version != 1 || walletID != foyer {
		t.Errorf("the card changed: version %d, wallet %d (%v)", version, walletID, err)
	}
	// Unknown and malformed ids are not found either.
	for _, target := range []string{"/cards/9999", "/cards/0", "/cards/abc", "/cards/01", "/cards/9999/edit"} {
		if rec := alice.do(http.MethodGet, target, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", target, rec.Code)
		}
	}
	// Anonymous requests go to the login page; cross-site ones are refused.
	anonymous := a.browser(t)
	for _, r := range append(routes, cardRequest{http.MethodGet, "/cards/new"}, cardRequest{http.MethodPost, "/cards"}) {
		if rec := send(anonymous, r, nil); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Errorf("anonymous %s %s: %d to %q", r.method, r.target, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := alice.do(http.MethodPost, cardPath(id)+"/delete", http.Header{"Sec-Fetch-Site": {"cross-site"}}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site delete: %d, want 403", rec.Code)
	}
}

func TestCardPagesHaveNoInlineScriptOrStyle(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createCard(giftForm(a.personalID(t, "Alice")))
	pages := map[string]string{
		"home":   alice.page("/"),
		"card":   alice.page(cardPath(id)),
		"new":    alice.page("/cards/new"),
		"edit":   alice.page(cardPath(id) + "/edit"),
		"delete": alice.page(cardPath(id) + "/delete"),
	}
	for name, body := range pages {
		for _, bad := range []string{"<script>", "<style", " style=", " onclick=", " onload="} {
			if strings.Contains(body, bad) {
				t.Errorf("%s page contains %q, which the CSP blocks", name, bad)
			}
		}
	}
}

func TestCardPagesAreTranslated(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createCard(giftForm(a.personalID(t, "Alice")))
	en := http.Header{"Accept-Language": {"en"}}
	rec := alice.do(http.MethodGet, cardPath(id), en)
	for _, want := range []string{"left of €30.00 · Gift card", "€27.60", "8%", "Expires on 4 Nov 2027", "in 338 days", "Added by Alice on 1 Dec 2026."} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("English card page without %q:\n%s", want, rec.Body)
		}
	}
	rec = alice.do(http.MethodGet, "/", en)
	if !strings.Contains(rec.Body.String(), "€2.40 saved") || !strings.Contains(rec.Body.String(), "1 card") {
		t.Errorf("English home:\n%s", rec.Body)
	}
}

// TestCardMessagesAreKnown checks the catalog keys that the code or a
// template computes.
func TestCardMessagesAreKnown(t *testing.T) {
	b, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{cardDeletePage.Title, cardDeletePage.Text, "cards.invalid.wallet", "cards.invalid.expires_on"}
	for _, p := range card.Problems {
		keys = append(keys, "cards.invalid."+p)
	}
	for _, k := range card.Kinds {
		keys = append(keys, "cards.kind."+string(k))
	}
	for _, f := range barcode.Formats {
		keys = append(keys, "barcode."+string(f))
	}
	for _, key := range keys {
		for _, lang := range b.Langs() {
			if !b.Locale(lang).Has(key) {
				t.Errorf("key %q is missing from the %s catalog", key, lang)
			}
		}
	}
}

func TestParseAmount(t *testing.T) {
	for s, want := range map[string]int64{
		"25": 2500, "25,5": 2550, "25.50": 2550, " 1 234,56 € ": 123456, "0,05": 5, ",5": 50, "0": 0,
		"12,": 1200, "12.": 1200,
	} {
		if got, ok := parseAmount(s); !ok || got != want {
			t.Errorf("parseAmount(%q) = %d, %v; want %d", s, got, ok, want)
		}
	}
	for _, s := range []string{"", ",", ".", "abc", "1,234", "1.2.3", "-5", "1e3", "9999999999", "1.234,50", "1,234.50"} {
		if got, ok := parseAmount(s); ok {
			t.Errorf("parseAmount(%q) = %d, want an error", s, got)
		}
	}
	if formatAmount(2760) != "27.60" || formatAmount(3000) != "30" {
		t.Error("formatAmount")
	}
	if groupCode(testNumber) != "1234 5678 9012 3456 789" || groupCode("") != "" {
		t.Errorf("groupCode = %q", groupCode(testNumber))
	}
}
