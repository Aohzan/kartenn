package web

import (
	"bytes"
	"fmt"
	"image/png"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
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
	// The card page shows the codes to the members, for the checkout.
	if !strings.Contains(page, "1234 5678") || !strings.Contains(page, testPIN) {
		t.Errorf("the card page hides the codes:\n%s", page)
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

// cardRoutes are the routes of a card, of its transaction and of its
// attachment, without the form ones.
func cardRoutes(id, transaction, attachment int64) []cardRequest {
	p := cardPath(id)
	return []cardRequest{
		{http.MethodGet, p + "/barcode"},
		{http.MethodGet, fmt.Sprintf("%s/attachments/%d", p, attachment)},
		{http.MethodPost, fmt.Sprintf("%s/attachments/%d/delete", p, attachment)},
		{http.MethodPost, p + "/attachments"},
		{http.MethodGet, p},
		{http.MethodGet, p + "/edit"},
		{http.MethodGet, p + "/delete"},
		{http.MethodGet, p + "/spend"},
		{http.MethodPost, p + "/archive"},
		{http.MethodPost, p + "/unarchive"},
		{http.MethodPost, p + "/transactions"},
		{http.MethodPost, fmt.Sprintf("%s/transactions/%d/delete", p, transaction)},
		{http.MethodPost, p + "/use"},
		{http.MethodPost, p + "/unuse"},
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
	mustSee(t, bob.post(cardPath(id)+"/transactions", url.Values{"amount": {"5"}, "on": {"2026-12-01"}}), cardPath(id))
	transaction := a.transactionID(t, id)
	mustSee(t, bob.upload(cardPath(id)+"/attachments", "e-card.pdf", pdfFile), cardPath(id))
	attachment := a.attachmentID(t, id)

	edit := giftForm(foyer)
	edit.Set("version", "1")
	edit.Set("amount", "1")
	edit.Set("on", "2026-12-01")
	routes := append(cardRoutes(id, transaction, attachment), cardRequest{http.MethodPost, cardPath(id)})
	for _, r := range routes {
		if rec := send(eve, r, edit); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Page introuvable") {
			t.Errorf("non-member %s %s: %d, want 404", r.method, r.target, rec.Code)
		}
	}
	if rec := eve.upload(cardPath(id)+"/attachments", "x.pdf", pdfFile); rec.Code != http.StatusNotFound {
		t.Errorf("non-member uploads a file: %d, want 404", rec.Code)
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
	var (
		version, transactions int
		walletID              int64
	)
	if err := a.db.QueryRowContext(t.Context(), "SELECT version, wallet_id, (SELECT count(*) FROM transactions) FROM cards WHERE id = $1", id).
		Scan(&version, &walletID, &transactions); err != nil || version != 1 || walletID != foyer || transactions != 1 {
		t.Errorf("the card changed: version %d, wallet %d, %d transactions (%v)", version, walletID, transactions, err)
	}
	// A transaction of another card is not found through this one.
	other := alice.createCard(giftForm(foyer))
	if rec := alice.post(fmt.Sprintf("%s/transactions/%d/delete", cardPath(other), transaction), nil); rec.Code != http.StatusNotFound {
		t.Errorf("transaction through another card: %d, want 404", rec.Code)
	}
	for _, r := range []cardRequest{
		{http.MethodGet, fmt.Sprintf("%s/attachments/%d", cardPath(other), attachment)},
		{http.MethodPost, fmt.Sprintf("%s/attachments/%d/delete", cardPath(other), attachment)},
	} {
		if rec := send(alice, r, nil); rec.Code != http.StatusNotFound {
			t.Errorf("attachment through another card, %s %s: %d, want 404", r.method, r.target, rec.Code)
		}
	}
	if got := alice.do(http.MethodGet, fmt.Sprintf("%s/attachments/%d", cardPath(id), attachment), nil); got.Code != http.StatusOK {
		t.Errorf("the attachment is gone: %d", got.Code)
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
		"spend":  alice.page(cardPath(id) + "/spend"),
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
	for _, want := range []string{`aria-label="Card codes"`, "Turn the brightness up", `alt="Code 128 barcode of the card"`, "Amount spent", "Balance: €30.00", "Note or other date"} {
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
	for _, p := range card.SpendProblems {
		keys = append(keys, "spend.invalid."+p)
	}
	for _, key := range spendNotices {
		keys = append(keys, key)
	}
	for _, p := range card.FileProblems {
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

func TestFormatAmount(t *testing.T) {
	if formatAmount(2760) != "27.60" || formatAmount(3000) != "30" {
		t.Error("formatAmount")
	}
	if groupCode(testNumber) != "1234 5678 9012 3456 789" || groupCode("") != "" {
		t.Errorf("groupCode = %q", groupCode(testNumber))
	}
}

// transactionID returns the id of the last transaction of a card.
func (a *app) transactionID(t *testing.T, cardID int64) int64 {
	t.Helper()
	var id int64
	if err := a.db.QueryRowContext(t.Context(), "SELECT max(id) FROM transactions WHERE card_id = $1", cardID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestSpendOnAGiftCard(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createCard(giftForm(a.personalID(t, "Alice")))
	if page := alice.page(cardPath(id)); !strings.Contains(page, fmt.Sprintf(`href="/cards/%d/spend"`, id)) ||
		!strings.Contains(page, "Carte ajoutée") || !strings.Contains(page, "+30,00\u00a0€") {
		t.Errorf("card page without the spending link or the history:\n%s", page)
	}

	form := alice.page(cardPath(id) + "/spend")
	for _, want := range []string{
		"<title>Dépense · Ikea · Kartenn</title>", `data-balance="3000"`, `value="2026-12-01"`, "Solde : 30,00\u00a0€",
		`data-after="Solde après : %s"`, `data-decimal=","`, `placeholder="0,00"`, `<div class="keypad" hidden>`, `data-key="00"`, `/js/keypad.js" defer></script>`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("spending page without %q:\n%s", want, form)
		}
	}

	mustSee(t, alice.post(cardPath(id)+"/transactions", url.Values{"amount": {"17,60"}, "on": {"2026-11-28"}, "note": {"Chaussures de rando"}}), cardPath(id))
	page := alice.page(cardPath(id))
	for _, want := range []string{"12,40\u00a0€", "Chaussures de rando", "28/11/2026 · Alice", "−17,60\u00a0€", `value="1240"`} {
		if !strings.Contains(page, want) {
			t.Errorf("card page without %q:\n%s", want, page)
		}
	}
	if home := alice.page("/"); !strings.Contains(home, "12,40\u00a0€") {
		t.Errorf("home without the balance:\n%s", home)
	}

	for name, form := range map[string]url.Values{
		"no amount":   {"amount": {""}, "on": {"2026-11-28"}},
		"zero":        {"amount": {"0"}, "on": {"2026-11-28"}},
		"bad amount":  {"amount": {"abc"}, "on": {"2026-11-28"}},
		"no date":     {"amount": {"5"}, "on": {""}},
		"long note":   {"amount": {"5"}, "on": {"2026-11-28"}, "note": {strings.Repeat("x", 201)}},
		"bad date":    {"amount": {"5"}, "on": {"28/11/2026"}},
		"early date":  {"amount": {"5"}, "on": {"1999-12-31"}},
		"three cents": {"amount": {"1,234"}, "on": {"2026-11-28"}},
	} {
		if rec := alice.post(cardPath(id)+"/transactions", form); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `class="field-error"`) {
			t.Errorf("%s: %d\n%s", name, rec.Code, rec.Body)
		}
	}

	// More than the balance spends the balance, and the card page says so.
	rec := alice.post(cardPath(id)+"/transactions", url.Values{"amount": {"50"}, "on": {"2026-12-01"}})
	capped := fmt.Sprintf("%s?capped=%d", cardPath(id), a.transactionID(t, id))
	mustSee(t, rec, capped)
	page = alice.page(capped)
	if !strings.Contains(page, "−12,40\u00a0€") || strings.Contains(page, "/spend") || !strings.Contains(page, "seuls 12,40\u00a0€ ont été débités") {
		t.Errorf("spent card page:\n%s", page)
	}
	if page := alice.page(cardPath(id)); strings.Contains(page, "ont été débités") {
		t.Errorf("the card page tells about the capped spending again:\n%s", page)
	}
	if home := alice.page("/"); !strings.Contains(home, "Carte épuisée") || !strings.Contains(home, "stack-card-off") {
		t.Errorf("home without the spent card:\n%s", home)
	}
	if page := alice.page(cardPath(id) + "/spend"); !strings.Contains(page, "Cette carte n’a plus de solde") || strings.Contains(page, "data-keypad") {
		t.Errorf("spending page of a spent card:\n%s", page)
	}
	if rec := alice.post(cardPath(id)+"/transactions", url.Values{"amount": {"1"}, "on": {"2026-12-01"}}); rec.Code != http.StatusConflict {
		t.Errorf("spend a spent card: %d, want 409", rec.Code)
	}

	// Deleting the last spending gives the balance back.
	mustSee(t, alice.post(fmt.Sprintf("%s/transactions/%d/delete", cardPath(id), a.transactionID(t, id)), nil), cardPath(id))
	if page := alice.page(cardPath(id)); !strings.Contains(page, "12,40\u00a0€") || strings.Contains(page, "−12,40") {
		t.Errorf("after deleting the spending:\n%s", page)
	}
	// A face value below the spending is refused.
	edit := giftForm(a.personalID(t, "Alice"))
	edit.Set("face_value", "10")
	edit.Set("version", "1")
	if rec := alice.post(cardPath(id), edit); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "déjà été dépensé") {
		t.Errorf("face value below the spending: %d\n%s", rec.Code, rec.Body)
	}
	transaction := a.transactionID(t, id)
	deleteTransaction := fmt.Sprintf("%s/transactions/%d/delete", cardPath(id), transaction)
	if page := alice.page(cardPath(id)); !strings.Contains(page, `aria-label="Supprimer la dépense de 17,60`+"\u00a0"+`€ du 28/11/2026"`) {
		t.Errorf("delete button without its spending:\n%s", page)
	}
	// An archived card is not spent, and keeps its history.
	mustSee(t, alice.post(cardPath(id)+"/archive", nil), cardPath(id))
	if rec := alice.post(cardPath(id)+"/transactions", url.Values{"amount": {"1"}, "on": {"2026-12-01"}}); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), "désarchivez-la") {
		t.Errorf("spend an archived card: %d\n%s", rec.Code, rec.Body)
	}
	if page := alice.page(cardPath(id)); strings.Contains(page, deleteTransaction) || !strings.Contains(page, "Chaussures de rando") {
		t.Errorf("archived card page offers to delete a spending:\n%s", page)
	}
	if rec := alice.post(deleteTransaction, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Carte archivée") {
		t.Errorf("delete a spending of an archived card: %d\n%s", rec.Code, rec.Body)
	}
	// Its form still edits it.
	alice.page(cardPath(id) + "/edit")
	var version int
	if err := a.db.QueryRowContext(t.Context(), "SELECT version FROM cards WHERE id = $1", id).Scan(&version); err != nil {
		t.Fatal(err)
	}
	edit = giftForm(a.personalID(t, "Alice"))
	edit.Set("brand", "Ikea Rennes")
	edit.Set("version", fmt.Sprint(version))
	mustSee(t, alice.post(cardPath(id), edit), cardPath(id))
	if page := alice.page(cardPath(id)); !strings.Contains(page, "Ikea Rennes") || !strings.Contains(page, "/unarchive") {
		t.Errorf("edited archived card:\n%s", page)
	}
}

func TestUseAVoucher(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	form := giftForm(a.personalID(t, "Alice"))
	form.Set("kind", "voucher")
	form.Set("brand", "Wonderbox")
	form.Set("label", "Séjour pour deux")
	id := alice.createCard(form)
	if page := alice.page(cardPath(id)); !strings.Contains(page, fmt.Sprintf(`action="/cards/%d/use"`, id)) || strings.Contains(page, "/spend") {
		t.Errorf("voucher page:\n%s", page)
	}
	if rec := alice.do(http.MethodGet, cardPath(id)+"/spend", nil); rec.Code != http.StatusNotFound {
		t.Errorf("spending page of a voucher: %d, want 404", rec.Code)
	}
	if rec := alice.post(cardPath(id)+"/transactions", url.Values{"amount": {"1"}, "on": {"2026-12-01"}}); rec.Code != http.StatusNotFound {
		t.Errorf("spend a voucher: %d, want 404", rec.Code)
	}
	mustSee(t, alice.post(cardPath(id)+"/use", nil), cardPath(id))
	if page := alice.page(cardPath(id)); !strings.Contains(page, "utilisé le 01/12/2026") || !strings.Contains(page, "/unuse") {
		t.Errorf("used voucher page:\n%s", page)
	}
	if home := alice.page("/"); !strings.Contains(home, "Bon utilisé") || !strings.Contains(home, "0,00\u00a0€") {
		t.Errorf("home with a used voucher:\n%s", home)
	}
	mustSee(t, alice.post(cardPath(id)+"/unuse", nil), cardPath(id))
	if home := alice.page("/"); strings.Contains(home, "Bon utilisé") || !strings.Contains(home, "30,00\u00a0€") {
		t.Errorf("home with the voucher back:\n%s", home)
	}
	// An archived voucher stays as it is.
	mustSee(t, alice.post(cardPath(id)+"/archive", nil), cardPath(id))
	for _, action := range []string{"/use", "/unuse"} {
		if rec := alice.post(cardPath(id)+action, nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Carte archivée") {
			t.Errorf("%s on an archived voucher: %d", action, rec.Code)
		}
	}
	// Only vouchers are used.
	gift := alice.createCard(giftForm(a.personalID(t, "Alice")))
	if rec := alice.post(cardPath(gift)+"/use", nil); rec.Code != http.StatusNotFound {
		t.Errorf("use a gift card: %d, want 404", rec.Code)
	}
}

// A made-up PDF and PNG: enough for the sniffing.
var (
	pdfFile = []byte("%PDF-1.7\n% made-up e-card\n1 0 obj << >> endobj\ntrailer << >>\n%%EOF\n")
	pngFile = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 2000)...)
)

// upload posts a file as the card page does.
func (b *browser) upload(target, name string, data []byte) *httptest.ResponseRecorder {
	b.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", name)
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		b.t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		b.t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(b.t.Context(), http.MethodPost, target, &body)
	return b.send(req, http.Header{"Content-Type": {mw.FormDataContentType()}, "Sec-Fetch-Site": {"same-origin"}})
}

// attachmentID returns the id of the last attachment of a card.
func (a *app) attachmentID(t *testing.T, cardID int64) int64 {
	t.Helper()
	var id int64
	if err := a.db.QueryRowContext(t.Context(), "SELECT max(id) FROM attachments WHERE card_id = $1", cardID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAttachments(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createCard(giftForm(a.personalID(t, "Alice")))
	page := alice.page(cardPath(id))
	for _, want := range []string{`enctype="multipart/form-data"`, `accept="application/pdf,image/png,image/jpeg,image/webp"`, "10,0\u00a0Mo au plus"} {
		if !strings.Contains(page, want) {
			t.Errorf("card page without %q:\n%s", want, page)
		}
	}

	mustSee(t, alice.upload(cardPath(id)+"/attachments", "Carte à offrir.pdf", pdfFile), cardPath(id))
	pdf := a.attachmentID(t, id)
	mustSee(t, alice.upload(cardPath(id)+"/attachments", "../photo.png", pngFile), cardPath(id))
	png := a.attachmentID(t, id)
	page = alice.page(cardPath(id))
	for _, want := range []string{
		fmt.Sprintf(`href="/cards/%d/attachments/%d" download`, id, pdf), "Carte à offrir.pdf", ">PDF<", "photo.png", ">IMG<", "2\u00a0ko · 01/12/2026",
		fmt.Sprintf(`action="/cards/%d/attachments/%d/delete"`, id, png),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("card page without %q:\n%s", want, page)
		}
	}

	rec := alice.do(http.MethodGet, fmt.Sprintf("%s/attachments/%d", cardPath(id), pdf), nil)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pdfFile) {
		t.Fatalf("download: %d, %d bytes", rec.Code, rec.Body.Len())
	}
	for header, want := range map[string]string{
		"Content-Type":            "application/pdf",
		"Content-Disposition":     "attachment; filename*=utf-8''Carte%20%C3%A0%20offrir.pdf",
		"Content-Length":          strconv.Itoa(len(pdfFile)),
		"Cache-Control":           "no-store",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("download %s = %q, want %q", header, got, want)
		}
	}
	if got := alice.do(http.MethodGet, fmt.Sprintf("%s/attachments/%d", cardPath(id), png), nil).Header().Get("Content-Disposition"); got != `attachment; filename=photo.png` {
		t.Errorf("Content-Disposition of the PNG = %q", got)
	}

	// Refused uploads stay on the card page with the reason.
	for name, tc := range map[string]struct {
		rec    *httptest.ResponseRecorder
		status int
		text   string
	}{
		"html":    {alice.upload(cardPath(id)+"/attachments", "page.pdf", []byte("<!DOCTYPE html><script>alert(1)</script>")), http.StatusBadRequest, "Seuls les PDF"},
		"empty":   {alice.upload(cardPath(id)+"/attachments", "empty.pdf", nil), http.StatusBadRequest, "Choisissez un fichier"},
		"no file": {alice.post(cardPath(id)+"/attachments", url.Values{"file": {"x"}}), http.StatusBadRequest, "Choisissez un fichier"},
		"large":   {alice.upload(cardPath(id)+"/attachments", "big.pdf", append(append([]byte{}, pdfFile...), make([]byte, card.MaxFileSize)...)), http.StatusRequestEntityTooLarge, "trop lourd"},
		"limit":   {alice.upload(cardPath(id)+"/attachments", "big.pdf", append(append([]byte{}, pdfFile...), make([]byte, card.MaxFileSize-len(pdfFile)+1)...)), http.StatusRequestEntityTooLarge, "trop lourd"},
	} {
		if tc.rec.Code != tc.status || !strings.Contains(tc.rec.Body.String(), tc.text) || !strings.Contains(tc.rec.Body.String(), "Carte à offrir.pdf") {
			t.Errorf("%s: %d, want %d with %q\n%s", name, tc.rec.Code, tc.status, tc.text, tc.rec.Body)
		}
	}
	// Exactly the limit passes.
	mustSee(t, alice.upload(cardPath(id)+"/attachments", "max.pdf", append(append([]byte{}, pdfFile...), make([]byte, card.MaxFileSize-len(pdfFile))...)), cardPath(id))

	// Deleting an attachment, then the card, removes them.
	mustSee(t, alice.post(fmt.Sprintf("%s/attachments/%d/delete", cardPath(id), png), nil), cardPath(id))
	if rec := alice.do(http.MethodGet, fmt.Sprintf("%s/attachments/%d", cardPath(id), png), nil); rec.Code != http.StatusNotFound {
		t.Errorf("deleted attachment: %d, want 404", rec.Code)
	}
	mustSee(t, alice.post(cardPath(id)+"/delete", nil), "/")
	if rec := alice.do(http.MethodGet, fmt.Sprintf("%s/attachments/%d", cardPath(id), pdf), nil); rec.Code != http.StatusNotFound {
		t.Errorf("attachment of a deleted card: %d, want 404", rec.Code)
	}
	var left int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM attachments").Scan(&left); err != nil || left != 0 {
		t.Errorf("attachments left: %d, %v", left, err)
	}
}

