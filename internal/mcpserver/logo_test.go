package mcpserver

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/catalog"
)

// pngImage encodes a w x h PNG.
func pngImage(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 0xd4, G: 0xff, B: 0x3a, A: 0xff})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBrandLogoUpload(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	bob, _ := f.user("Bob")
	brand, err := f.catalog.CreateBrand(t.Context(), alice, catalog.BrandInput{Name: "Ikea", Color: "#0058a3"})
	if err != nil {
		t.Fatal(err)
	}
	cs := f.session(f.key(bob, true))
	prepared := f.ok(cs, "prepare_brand_logo_upload", map[string]any{"brand_id": brand})
	target := prepared["url"].(string)
	if prepared["expires_at"] != "2026-12-01T09:45:00Z" || prepared["max_bytes"] != float64(catalog.MaxLogoSize) ||
		!strings.Contains(prepared["curl"].(string), "file=@") {
		t.Errorf("prepared = %v", prepared)
	}
	f.checkLastCall("prepare_brand_logo_upload", "ok")

	logo := pngImage(t, 64, 32)
	status, out := f.post(target, "file", "ikea.png", logo)
	b, _ := out["brand"].(map[string]any)
	if status != http.StatusCreated || b == nil || id(b) != brand || b["logo"] != true || b["version"] != 2.0 {
		t.Fatalf("upload: %d %v", status, out)
	}
	stored, data, err := f.catalog.Logo(t.Context(), brand)
	if err != nil || stored.LogoType != "image/png" || !bytes.Equal(data, logo) {
		t.Fatalf("logo = %v %d bytes, %v", stored, len(data), err)
	}
	if by := f.updatedBy("brands", brand); by != bob {
		t.Errorf("updated_by = %d, want %d", by, bob)
	}
	if tool, outcome, card := f.lastCall(); tool != logoTool || outcome != "ok" || card != 0 {
		t.Errorf("logged %s %s %d", tool, outcome, card)
	}
	if !f.logged("brand logo changed", "brand="+itoa(brand), "user="+itoa(bob), "logo=\" -> image/png\"", "size=") {
		t.Errorf("no change in the log:\n%s", f.logs)
	}
	// Single use.
	if status, out := f.post(target, "file", "ikea.png", logo); status != http.StatusNotFound {
		t.Errorf("second upload: %d %v", status, out)
	}
	f.checkLogs()
}

func TestBrandLogoUploadRefusesFiles(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	brand, err := f.catalog.CreateBrand(t.Context(), alice, catalog.BrandInput{Name: "Ikea", Color: "#0058a3"})
	if err != nil {
		t.Fatal(err)
	}
	cs := f.session(f.key(alice, true))
	target := f.ok(cs, "prepare_brand_logo_upload", map[string]any{"brand_id": brand})["url"].(string)
	var gifData bytes.Buffer
	if err := gif.Encode(&gifData, image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White}), nil); err != nil {
		t.Fatal(err)
	}
	damaged := pngImage(t, 64, 64)
	damaged = damaged[:len(damaged)-30]
	for name, tt := range map[string]struct {
		field  string
		data   []byte
		status int
		want   string
	}{
		"gif":      {"file", gifData.Bytes(), http.StatusUnsupportedMediaType, "PNG or JPEG"},
		"svg":      {"file", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), http.StatusUnsupportedMediaType, "PNG or JPEG"},
		"empty":    {"file", nil, http.StatusBadRequest, "empty"},
		"field":    {"logo", pngImage(t, 8, 8), http.StatusBadRequest, "multipart field file"},
		"wide":     {"file", pngImage(t, catalog.MaxLogoSide+1, 1), http.StatusBadRequest, "1024 pixels"},
		"damaged":  {"file", damaged, http.StatusBadRequest, "does not decode"},
		"too big":  {"file", append(pngImage(t, 8, 8), make([]byte, catalog.MaxLogoSize)...), http.StatusRequestEntityTooLarge, "256 KB"},
		"too huge": {"file", make([]byte, catalog.MaxLogoSize+2*uploadOverhead), http.StatusRequestEntityTooLarge, "256 KB"},
	} {
		status, out := f.post(target, tt.field, "logo", tt.data)
		if status != tt.status || !strings.Contains(out["error"].(string), tt.want) {
			t.Errorf("%s: %d %v, want %d %q", name, status, out, tt.status, tt.want)
		}
		f.checkLastCall(logoTool, "error")
	}
	if b, err := f.catalog.Brand(t.Context(), brand); err != nil || b.HasLogo() || b.Version != 1 {
		t.Errorf("brand after refused files = %v, %v", b, err)
	}
	// A refused file leaves the URL usable.
	if status, out := f.post(target, "file", "logo.png", pngImage(t, 8, 8)); status != http.StatusCreated {
		t.Errorf("upload after refused files: %d %v", status, out)
	}
}

