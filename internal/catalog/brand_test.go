package catalog

import (
	"bytes"
	"database/sql"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/barcode"
	"github.com/Aohzan/kartenn/internal/db"
)

// fixture is a catalog store on a fresh database, with a user and a
// settable clock.
type fixture struct {
	t     *testing.T
	store *Store
	user  int64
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
	f := &fixture{t: t, now: time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)}
	f.store = NewStore(database, func() time.Time { return f.now })
	if err := database.QueryRowContext(t.Context(),
		"INSERT INTO users (name, oidc_issuer, oidc_sub) VALUES ('Alice', 'https://auth.example.org', 'alice') RETURNING id").
		Scan(&f.user); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) brand(name string) int64 {
	f.t.Helper()
	id, err := f.store.CreateBrand(f.t.Context(), f.user, BrandInput{Name: name, Color: "#0058A3", BarcodeFormat: barcode.Code128})
	if err != nil {
		f.t.Fatalf("create brand %s: %v", name, err)
	}
	return id
}

// pngImage is a small PNG logo.
func pngImage(t *testing.T) []byte { return pngOf(t, 4, 4) }

func pngOf(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBrands(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.brand("  Ikea ")
	b, err := f.store.Brand(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if b.Name != "Ikea" || b.Color != "#0058a3" || b.BarcodeFormat != barcode.Code128 || b.HasLogo() || b.Version != 1 ||
		!b.CreatedAt.Equal(f.now) {
		t.Errorf("brand = %+v", b)
	}
	// Names are unique whatever their case.
	var inv Invalid
	if _, err := f.store.CreateBrand(ctx, f.user, BrandInput{Name: "IKEA", Color: "#000000"}); !errors.As(err, &inv) || inv["name"] != "name.taken" {
		t.Errorf("create a taken name: %v", err)
	}
	fnac := f.brand("Fnac")
	if _, err := f.store.UpdateBrand(ctx, f.user, fnac, 1, BrandInput{Name: "ikea", Color: "#000000"}); !errors.As(err, &inv) || inv["name"] != "name.taken" {
		t.Errorf("rename to a taken name: %v", err)
	}

	f.now = f.now.Add(time.Hour)
	if _, err := f.store.UpdateBrand(ctx, f.user, id, 1, BrandInput{Name: "IKEA", Color: "#FFDB00"}); err != nil {
		t.Fatal(err)
	}
	if b, err = f.store.Brand(ctx, id); err != nil || b.Name != "IKEA" || b.Color != "#ffdb00" || b.BarcodeFormat != barcode.None ||
		b.Version != 2 || !b.UpdatedAt.Equal(f.now) {
		t.Errorf("updated brand = %+v (%v)", b, err)
	}
	if _, err := f.store.UpdateBrand(ctx, f.user, id, 1, BrandInput{Name: "Ikea", Color: "#000000"}); !errors.Is(err, ErrConflict) {
		t.Errorf("update of an old version: %v, want ErrConflict", err)
	}
	if _, err := f.store.UpdateBrand(ctx, f.user, 999, 1, BrandInput{Name: "Nope", Color: "#000000"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update of a missing brand: %v, want ErrNotFound", err)
	}

	list, err := f.store.Brands(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "Fnac" || list[1].Name != "IKEA" {
		t.Errorf("brands = %+v (%v)", list, err)
	}
	if _, err := f.store.DeleteBrand(ctx, fnac); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Brand(ctx, fnac); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted brand: %v", err)
	}
	if _, err := f.store.DeleteBrand(ctx, fnac); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete again: %v, want ErrNotFound", err)
	}
}

func TestBrandValidation(t *testing.T) {
	f := newFixture(t)
	for name, c := range map[string]struct {
		in    BrandInput
		field string
	}{
		"no name":      {BrandInput{Name: " ", Color: "#000000"}, "name"},
		"long name":    {BrandInput{Name: strings.Repeat("é", MaxName+1), Color: "#000000"}, "name"},
		"control":      {BrandInput{Name: "Ik\u202eea", Color: "#000000"}, "name"},
		"no color":     {BrandInput{Name: "Ikea"}, "color"},
		"short color":  {BrandInput{Name: "Ikea", Color: "#fff"}, "color"},
		"named color":  {BrandInput{Name: "Ikea", Color: "red"}, "color"},
		"format":       {BrandInput{Name: "Ikea", Color: "#000000", BarcodeFormat: "code11"}, "barcode_format"},
		"css escaping": {BrandInput{Name: "Ikea", Color: "#00000g"}, "color"},
	} {
		var inv Invalid
		if _, err := f.store.CreateBrand(t.Context(), f.user, c.in); !errors.As(err, &inv) || inv[c.field] == "" {
			t.Errorf("%s: %v, want an invalid %s", name, err, c.field)
		}
	}
}

func TestLogo(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	id := f.brand("Ikea")
	if _, _, err := f.store.Logo(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Errorf("logo of a brand without one: %v", err)
	}
	logo := pngImage(t)
	if err := f.store.SetLogo(ctx, f.user, id, logo); err != nil {
		t.Fatal(err)
	}
	b, data, err := f.store.Logo(ctx, id)
	if err != nil || !bytes.Equal(data, logo) || b.LogoType != "image/png" || b.Version != 2 || !b.HasLogo() {
		t.Errorf("logo: %+v, %d bytes (%v)", b, len(data), err)
	}
	var inv Invalid
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"empty": {nil, "logo.empty"},
		"large": {append(bytes.Clone(logo), make([]byte, MaxLogoSize)...), "logo.size"},
		"svg":   {[]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), "logo.type"},
		"pdf":   {[]byte("%PDF-1.7\n"), "logo.type"},
		"webp":  {[]byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00"), "logo.type"},
		"wide":  {pngOf(t, MaxLogoSide+1, 1), "logo.dimensions"},
		// A header that claims a huge image, in a few bytes.
		"claims": {append(bytes.Clone(logo[:16]), 0, 1, 0, 0, 0, 0, 0, 1), "logo.damaged"},
		"cut":    {logo[:len(logo)-20], "logo.damaged"},
		"jpeg":   {[]byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00"), "logo.damaged"},
	} {
		if err := f.store.SetLogo(ctx, f.user, id, c.data); !errors.As(err, &inv) || inv["logo"] != c.want {
			t.Errorf("%s logo: %v, want %s", name, err, c.want)
		}
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, MaxLogoSide, 8)), nil); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetLogo(ctx, f.user, id, jpg.Bytes()); err != nil {
		t.Errorf("JPEG logo: %v", err)
	}
	if err := f.store.SetLogo(ctx, f.user, id, logo); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetLogo(ctx, f.user, 999, logo); !errors.Is(err, ErrNotFound) {
		t.Errorf("logo of a missing brand: %v", err)
	}
	if err := f.store.DeleteLogo(ctx, f.user, id, 3); !errors.Is(err, ErrConflict) {
		t.Errorf("delete the logo at another version: %v, want ErrConflict", err)
	}
	if err := f.store.DeleteLogo(ctx, f.user, 999, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete the logo of a missing brand: %v", err)
	}
	if err := f.store.DeleteLogo(ctx, f.user, id, 4); err != nil {
		t.Fatal(err)
	}
	if b, err := f.store.Brand(ctx, id); err != nil || b.HasLogo() || b.Version != 5 {
		t.Errorf("logo removed: %+v (%v)", b, err)
	}
}

