package web

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Aohzan/kartenn/internal/catalog"
	"github.com/Aohzan/kartenn/internal/i18n"
	"github.com/Aohzan/kartenn/internal/naming"
)

// brandID returns the id of the brand of a name.
func (a *app) brandID(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := a.db.QueryRowContext(t.Context(), "SELECT id FROM brands WHERE name = $1", name).Scan(&id); err != nil {
		t.Fatalf("brand %s: %v", name, err)
	}
	return id
}

// createBrand posts the brand form and returns the id of the new brand.
func (b *browser) createBrand(name, color string) int64 {
	b.t.Helper()
	rec := b.post("/brands", url.Values{"name": {name}, "color": {color}, "barcode_format": {"code128"}})
	var id int64
	if _, err := fmt.Sscanf(rec.Header().Get("Location"), "/brands/%d", &id); rec.Code != http.StatusSeeOther || err != nil {
		b.t.Fatalf("create brand: %d to %q\n%s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	return id
}

func TestCardsGetTheColorOfTheirBrand(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createCard(giftForm(a.personalID(t, "Alice")))
	ikea := a.brandID(t, "Ikea")
	class := fmt.Sprintf("brand-id-%d", ikea)
	for _, target := range []string{"/", cardPath(id), cardPath(id) + "/spend"} {
		if page := alice.page(target); !strings.Contains(page, class) || !strings.Contains(page, `href="/brands.css"`) {
			t.Errorf("%s without %s and /brands.css", target, class)
		}
	}
	if page := alice.page(cardPath(id)); !strings.Contains(page, fmt.Sprintf(`href="/brands/%d">Ikea</a>`, ikea)) {
		t.Errorf("the card page does not link to its brand:\n%s", page)
	}

	css := alice.do(http.MethodGet, "/brands.css", nil)
	want := fmt.Sprintf(".%s { --brand: %s; --on-brand: #ffffff; }", class, catalog.DefaultColor("Ikea"))
	if css.Code != http.StatusOK || !strings.Contains(css.Body.String(), want) ||
		css.Header().Get("Content-Type") != "text/css; charset=utf-8" || css.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("brands.css: %d %v\n%s", css.Code, css.Header(), css.Body)
	}
	etag := css.Header().Get("ETag")
	if rec := alice.do(http.MethodGet, "/brands.css", http.Header{"If-None-Match": {etag}}); rec.Code != http.StatusNotModified {
		t.Errorf("brands.css again: %d, want 304", rec.Code)
	}
	// A new color changes the stylesheet.
	mustSee(t, alice.post(brandPath(ikea), url.Values{"name": {"Ikea"}, "color": {"#FFDB00"}, "version": {"1"}}), brandPath(ikea))
	css = alice.do(http.MethodGet, "/brands.css", http.Header{"If-None-Match": {etag}})
	if css.Code != http.StatusOK || !strings.Contains(css.Body.String(), "."+class+" { --brand: #ffdb00; --on-brand: #151515; }") {
		t.Errorf("brands.css after a change: %d\n%s", css.Code, css.Body)
	}
}

func TestBrandPages(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	bob := a.loginAs(t, "Bob")

	if page := alice.page("/brands"); !strings.Contains(page, "Aucune enseigne") || !strings.Contains(page, `href="/brands" aria-current="page"`) {
		t.Errorf("empty brands page:\n%s", page)
	}
	form := alice.page("/brands/new")
	for _, want := range []string{"<title>Nouvelle enseigne · Kartenn</title>", `type="color" required value="#3643ba"`, `<option value="none" selected>`} {
		if !strings.Contains(form, want) {
			t.Errorf("new brand form without %q:\n%s", want, form)
		}
	}
	id := alice.createBrand("Leroy Merlin", "#2F8F3A")
	page := alice.page(brandPath(id))
	for _, want := range []string{
		"<title>Leroy Merlin · Enseignes · Kartenn</title>", "Code-barres par défaut : Code 128",
		fmt.Sprintf(`href="/cards/new?brand=%d"`, id), fmt.Sprintf(`action="/brands/%d/logo"`, id),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("brand page without %q:\n%s", want, page)
		}
	}
	if list := alice.page("/brands"); !strings.Contains(list, ">LM</span>") || !strings.Contains(list, "Leroy Merlin") {
		t.Errorf("brands page:\n%s", list)
	}

	// The form refuses a taken name, whatever its case, and a bad color.
	for name, c := range map[string]struct{ name, color, want string }{
		"taken": {"leroy merlin", "#000000", "Une enseigne porte déjà ce nom."},
		"color": {"Fnac", "red", "Choisissez une couleur."},
		"name":  {" ", "#000000", "Donnez un nom de 1 à 50 caractères"},
	} {
		rec := alice.post("/brands", url.Values{"name": {c.name}, "color": {c.color}})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d\n%s", name, rec.Code, rec.Body)
		}
	}

	// Any user edits the brands; an edit of an older version conflicts.
	edit := bob.page(brandPath(id) + "/edit")
	if !strings.Contains(edit, `name="version" value="1"`) || !strings.Contains(edit, `value="#2f8f3a"`) {
		t.Errorf("edit form:\n%s", edit)
	}
	mustSee(t, bob.post(brandPath(id), url.Values{"name": {"Leroy Merlin"}, "color": {"#2f8f3a"}, "barcode_format": {"ean13"}, "version": {"1"}}), brandPath(id))
	rec := alice.post(brandPath(id), url.Values{"name": {"LM"}, "color": {"#000000"}, "version": {"1"}})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Quelqu’un a modifié cette enseigne") ||
		!strings.Contains(rec.Body.String(), `name="version" value="2"`) {
		t.Errorf("conflict: %d\n%s", rec.Code, rec.Body)
	}

	// The card form proposes the brands, and the brand's barcode format.
	newCard := alice.page(fmt.Sprintf("/cards/new?brand=%d", id))
	for _, want := range []string{`value="Leroy Merlin" autocomplete="off" list="brand-list"`, `<option value="Leroy Merlin" data-format="ean13" data-offers="">`, `<option value="ean13" selected>`, "utilisateurs de l’instance, pas les cartes"} {
		if !strings.Contains(newCard, want) {
			t.Errorf("card form without %q:\n%s", want, newCard)
		}
	}
	if rec := alice.do(http.MethodGet, "/cards/new?brand=999", nil); rec.Code != http.StatusNotFound {
		t.Errorf("card form of a missing brand: %d, want 404", rec.Code)
	}

	// A brand with cards stays; without, it goes.
	card := alice.createCard(url.Values{"kind": {"loyalty"}, "brand": {"leroy merlin"}, "number": {"12345678"}, "wallet": {strconv.FormatInt(a.personalID(t, "Alice"), 10)}})
	rec = bob.post(brandPath(id)+"/delete", nil)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Des cartes ou des offres portent encore cette enseigne") {
		t.Errorf("delete a brand with cards: %d\n%s", rec.Code, rec.Body)
	}
	if page := bob.page(brandPath(id)); !strings.Contains(page, "1 carte de l’instance porte cette enseigne.") ||
		strings.Contains(page, brandPath(id)+"/delete") {
		t.Errorf("brand page of a brand with cards:\n%s", page)
	}
	mustSee(t, alice.post(cardPath(card)+"/delete", nil), "/")
	if page := bob.page(brandPath(id)); !strings.Contains(page, `action="`+brandPath(id)+`/delete"`) {
		t.Errorf("brand page of a brand without cards:\n%s", page)
	}
	mustSee(t, bob.post(brandPath(id)+"/delete", nil), "/brands")
	if rec := alice.do(http.MethodGet, brandPath(id), nil); rec.Code != http.StatusNotFound {
		t.Errorf("deleted brand: %d, want 404", rec.Code)
	}
}

