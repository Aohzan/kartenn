package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/i18n"
)

// createProvider posts the provider form and returns the id of the new
// provider. Generic examples: no real provider's terms.
func (b *browser) createProvider(name string) int64 {
	b.t.Helper()
	rec := b.post("/providers", url.Values{"name": {name}, "url": {"https://cards.example.org"}, "fees": {"No fees"}, "limits": {"1000 € a year"}})
	var id int64
	if _, err := fmt.Sscanf(rec.Header().Get("Location"), "/providers/%d", &id); rec.Code != http.StatusSeeOther || err != nil {
		b.t.Fatalf("create provider: %d to %q\n%s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	return id
}

// offerForm is the offer form of a provider on a brand.
func offerForm(provider, brand int64, discount string) url.Values {
	return url.Values{
		"provider": {fmt.Sprint(provider)}, "brand": {fmt.Sprint(brand)}, "discount": {discount},
		"checked_on": {"2026-11-28"},
	}
}

// offerID returns the id of the offer of a provider on a brand.
func (a *app) offerID(t *testing.T, provider, brand int64) int64 {
	t.Helper()
	var id int64
	if err := a.db.QueryRowContext(t.Context(), "SELECT id FROM offers WHERE provider_id = $1 AND brand_id = $2", provider, brand).Scan(&id); err != nil {
		t.Fatalf("offer: %v", err)
	}
	return id
}

func TestProviderPages(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")
	if page := alice.page("/providers"); !strings.Contains(page, "Aucun fournisseur") || !strings.Contains(page, `href="/providers" aria-current="page"`) {
		t.Errorf("empty providers page:\n%s", page)
	}
	id := alice.createProvider("Card Shop")
	page := alice.page(providerPath(id))
	for _, want := range []string{
		"<title>Card Shop · Fournisseurs · Kartenn</title>", `href="https://cards.example.org" rel="noopener noreferrer"`,
		"No fees", "1000 € a year", "Aucune offre connue chez ce fournisseur.", fmt.Sprintf(`href="/offers/new?provider=%d"`, id),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("provider page without %q:\n%s", want, page)
		}
	}
	if list := alice.page("/providers"); !strings.Contains(list, "0 offre · No fees") {
		t.Errorf("providers page:\n%s", list)
	}
	for name, c := range map[string]struct {
		form url.Values
		want string
	}{
		"taken": {url.Values{"name": {"card shop"}}, "Un fournisseur porte déjà ce nom."},
		"url":   {url.Values{"name": {"X"}, "url": {"javascript:alert(1)"}}, "http ou https, ou rien"},
	} {
		if rec := alice.post("/providers", c.form); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d\n%s", name, rec.Code, rec.Body)
		}
	}
	// Any user edits the providers; an older version conflicts.
	if edit := bob.page(providerPath(id) + "/edit"); !strings.Contains(edit, `name="version" value="1"`) || !strings.Contains(edit, `value="No fees"`) {
		t.Errorf("edit form:\n%s", edit)
	}
	mustSee(t, bob.post(providerPath(id), url.Values{"name": {"Card Shop"}, "fees": {"1 € per order"}, "version": {"1"}}), providerPath(id))
	if rec := alice.post(providerPath(id), url.Values{"name": {"Shop"}, "version": {"1"}}); rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `name="version" value="2"`) {
		t.Errorf("conflict: %d\n%s", rec.Code, rec.Body)
	}
	if page := alice.page(providerPath(id)); strings.Contains(page, "cards.example.org") || !strings.Contains(page, "Non renseigné") {
		t.Errorf("provider without a site nor limits:\n%s", page)
	}
	mustSee(t, alice.post(providerPath(id)+"/delete", nil), "/providers")
}