func TestAttachmentsAreBounded(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createCard(giftForm(a.personalID(t, "Alice")))
	for range card.MaxFiles {
		mustSee(t, alice.upload(cardPath(id)+"/attachments", "e-card.pdf", pdfFile), cardPath(id))
	}
	if page := alice.page(cardPath(id)); strings.Contains(page, "multipart/form-data") || !strings.Contains(page, "maximum de 10 documents") {
		t.Errorf("full card page:\n%s", page)
	}
	if rec := alice.upload(cardPath(id)+"/attachments", "e-card.pdf", pdfFile); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "déjà le maximum") {
		t.Errorf("one file too many: %d", rec.Code)
	}
}

func TestCardPageShowsTheCodes(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	personal := a.personalID(t, "Alice")
	id := alice.createCard(giftForm(personal))

	page := alice.page(cardPath(id))
	for _, want := range []string{
		`<section class="card-codes brand-`, `aria-label="Codes de la carte"`,
		fmt.Sprintf(`<img class="codes-barcode" src="/cards/%d/barcode"`, id),
		`<data class="codes-number" id="codes-number" value="` + testNumber + `">1234 5678 9012 3456 789</data>`,
		`data-copy="codes-number"`, `<details class="codes-pin">`, `value="` + testPIN + `">` + testPIN + `</data>`,
		"Montez la luminosité au maximum", `data-awake="Écran maintenu allumé`, `/js/wake.js" defer></script>`,
		// The spending, on the page: amount and day, to the spending route.
		fmt.Sprintf(`<form class="quick-spend" method="post" action="/cards/%d/transactions" data-keypad data-balance="3000"`, id),
		`aria-describedby="spend-after"`, "id=\"spend-after\" aria-live=\"polite\" aria-atomic=\"true\">Solde : 30,00\u00a0€",
		fmt.Sprintf(`<a class="choice" href="/cards/%d/spend">Note ou autre date</a>`, id), `/js/keypad.js" defer></script>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("card page without %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "/checkout") || strings.Contains(page, "checkout-body") || strings.Contains(page, `name="on"`) {
		t.Errorf("card page with the former checkout screen or a day:\n%s", page)
	}
	// Without a day, the spending is of today in the time zone of the
	// instance; an empty day, from the keypad page, is an error.
	mustSee(t, alice.post(cardPath(id)+"/transactions", url.Values{"amount": {"12,40"}}), cardPath(id))
	if page := alice.page(cardPath(id)); !strings.Contains(page, `data-balance="1760"`) || !strings.Contains(page, "01/12/2026") {
		t.Errorf("card page after a spending:\n%s", page)
	}
	if rec := alice.post(cardPath(id)+"/transactions", url.Values{"amount": {"1"}, "on": {""}}); rec.Code != http.StatusBadRequest {
		t.Errorf("spending with an empty day: %d, want 400", rec.Code)
	}
	// Above the balance: the notice stands where the form was.
	rec := alice.post(cardPath(id)+"/transactions", url.Values{"amount": {"100"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("spending above the balance: %d", rec.Code)
	}
	capped := alice.page(rec.Header().Get("Location"))
	if !strings.Contains(capped, "<div class=\"card-body\">\n<p class=\"notice\" role=\"alert\">Le montant dépassait le solde : seuls 17,60") ||
		strings.Contains(capped, "quick-spend") {
		t.Errorf("card page after a capped spending:\n%s", capped)
	}

	// The former checkout screen goes to the card page, for old links.
	for _, b := range []*browser{alice, a.browser(t)} {
		rec := b.do(http.MethodGet, cardPath(id)+"/checkout", nil)
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != cardPath(id) ||
			rec.Header().Get("Cache-Control") != "max-age=2592000" {
			t.Errorf("checkout: %d to %q (%v), want the card page for 30 days", rec.Code, rec.Header().Get("Location"), rec.Header())
		}
	}
	if rec := alice.do(http.MethodGet, "/cards/x/checkout", nil); rec.Code != http.StatusNotFound {
		t.Errorf("checkout of no card: %d, want 404", rec.Code)
	}

	// The barcode: a PNG black on white, never cached.
	rec = alice.do(http.MethodGet, cardPath(id)+"/barcode", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("barcode: %d, %v", rec.Code, rec.Header())
	}
	img, err := png.Decode(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	if b.Dx() < 300 || b.Dy() < 100 {
		t.Errorf("barcode of %v", b)
	}
	if r, g, bl, _ := img.At(0, 0).RGBA(); r != 0xffff || g != 0xffff || bl != 0xffff {
		t.Error("the quiet zone is not white")
	}

	// A loyalty card with a QR code of its own value; a voucher without
	// barcode; a card without codes.
	loyalty := url.Values{
		"kind": {"loyalty"}, "brand": {"Biocoop"}, "number": {"LOYAL-42"}, "barcode_format": {"qr"},
		"barcode_value": {"https://example.org/member/42"}, "wallet": {fmt.Sprint(personal)},
	}
	lid := alice.createCard(loyalty)
	page = alice.page(cardPath(lid))
	if !strings.Contains(page, "codes-barcode codes-barcode-square") || strings.Contains(page, "codes-pin") || strings.Contains(page, "quick-spend") {
		t.Errorf("loyalty card:\n%s", page)
	}
	if rec := alice.do(http.MethodGet, cardPath(lid)+"/barcode", nil); rec.Code != http.StatusOK {
		t.Errorf("QR code: %d", rec.Code)
	}

	voucher := giftForm(personal)
	voucher.Set("kind", "voucher")
	voucher.Set("barcode_format", "none")
	vid := alice.createCard(voucher)
	page = alice.page(cardPath(vid))
	if strings.Contains(page, "<img class=\"codes-barcode") || !strings.Contains(page, `class="codes-number"`) ||
		strings.Contains(page, "quick-spend") || !strings.Contains(page, fmt.Sprintf(`action="/cards/%d/use"`, vid)) {
		t.Errorf("voucher:\n%s", page)
	}
	if rec := alice.do(http.MethodGet, cardPath(vid)+"/barcode", nil); rec.Code != http.StatusNotFound {
		t.Errorf("barcode of a card without one: %d, want 404", rec.Code)
	}
	mustSee(t, alice.post(cardPath(vid)+"/use", nil), cardPath(vid))
	if page := alice.page(cardPath(vid)); !strings.Contains(page, `<p class="codes-warning" role="alert">Bon utilisé</p>`) ||
		strings.Contains(page, "/use\"") || !strings.Contains(page, fmt.Sprintf(`action="/cards/%d/unuse"`, vid)) {
		t.Errorf("used voucher:\n%s", page)
	}

	bare := url.Values{"kind": {"voucher"}, "brand": {"Cinéma"}, "barcode_format": {"none"}, "wallet": {fmt.Sprint(personal)}}
	bid := alice.createCard(bare)
	if page := alice.page(cardPath(bid)); strings.Contains(page, "card-codes") || strings.Contains(page, "wake.js") {
		t.Errorf("card without codes shows codes:\n%s", page)
	}
}

// TestCodesAreNeverLogged goes through every page of a card and checks
// that its codes never reach the logs.
func TestCodesAreNeverLogged(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	form := giftForm(a.personalID(t, "Alice"))
	form.Set("number", "KARTENN-SECRET-NUMBER-77")
	form.Set("pin", "PIN-SECRET-9173")
	form.Set("barcode_format", "qr")
	form.Set("barcode_value", "https://example.org/secret-barcode")
	id := alice.createCard(form)
	alice.page(cardPath(id))
	alice.page(cardPath(id) + "/edit")
	alice.do(http.MethodGet, cardPath(id)+"/barcode", nil)
	form.Set("version", "1")
	form.Set("brand", "")
	alice.post(cardPath(id), form) // invalid: the form comes back with the codes
	form.Set("version", "0")
	form.Set("brand", "Ikea")
	alice.post(cardPath(id), form) // conflict
	alice.createCard(form)         // duplicate number
	alice.upload(cardPath(id)+"/attachments", "e-card.pdf", pdfFile)

	// The card page, the edit form and the barcode show the codes.
	if n := strings.Count(logs.String(), "card codes shown"); n != 3 {
		t.Errorf("%d views of the codes logged, want 3:\n%s", n, logs.String())
	}
	for _, secret := range []string{"SECRET-NUMBER", "PIN-SECRET", "secret-barcode", "made-up e-card"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the logs hold %q:\n%s", secret, logs.String())
		}
	}
}

func TestNonMemberSeesNoCodes(t *testing.T) {
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createCard(giftForm(a.personalID(t, "Alice")))
	bob := a.loginAs(t, "Bob")
	logs.Reset()
	for _, target := range []string{cardPath(id), cardPath(id) + "/barcode"} {
		if rec := bob.do(http.MethodGet, target, nil); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), testNumber) {
			t.Errorf("%s for a non-member: %d, want 404", target, rec.Code)
		}
	}
	if strings.Contains(logs.String(), "card codes shown") {
		t.Errorf("codes shown to a non-member logged:\n%s", logs.String())
	}
}

func TestHomeShowsTheMoneySaved(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	personal := a.personalID(t, "Alice")
	home := alice.createWallet("Home")

	alice.createCard(giftForm(personal)) // 30.00 for 27.60
	archived := alice.createCard(giftForm(personal))
	mustSee(t, alice.post(cardPath(archived)+"/archive", nil), cardPath(archived))
	shared := giftForm(home)
	shared.Set("face_value", "50")
	shared.Set("price_paid", "46")
	alice.createCard(shared)

	for target, want := range map[string]string{
		"/":                                  "2 cartes · <span class=\"highlight\">&#43;8,80\u00a0€ économisés</span>",
		fmt.Sprintf("/?wallet=%d", personal): "1 carte · <span class=\"highlight\">&#43;4,80\u00a0€ économisés</span>",
		fmt.Sprintf("/?wallet=%d", home):     "1 carte · <span class=\"highlight\">&#43;4,00\u00a0€ économisés</span>",
	} {
		if page := alice.page(target); !strings.Contains(page, want) {
			t.Errorf("%s without %q:\n%s", target, want, page)
		}
	}
}