func TestBrandLogo(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createBrand("Ikea", "#0058a3")
	logo := brandPath(id) + "/logo"
	if rec := alice.do(http.MethodGet, logo, nil); rec.Code != http.StatusNotFound {
		t.Errorf("logo of a brand without one: %d, want 404", rec.Code)
	}
	for name, c := range map[string]struct {
		data   []byte
		status int
		want   string
	}{
		"svg":   {[]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), http.StatusBadRequest, "Seules les images PNG ou JPEG"},
		"pdf":   {pdfFile, http.StatusBadRequest, "Seules les images PNG ou JPEG"},
		"large": {append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, catalog.MaxLogoSize)...), http.StatusRequestEntityTooLarge, "Cette image est trop lourde."},
		"empty": {nil, http.StatusBadRequest, "Choisissez une image."},
		"cut":   {pngFile, http.StatusBadRequest, "Cette image est endommagée ou incomplète."},
	} {
		rec := alice.upload(logo, "logo", c.data)
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s logo: %d\n%s", name, rec.Code, rec.Body)
		}
	}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	mustSee(t, alice.upload(logo, "logo.png", img.Bytes()), brandPath(id))
	page := alice.page(brandPath(id))
	hash := naming.LogoHash(img.Bytes())
	src := fmt.Sprintf(`src="/brands/%d/logo?v=%s"`, id, hash)
	if !strings.Contains(page, src) || !strings.Contains(alice.page("/brands"), src) {
		t.Errorf("brand page without its logo:\n%s", page)
	}
	rec := alice.do(http.MethodGet, logo+"?v="+hash, nil)
	h := rec.Header()
	if rec.Code != http.StatusOK || rec.Body.Len() != img.Len() || h.Get("Content-Type") != "image/png" ||
		h.Get("Cache-Control") != "private, max-age=31536000, immutable" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("logo: %d %v", rec.Code, h)
	}
	if rec := alice.do(http.MethodGet, logo+"?v=2", nil); rec.Header().Get("Cache-Control") != "private, no-cache" {
		t.Errorf("logo of another hash: %v", rec.Header())
	}
	// Removing it asks first.
	if page := alice.page(logo + "/delete"); !strings.Contains(page, "Retirer le logo de Ikea ?") ||
		!strings.Contains(page, fmt.Sprintf(`action="/brands/%d/logo/delete"`, id)) {
		t.Errorf("confirmation page:\n%s", page)
	}
	mustSee(t, alice.post(logo+"/delete", nil), brandPath(id))
	if rec := alice.do(http.MethodGet, logo+"/delete", nil); rec.Code != http.StatusNotFound {
		t.Errorf("confirm the removal of no logo: %d, want 404", rec.Code)
	}
	if rec := alice.do(http.MethodGet, logo, nil); rec.Code != http.StatusNotFound {
		t.Errorf("removed logo: %d, want 404", rec.Code)
	}
}

