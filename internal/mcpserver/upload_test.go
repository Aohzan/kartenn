package mcpserver

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/card"
)

var pdf = []byte("%PDF-1.4\n1 0 obj << >> endobj\ntrailer << >>\n%%EOF\n")

// post sends a file to an upload URL, as curl -F does, and returns the
// status and the JSON answer.
func (f *fixture) post(target, field, name string, data []byte) (int, map[string]any) {
	f.t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		f.t.Fatal(err)
	}
	if u.Host != base.Host || !strings.HasPrefix(u.Path, UploadPath) {
		f.t.Fatalf("upload URL %s", target)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	w, err := mw.CreateFormFile(field, name)
	if err != nil {
		f.t.Fatal(err)
	}
	_, _ = w.Write(data)
	_ = mw.Close()
	req, _ := http.NewRequestWithContext(f.t.Context(), http.MethodPost, f.srv.URL+u.Path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		f.t.Fatalf("answer %d: %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		f.t.Error("the answer may be cached")
	}
	return resp.StatusCode, out
}

func TestUploadIsSingleUse(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	cs := f.session(f.key(alice, true))
	id := cardID(createdCard(t, f.ok(cs, "create_card", giftArgs())))
	prepared := f.ok(cs, "prepare_attachment_upload", map[string]any{"card_id": id})
	target := prepared["url"].(string)
	if !strings.Contains(prepared["curl"].(string), "file=@") || prepared["expires_at"] != "2026-12-01T09:45:00Z" {
		t.Errorf("prepared = %v", prepared)
	}

	status, out := f.post(target, "file", "e-card.pdf", pdf)
	if status != http.StatusCreated || out["name"] != "e-card.pdf" || int64(out["card_id"].(float64)) != id {
		t.Fatalf("upload: %d %v", status, out)
	}
	files, err := f.cards.Attachments(t.Context(), alice, id)
	if err != nil || len(files) != 1 || files[0].Type != "application/pdf" || files[0].CreatedBy != alice {
		t.Fatalf("attachments = %v, %v", files, err)
	}
	_, data, err := f.cards.OpenAttachment(t.Context(), alice, id, files[0].ID)
	if err != nil || !bytes.Equal(data, pdf) {
		t.Errorf("content = %q, %v", data, err)
	}
	if tool, outcome, logged := f.lastCall(); tool != uploadTool || outcome != "ok" || logged != id {
		t.Errorf("logged %s %s %d", tool, outcome, logged)
	}

	if status, out := f.post(target, "file", "again.pdf", pdf); status != http.StatusNotFound {
		t.Errorf("second upload: %d %v", status, out)
	}
	if status, _ := f.post(base.JoinPath(UploadPath+"AAAAAAAAAAAAAAAAAAAAAAAAAA").String(), "file", "x.pdf", pdf); status != http.StatusNotFound {
		t.Errorf("unknown token: %d", status)
	}
	if files, _ := f.cards.Attachments(t.Context(), alice, id); len(files) != 1 {
		t.Errorf("%d attachments, want 1", len(files))
	}
	f.checkLogs()
}

func TestUploadExpires(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	cs := f.session(f.key(alice, true))
	id := cardID(createdCard(t, f.ok(cs, "create_card", giftArgs())))
	target := f.ok(cs, "prepare_attachment_upload", map[string]any{"card_id": id})["url"].(string)
	f.advance(apikey.UploadTTL)
	if status, out := f.post(target, "file", "e-card.pdf", pdf); status != http.StatusGone {
		t.Errorf("expired upload: %d %v", status, out)
	}
}

func TestUploadRefusesFiles(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	cs := f.session(f.key(alice, true))
	id := cardID(createdCard(t, f.ok(cs, "create_card", giftArgs())))
	target := f.ok(cs, "prepare_attachment_upload", map[string]any{"card_id": id})["url"].(string)

	for name, tt := range map[string]struct {
		field, file string
		data        []byte
		status      int
		want        string
	}{
		"text":     {"file", "notes.txt", []byte("not a pdf"), http.StatusUnsupportedMediaType, "PDF, PNG, JPEG or WebP"},
		"svg":      {"file", "logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), http.StatusUnsupportedMediaType, "PDF"},
		"empty":    {"file", "empty.pdf", nil, http.StatusBadRequest, "empty"},
		"field":    {"document", "e-card.pdf", pdf, http.StatusBadRequest, "multipart field file"},
		"too big":  {"file", "big.pdf", append(bytes.Clone(pdf), make([]byte, card.MaxFileSize)...), http.StatusRequestEntityTooLarge, "10 MB"},
		"too huge": {"file", "huge.pdf", make([]byte, card.MaxFileSize+2*uploadOverhead), http.StatusRequestEntityTooLarge, "10 MB"},
	} {
		status, out := f.post(target, tt.field, tt.file, tt.data)
		if status != tt.status || !strings.Contains(out["error"].(string), tt.want) {
			t.Errorf("%s: %d %v, want %d %q", name, status, out, tt.status, tt.want)
		}
	}
	if _, outcome, _ := f.lastCall(); outcome != "error" {
		t.Errorf("logged %s", outcome)
	}
	// A refused file leaves the URL usable.
	if status, out := f.post(target, "file", "e-card.pdf", pdf); status != http.StatusCreated {
		t.Errorf("upload after refused files: %d %v", status, out)
	}
}

func TestUploadNeedsAKeyThatWrites(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	raw := f.key(alice, true)
	cs := f.session(raw)
	id := cardID(createdCard(t, f.ok(cs, "create_card", giftArgs())))
	target := f.ok(cs, "prepare_attachment_upload", map[string]any{"card_id": id})["url"].(string)
	k, err := f.keys.Lookup(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.keys.Revoke(t.Context(), alice, k.ID); err != nil {
		t.Fatal(err)
	}
	if status, out := f.post(target, "file", "e-card.pdf", pdf); status != http.StatusForbidden {
		t.Errorf("upload of a revoked key: %d %v", status, out)
	}

	// A read-only key prepares nothing.
	read := f.session(f.key(alice, false))
	if text := f.fail(read, "prepare_attachment_upload", map[string]any{"card_id": id}); !strings.Contains(text, "read-only") {
		t.Errorf("read-only key: %q", text)
	}
}

func TestUploadToACardLeftByTheUser(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	bob, _ := f.user("Bob")
	family := f.shared(alice, bob)
	as := f.session(f.key(alice, true))
	args := giftArgs()
	args["wallet_id"] = family
	id := cardID(createdCard(t, f.ok(as, "create_card", args)))
	target := f.ok(f.session(f.key(bob, true)), "prepare_attachment_upload", map[string]any{"card_id": id})["url"].(string)
	if _, err := f.wallets.Leave(t.Context(), bob, family); err != nil {
		t.Fatal(err)
	}
	if status, out := f.post(target, "file", "e-card.pdf", pdf); status != http.StatusNotFound {
		t.Errorf("upload after leaving the wallet: %d %v", status, out)
	}
}

func TestPrepareUploadLimitsTheFiles(t *testing.T) {
	f := newFixture(t)
	alice, _ := f.user("Alice")
	cs := f.session(f.key(alice, true))
	id := cardID(createdCard(t, f.ok(cs, "create_card", giftArgs())))
	for range card.MaxFiles {
		if _, err := f.cards.Attach(t.Context(), alice, id, "e-card.pdf", pdf); err != nil {
			t.Fatal(err)
		}
	}
	if text := f.fail(cs, "prepare_attachment_upload", map[string]any{"card_id": id}); !strings.Contains(text, "10 files") {
		t.Errorf("error = %q", text)
	}
	// Expired uploads are dropped when another is prepared.
	args := giftArgs()
	args["allow_duplicate"] = true
	other := cardID(createdCard(t, f.ok(cs, "create_card", args)))
	f.ok(cs, "prepare_attachment_upload", map[string]any{"card_id": other})
	f.advance(time.Hour)
	f.ok(cs, "prepare_attachment_upload", map[string]any{"card_id": other})
	var n int
	if err := f.db.QueryRowContext(t.Context(), "SELECT count(*) FROM api_uploads").Scan(&n); err != nil || n != 1 {
		t.Errorf("%d uploads, %v", n, err)
	}
}