func TestBrandLogoUploadNeedsTheBrandAndAKeyThatWrites(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	brand, err := f.catalog.CreateBrand(t.Context(), alice, catalog.BrandInput{Name: "Ikea", Color: "#0058a3"})
	if err != nil {
		t.Fatal(err)
	}
	raw := f.key(alice, true)
	cs := f.session(raw)
	if text := f.fail(cs, "prepare_brand_logo_upload", map[string]any{"brand_id": 9999}); !strings.Contains(text, "brand not found") {
		t.Errorf("unknown brand: %q", text)
	}
	target := f.ok(cs, "prepare_brand_logo_upload", map[string]any{"brand_id": brand})["url"].(string)
	expired := f.ok(cs, "prepare_brand_logo_upload", map[string]any{"brand_id": brand})["url"].(string)

	// A deleted brand takes its uploads with it.
	other, err := f.catalog.CreateBrand(t.Context(), alice, catalog.BrandInput{Name: "Fnac", Color: "#e1a925"})
	if err != nil {
		t.Fatal(err)
	}
	gone := f.ok(cs, "prepare_brand_logo_upload", map[string]any{"brand_id": other})["url"].(string)
	if _, err := f.catalog.DeleteBrand(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	if status, out := f.post(gone, "file", "logo.png", pngImage(t, 8, 8)); status != http.StatusNotFound {
		t.Errorf("upload to a deleted brand: %d %v", status, out)
	}

	k, err := f.keys.Lookup(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.keys.Revoke(t.Context(), alice, k.ID); err != nil {
		t.Fatal(err)
	}
	if status, out := f.post(target, "file", "logo.png", pngImage(t, 8, 8)); status != http.StatusForbidden {
		t.Errorf("upload of a revoked key: %d %v", status, out)
	}
	// A key turned read-only no longer uploads.
	readOnly := f.key(alice, true)
	readTarget := f.ok(f.session(readOnly), "prepare_brand_logo_upload", map[string]any{"brand_id": brand})["url"].(string)
	if _, err := f.db.ExecContext(t.Context(), "UPDATE api_keys SET can_write = FALSE WHERE prefix = $1", strings.Split(readOnly, "_")[1]); err != nil {
		t.Fatal(err)
	}
	if status, out := f.post(readTarget, "file", "logo.png", pngImage(t, 8, 8)); status != http.StatusForbidden {
		t.Errorf("upload of a key turned read-only: %d %v", status, out)
	}
	f.advance(apikey.UploadTTL)
	if status, out := f.post(expired, "file", "logo.png", pngImage(t, 8, 8)); status != http.StatusGone {
		t.Errorf("expired upload: %d %v", status, out)
	}
	if b, _ := f.catalog.Brand(t.Context(), brand); b.HasLogo() {
		t.Error("a revoked key set a logo")
	}
}

func TestBrandLogoUploadOfABrandDeletedAfterTheClaim(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	brand, err := f.catalog.CreateBrand(t.Context(), alice, catalog.BrandInput{Name: "Ikea", Color: "#0058a3"})
	if err != nil {
		t.Fatal(err)
	}
	cs := f.session(f.key(alice, true))
	target := f.ok(cs, "prepare_brand_logo_upload", map[string]any{"brand_id": brand})["url"].(string)
	token := target[strings.LastIndex(target, "/")+1:]
	u, err := f.keys.ClaimUpload(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.catalog.DeleteBrand(t.Context(), brand); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	w, _ := mw.CreateFormFile("file", "logo.png")
	_, _ = w.Write(pngImage(t, 8, 8))
	_ = mw.Close()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if status, text := f.server.receiveLogo(t.Context(), httptest.NewRecorder(), req, u); status != http.StatusNotFound || !strings.Contains(text, "no longer exists") {
		t.Errorf("receive = %d %q", status, text)
	}
}

func TestRemoveBrandLogoNeedsConfirmation(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	bob, _ := f.user("Bob")
	ctx := t.Context()
	brand, err := f.catalog.CreateBrand(ctx, alice, catalog.BrandInput{Name: "Ikea", Color: "#0058a3"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.catalog.SetLogo(ctx, alice, brand, pngImage(t, 8, 8)); err != nil {
		t.Fatal(err)
	}
	cs := f.session(f.key(bob, true))
	out := f.ok(cs, "remove_brand_logo", map[string]any{"brand_id": brand})
	if b := out["brand"].(map[string]any); out["removed"] != false || b["logo"] != true || b["version"] != 2.0 ||
		!strings.Contains(out["message"].(string), "confirm=true") {
		t.Errorf("preview = %v", out)
	}
	f.checkLastCall("remove_brand_logo", "preview")
	for _, v := range []int{1, 0} {
		if text := f.fail(cs, "remove_brand_logo", map[string]any{"brand_id": brand, "confirm": true, "version": v}); !strings.Contains(text, "brand changed since") {
			t.Errorf("remove at version %d: %q", v, text)
		}
	}
	if b, _ := f.catalog.Brand(ctx, brand); !b.HasLogo() {
		t.Fatal("removed without confirmation")
	}
	out = f.ok(cs, "remove_brand_logo", map[string]any{"brand_id": brand, "confirm": true, "version": 2})
	if out["removed"] != true || out["brand"].(map[string]any)["logo"] != nil {
		t.Errorf("remove = %v", out)
	}
	f.checkLastCall("remove_brand_logo", "ok")
	if b, _ := f.catalog.Brand(ctx, brand); b.HasLogo() || b.Version != 3 {
		t.Errorf("brand = %v", b)
	}
	if by := f.updatedBy("brands", brand); by != bob {
		t.Errorf("updated_by = %d, want %d", by, bob)
	}
	if !f.logged("brand logo removed", "brand="+itoa(brand), "user="+itoa(bob), "logo=\"image/png -> \"") {
		t.Errorf("no removal in the log:\n%s", f.logs)
	}
	// Without a logo, nothing is removed, confirmed or not.
	if out := f.ok(cs, "remove_brand_logo", map[string]any{"brand_id": brand}); out["removed"] != false || !strings.Contains(out["message"].(string), "no logo") {
		t.Errorf("without a logo = %v", out)
	}
	f.checkLastCall("remove_brand_logo", "preview")
	if out := f.ok(cs, "remove_brand_logo", map[string]any{"brand_id": brand, "confirm": true}); out["removed"] != false || !strings.Contains(out["message"].(string), "no logo") {
		t.Errorf("confirmed without a logo = %v", out)
	}
	f.checkLastCall("remove_brand_logo", "ok")
	if b, _ := f.catalog.Brand(ctx, brand); b.Version != 3 {
		t.Errorf("brand changed by a removal of nothing: %v", b)
	}
	if text := f.fail(cs, "remove_brand_logo", map[string]any{"brand_id": 9999, "confirm": true}); !strings.Contains(text, "brand not found") {
		t.Errorf("unknown brand: %q", text)
	}
}