// TestCardsShowTheLogoOfTheirBrand checks that the cards of a brand with a
// logo show it, on the home page, the card page and in the offline copy,
// and that the others keep the name alone.
func TestCardsShowTheLogoOfTheirBrand(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createBrand("Ikea", "#0058a3")
	gift := alice.createCard(giftForm(a.personalID(t, "Alice")))
	logo := brandPath(id) + "/logo"
	check := func(src string) {
		t.Helper()
		home, page := alice.page("/"), alice.page(cardPath(gift))
		offline := alice.snapshot().Cards[0].Logo
		if src == "" {
			if strings.Contains(home, "logo-chip") || strings.Contains(page, "logo-chip") || offline != "" {
				t.Errorf("logo of a brand without one: snapshot %q\nhome:\n%s\ncard page:\n%s", offline, home, page)
			}
			if !strings.Contains(home, `<span class="stack-brand">Ikea</span>`) || !strings.Contains(page, `">Ikea</a>`) {
				t.Errorf("brand name without logo\nhome:\n%s\ncard page:\n%s", home, page)
			}
			return
		}
		// The name stays visible next to the logo, which names the brand
		// for assistive technologies.
		// data-logo names the element of the name, which js/copy.js reads
		// again when the logo does not load.
		if !strings.Contains(home, fmt.Sprintf(`<span class="logo-chip"><img src="%s" alt="Ikea" width="32" height="32" loading="lazy" decoding="async" data-logo="brand-name-%d"></span>`, src, gift)) ||
			!strings.Contains(home, fmt.Sprintf(`<span class="stack-brand" id="brand-name-%d" aria-hidden="true">Ikea</span>`, gift)) {
			t.Errorf("home page without the logo %s:\n%s", src, home)
		}
		if !strings.Contains(page, `<span class="logo-chip"><img src="`+src+`" alt="Ikea" width="28" height="28" data-logo="brand-name"></span> <span id="brand-name" aria-hidden="true">Ikea</span></a>`) {
			t.Errorf("card page without the logo %s:\n%s", src, page)
		}
		if offline != src {
			t.Errorf("snapshot logo %q, want %q", offline, src)
		}
	}
	check("")
	first := pngLogo(t, 8)
	mustSee(t, alice.upload(logo, "logo.png", first), brandPath(id))
	src := fmt.Sprintf("/brands/%d/logo?v=%s", id, naming.LogoHash(first))
	check(src)
	// The URL names the image: an edit of the brand keeps it, another
	// logo changes it.
	mustSee(t, alice.post(brandPath(id), url.Values{"name": {"Ikea"}, "color": {"#ffda1a"}, "barcode_format": {"code128"}, "version": {"2"}}), brandPath(id))
	check(src)
	second := pngLogo(t, 9)
	mustSee(t, alice.upload(logo, "logo.png", second), brandPath(id))
	check(fmt.Sprintf("/brands/%d/logo?v=%s", id, naming.LogoHash(second)))
	mustSee(t, alice.post(logo+"/delete", nil), brandPath(id))
	check("")
}