func TestEnsureBrand(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	ikea := f.brand("Ikea")
	tx, err := f.store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if id, created, err := EnsureBrand(ctx, tx, f.user, "IKEA", barcode.QR, f.now); err != nil || id != ikea || created {
		t.Errorf("existing brand: %d %v (%v)", id, created, err)
	}
	id, created, err := EnsureBrand(ctx, tx, f.user, "Fnac", "bogus", f.now)
	if err != nil || !created {
		t.Fatalf("new brand: %d %v (%v)", id, created, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if b, err := f.store.Brand(ctx, id); err != nil || b.Name != "Fnac" || b.Color != DefaultColor("Fnac") || b.BarcodeFormat != barcode.None {
		t.Errorf("created brand = %+v (%v)", b, err)
	}
}

func TestOnColor(t *testing.T) {
	for color, want := range map[string]string{
		"#151515": "#ffffff", "#0058a3": "#ffffff", "#3643ba": "#ffffff",
		"#f5b400": Ink, "#ffffff": Ink, "#d4ff3a": Ink, "bogus": Ink,
	} {
		if got := OnColor(color); got != want {
			t.Errorf("OnColor(%s) = %s, want %s", color, got, want)
		}
	}
	for _, c := range Palette {
		if !ValidColor(c) {
			t.Errorf("palette color %q is not valid", c)
		}
	}
}

func TestBrandNamesShareTheirKey(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	ensure := func(name string) (int64, bool) {
		t.Helper()
		var (
			id      int64
			created bool
		)
		err := f.store.tx(ctx, func(tx *sql.Tx) error {
			var err error
			id, created, err = EnsureBrand(ctx, tx, f.user, name, barcode.None, time.Now())
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return id, created
	}
	ecole, created := ensure("École")
	if again, more := ensure("ÉCOLE"); !created || more || again != ecole {
		t.Errorf("École and ÉCOLE (decomposed): %d %d, created %v %v", ecole, again, created, more)
	}
	merlin, _ := ensure("Leroy Merlin")
	if again, more := ensure("leroy   MERLIN"); more || again != merlin {
		t.Errorf("inner spaces make another brand: %d %d", merlin, again)
	}
	var inv Invalid
	if _, err := f.store.CreateBrand(ctx, f.user, BrandInput{Name: "ÉCOLE", Color: "#000000"}); !errors.As(err, &inv) || inv["name"] != "name.taken" {
		t.Errorf("create a taken name: %v", err)
	}
	if _, err := f.store.UpdateBrand(ctx, f.user, merlin, 1, BrandInput{Name: "école", Color: "#000000"}); !errors.As(err, &inv) || inv["name"] != "name.taken" {
		t.Errorf("rename to a taken name: %v", err)
	}
	// An edited brand is no longer implicit: it stays without cards.
	if _, err := f.store.UpdateBrand(ctx, f.user, merlin, 1, BrandInput{Name: "Leroy Merlin", Color: "#000000"}); err != nil {
		t.Fatal(err)
	}
	for id, kept := range map[int64]bool{ecole: false, merlin: true} {
		err := f.store.tx(ctx, func(tx *sql.Tx) error {
			dropped, err := DropImplicitBrand(ctx, tx, id)
			if dropped == kept {
				t.Errorf("brand %d dropped %v", id, dropped)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