func TestOffers(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")

	// Without a provider, the form says to add one.
	if form := alice.page("/offers/new"); !strings.Contains(form, "Ajoutez d’abord un fournisseur.") {
		t.Errorf("offer form without providers:\n%s", form)
	}
	shop, works := alice.createProvider("Card Shop"), alice.createProvider("Works Council")
	ikea := alice.createBrand("Ikea", "#0058a3")
	form := alice.page(fmt.Sprintf("/offers/new?brand=%d", ikea))
	for _, want := range []string{
		"<title>Nouvelle offre · Kartenn</title>", fmt.Sprintf(`<option value="%d" selected>Ikea</option>`, ikea),
		`name="checked_on" type="date" required value="2026-12-01"`, fmt.Sprintf(`href="/brands/%d"`, ikea),
	} {
		if !strings.Contains(form, want) {
			t.Errorf("offer form without %q:\n%s", want, form)
		}
	}

	add := offerForm(shop, ikea, "7,5")
	add.Set("fee", "0,50")
	add.Set("min_amount", "10")
	add.Set("max_amount", "150")
	add.Set("notes", "E-cards at once")
	mustSee(t, alice.post("/offers", add), brandPath(ikea))
	back := offerForm(works, ikea, "5")
	back.Set("back", "provider")
	mustSee(t, bob.post("/offers", back), providerPath(works))
	offer := a.offerID(t, shop, ikea)

	page := alice.page(brandPath(ikea))
	for _, want := range []string{
		"−7,5\u00a0%", "vérifiée le 28/11/2026 · frais 0,50\u00a0€ · de 10,00\u00a0€ à 150,00\u00a0€", "E-cards at once",
		"−5\u00a0%", fmt.Sprintf(`href="/offers/%d/edit"`, offer),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("brand page without %q:\n%s", want, page)
		}
	}
	if strings.Index(page, "Card Shop") > strings.Index(page, "Works Council") {
		t.Errorf("the best offer is not first:\n%s", page)
	}
	if page := alice.page(providerPath(works)); !strings.Contains(page, fmt.Sprintf("brand-tile brand-id-%d", ikea)) ||
		!strings.Contains(page, "?from=provider") {
		t.Errorf("provider page:\n%s", page)
	}

	// Errors: a second offer of the provider, a bad discount, bounds.
	for name, c := range map[string]struct {
		edit func(url.Values)
		want string
	}{
		"exists":   {func(url.Values) {}, "Ce fournisseur a déjà une offre sur cette enseigne"},
		"discount": {func(v url.Values) { v.Set("discount", "100") }, "Donnez un pourcentage de 0 à 99,9"},
		"decimals": {func(v url.Values) { v.Set("discount", "7,55") }, "Donnez un pourcentage de 0 à 99,9"},
		"bounds":   {func(v url.Values) { v.Set("min_amount", "100"); v.Set("max_amount", "50") }, "Le maximum est sous le minimum."},
		"date":     {func(v url.Values) { v.Set("checked_on", "28/11/2026") }, "Donnez une date."},
		"future":   {func(v url.Values) { v.Set("checked_on", "2026-12-05") }, "Cette date est dans le futur."},
		"brand":    {func(v url.Values) { v.Set("brand", "999") }, "Choisissez une enseigne de la liste."},
	} {
		form := offerForm(shop, ikea, "8")
		c.edit(form)
		if rec := alice.post("/offers", form); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d\n%s", name, rec.Code, rec.Body)
		}
	}

	// Edit, conflict, delete.
	edit := alice.page(fmt.Sprintf("/offers/%d/edit", offer))
	for _, want := range []string{`value="7.5"`, `value="0.50"`, `value="10"`, `value="150"`, `value="2026-11-28"`, `name="version" value="1"`} {
		if !strings.Contains(edit, want) {
			t.Errorf("edit form without %q:\n%s", want, edit)
		}
	}
	change := offerForm(shop, ikea, "8 %")
	change.Set("version", "1")
	mustSee(t, bob.post(fmt.Sprintf("/offers/%d", offer), change), brandPath(ikea))
	if rec := alice.post(fmt.Sprintf("/offers/%d", offer), change); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Quelqu’un a modifié cette offre") {
		t.Errorf("conflict: %d\n%s", rec.Code, rec.Body)
	}
	if rec := alice.post(providerPath(shop)+"/delete", nil); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Des offres portent encore sur ce fournisseur") {
		t.Errorf("delete a provider with offers: %d", rec.Code)
	}
	if page := alice.page(providerPath(shop)); !strings.Contains(page, "1 offre porte sur ce fournisseur.") ||
		strings.Contains(page, providerPath(shop)+"/delete") {
		t.Errorf("provider page with offers:\n%s", page)
	}
	if form := alice.page(fmt.Sprintf("/offers/%d/edit?from=provider", offer)); !strings.Contains(form, "Les offres sont communes à toute l’instance") ||
		!strings.Contains(form, fmt.Sprintf(`href="/offers/%d/delete?from=provider"`, offer)) {
		t.Errorf("offer form:\n%s", form)
	}
	confirm := alice.page(fmt.Sprintf("/offers/%d/delete?from=provider", offer))
	for _, want := range []string{"Supprimer l’offre Card Shop · Ikea ?", `name="back" value="provider"`, fmt.Sprintf(`action="/offers/%d/delete"`, offer)} {
		if !strings.Contains(confirm, want) {
			t.Errorf("confirmation without %q:\n%s", want, confirm)
		}
	}
	mustSee(t, alice.post(fmt.Sprintf("/offers/%d/delete", offer), url.Values{"back": {"provider"}}), providerPath(shop))
	if rec := alice.do(http.MethodGet, fmt.Sprintf("/offers/%d/edit", offer), nil); rec.Code != http.StatusNotFound {
		t.Errorf("deleted offer: %d, want 404", rec.Code)
	}
}