// pngLogo is a blank PNG of side pixels.
func pngLogo(t *testing.T, side int) []byte {
	t.Helper()
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, side, side))); err != nil {
		t.Fatal(err)
	}
	return img.Bytes()
}

// TestLogoURLOfAReusedBrandID checks that a new brand that gets the id of
// a deleted one never gets the URL of its logo, which browsers keep a
// year, though its version starts again at 1.
func TestLogoURLOfAReusedBrandID(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	old := alice.createBrand("Ikea", "#0058a3")
	mustSee(t, alice.upload(brandPath(old)+"/logo", "logo.png", pngLogo(t, 8)), brandPath(old))
	oldPage := alice.page(brandPath(old))
	mustSee(t, alice.post(brandPath(old)+"/delete", nil), "/brands")
	id := alice.createBrand("Fnac", "#e1a925")
	if id != old {
		t.Fatalf("brand id %d, want the deleted %d: the test relies on SQLite reusing it", id, old)
	}
	mustSee(t, alice.upload(brandPath(id)+"/logo", "logo.png", pngLogo(t, 9)), brandPath(id))
	src := regexp.MustCompile(`/brands/\d+/logo\?v=[0-9a-f]+`)
	before, after := src.FindString(oldPage), src.FindString(alice.page(brandPath(id)))
	if before == "" || before == after {
		t.Errorf("logo URL of the deleted brand %q, of the new one %q", before, after)
	}
}

func TestBrandRoutesNeedALogin(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createBrand("Ikea", "#0058a3")
	p := brandPath(id)
	routes := []cardRequest{
		{http.MethodGet, "/brands.css"}, {http.MethodGet, "/brands"}, {http.MethodPost, "/brands"}, {http.MethodGet, "/brands/new"},
		{http.MethodGet, p}, {http.MethodPost, p}, {http.MethodGet, p + "/edit"}, {http.MethodPost, p + "/delete"},
		{http.MethodGet, p + "/logo"}, {http.MethodPost, p + "/logo"}, {http.MethodGet, p + "/logo/delete"}, {http.MethodPost, p + "/logo/delete"},
	}
	anonymous := a.browser(t)
	for _, r := range routes {
		if rec := send(anonymous, r, nil); rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Errorf("anonymous %s %s: %d to %q", r.method, r.target, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec := alice.do(http.MethodPost, p+"/delete", http.Header{"Sec-Fetch-Site": {"cross-site"}}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site delete: %d, want 403", rec.Code)
	}
	for _, target := range []string{"/brands/999", "/brands/0", "/brands/abc", "/brands/999/edit"} {
		if rec := alice.do(http.MethodGet, target, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", target, rec.Code)
		}
	}
	for _, target := range []string{"/brands/999", "/brands/999/delete", "/brands/999/logo/delete"} {
		if rec := alice.post(target, url.Values{"name": {"X"}, "color": {"#000000"}, "version": {"1"}}); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s: %d, want 404", target, rec.Code)
		}
	}
}

func TestBrandPagesAreTranslatedWithoutInlineStyle(t *testing.T) {
	a := newApp(t, appOptions{})
	alice := a.browser(t)
	alice.mustLogin()
	id := alice.createBrand("Ikea", "#0058a3")
	en := http.Header{"Accept-Language": {"en"}}
	for target, want := range map[string]string{
		"/brands": "<title>Offers · Kartenn</title>", brandPath(id): "Default barcode: Code 128",
		"/brands/new": "<title>New brand · Kartenn</title>", brandPath(id) + "/edit": "<title>Edit a brand · Kartenn</title>",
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

func TestBrandMessagesAreKnown(t *testing.T) {
	b, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"brands.in_use"}
	for _, p := range catalog.BrandProblems {
		keys = append(keys, "brands.invalid."+p)
	}
	for _, key := range keys {
		for _, lang := range b.Langs() {
			if !b.Locale(lang).Has(key) {
				t.Errorf("key %q is missing from the %s catalog", key, lang)
			}
		}
	}
}

func TestMonogram(t *testing.T) {
	for name, want := range map[string]string{
		"Ikea": "IKEA", "Leroy Merlin": "LM", "Decathlon": "DEC", "Fnac Darty": "FD", "C&A": "CA",
		"la Grande Récré du Jouet": "LGR", "été": "ÉTÉ", "": "", "!!": "",
	} {
		if got := monogram(name); got != want {
			t.Errorf("monogram(%q) = %q, want %q", name, got, want)
		}
	}
}