func TestProviderAndOfferRoutesNeedALogin(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	provider := alice.createProvider("Card Shop")
	brand := alice.createBrand("Ikea", "#0058a3")
	mustSee(t, alice.post("/offers", offerForm(provider, brand, "5")), brandPath(brand))
	offer := fmt.Sprintf("/offers/%d", a.offerID(t, provider, brand))
	p := providerPath(provider)
	routes := []cardRequest{
		{http.MethodGet, "/providers"}, {http.MethodPost, "/providers"}, {http.MethodGet, "/providers/new"},
		{http.MethodGet, p}, {http.MethodPost, p}, {http.MethodGet, p + "/edit"}, {http.MethodPost, p + "/delete"},
		{http.MethodPost, "/offers"}, {http.MethodGet, "/offers/new"}, {http.MethodPost, offer},
		{http.MethodGet, offer + "/edit"}, {http.MethodGet, offer + "/delete"}, {http.MethodPost, offer + "/delete"},
	}
	anonymous := a.browser(t)
	for _, r := range routes {
		if rec := send(anonymous, r, nil); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Errorf("anonymous %s %s: %d to %q", r.method, r.target, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := alice.do(http.MethodPost, offer+"/delete", http.Header{"Sec-Fetch-Site": {"cross-site"}}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site delete: %d, want 403", rec.Code)
	}
	for _, target := range []string{"/providers/999", "/providers/abc", "/providers/999/edit", "/offers/999/edit", "/offers/0/edit"} {
		if rec := alice.do(http.MethodGet, target, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", target, rec.Code)
		}
	}
	for _, target := range []string{"/providers/999", "/providers/999/delete", "/offers/999", "/offers/999/delete"} {
		if rec := alice.post(target, offerForm(provider, brand, "5")); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s: %d, want 404", target, rec.Code)
		}
	}
	en := http.Header{"Accept-Language": {"en"}}
	for target, want := range map[string]string{
		"/providers": "<title>Providers · Kartenn</title>", p: "<title>Card Shop · Providers · Kartenn</title>",
		"/providers/new": "<title>New provider · Kartenn</title>", offer + "/edit": "<title>Edit an offer · Kartenn</title>",
		brandPath(brand): "checked on 28 Nov 2026",
	} {
		body := alice.do(http.MethodGet, target, en).Body.String()
		if !strings.Contains(body, want) {
			t.Errorf("%s without %q:\n%s", target, want, body)
		}
		for _, bad := range []string{"<script>", "<style", " style=", " onclick="} {
			if strings.Contains(body, bad) {
				t.Errorf("%s contains %q, which the CSP blocks", target, bad)
			}
		}
	}
}

func TestOfferMessagesAreKnown(t *testing.T) {
	b, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"providers.in_use"}
	for _, p := range catalog.ProviderProblems {
		keys = append(keys, "providers.invalid."+p)
	}
	for _, p := range catalog.OfferProblems {
		keys = append(keys, "offers.invalid."+p)
	}
	for _, key := range keys {
		for _, lang := range b.Langs() {
			if !b.Locale(lang).Has(key) {
				t.Errorf("key %q is missing from the %s catalog", key, lang)
			}
		}
	}
}

func TestParsePercent(t *testing.T) {
	for s, want := range map[string]int64{"8": 80, "7,5": 75, "7.5 %": 75, "0": 0, "99,9": 999, ",5": 5, "12\u00a0%": 120} {
		if got, ok := parsePercent(s); !ok || got != want {
			t.Errorf("parsePercent(%q) = %d, %v, want %d", s, got, ok, want)
		}
	}
	for _, s := range []string{"", "%", "7,55", "-5", "1000", "abc", "7,5,5"} {
		if got, ok := parsePercent(s); ok {
			t.Errorf("parsePercent(%q) = %d, want an error", s, got)
		}
	}
	for milli, want := range map[int64]string{80: "8", 75: "7.5", 5: "0.5"} {
		if got := formatPercent(milli); got != want {
			t.Errorf("formatPercent(%d) = %q, want %q", milli, got, want)
		}
	}
}
