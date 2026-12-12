package card

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Aohzan/kartenn/internal/secret"
)

// A made-up PDF and PNG: enough for the sniffing.
var (
	pdfFile = []byte("%PDF-1.7\n% made-up e-card\n1 0 obj << >> endobj\ntrailer << >>\n%%EOF\n")
	pngFile = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...)
)

func TestFileName(t *testing.T) {
	for in, want := range map[string]string{
		"e-card.pdf":                      "e-card.pdf",
		"  Bon d’achat.pdf ":              "Bon d’achat.pdf",
		"../../etc/passwd":                "passwd",
		`C:\Users\me\ticket.png`:          "ticket.png",
		"evil\u202egpj.pdf":               "evilgpj.pdf",
		"line\nbreak.pdf":                 "linebreak.pdf",
		"bad\xffutf8.pdf":                 "badutf8.pdf",
		"":                                "attachment",
		"..":                              "attachment",
		"dir/":                            "attachment",
		strings.Repeat("é", 200) + ".pdf": strings.Repeat("é", MaxFileName-4) + ".pdf",
		strings.Repeat("x", 130) + ".toolongextension": strings.Repeat("x", MaxFileName),
	} {
		if got := FileName(in); got != want {
			t.Errorf("FileName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAttachments(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, _ := f.user("Alice")
	bob, _ := f.user("Bob")
	eve, _ := f.user("Eve")
	foyer := f.shared(alice, bob)
	id := f.create(alice, giftInput(foyer))

	pdf, err := f.store.Attach(ctx, bob, id, "e-card.pdf", pdfFile)
	if err != nil {
		t.Fatal(err)
	}
	png, err := f.store.Attach(ctx, alice, id, "photo.png", pngFile)
	if err != nil {
		t.Fatal(err)
	}
	// Sealed on disk, private to the server.
	sealed, err := os.ReadFile(filepath.Join(f.files, strconv.FormatInt(pdf, 10)))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("made-up e-card")) || bytes.HasPrefix(sealed, []byte("%PDF")) {
		t.Error("the attachment is stored in clear")
	}
	if info, err := os.Stat(f.files); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("attachments directory: %v, %v", info.Mode(), err)
	}

	list, err := f.store.Attachments(ctx, alice, id)
	if err != nil || len(list) != 2 {
		t.Fatalf("Attachments = %v, %v", list, err)
	}
	if a := list[0]; a.ID != pdf || a.Name != "e-card.pdf" || a.Type != "application/pdf" || a.Size != int64(len(pdfFile)) || a.CreatedByName != "Bob" {
		t.Errorf("attachment = %+v", a)
	}
	if list[1].Type != "image/png" {
		t.Errorf("type of the PNG = %q", list[1].Type)
	}
	a, data, err := f.store.OpenAttachment(ctx, alice, id, pdf)
	if err != nil || !bytes.Equal(data, pdfFile) || a.Name != "e-card.pdf" {
		t.Errorf("OpenAttachment = %+v, %d bytes, %v", a, len(data), err)
	}

	// Only members, and only through the card of the attachment.
	other := f.create(alice, giftInput(foyer))
	for name, err := range map[string]error{
		"list":         func() error { _, err := f.store.Attachments(ctx, eve, id); return err }(),
		"open":         func() error { _, _, err := f.store.OpenAttachment(ctx, eve, id, pdf); return err }(),
		"attach":       func() error { _, err := f.store.Attach(ctx, eve, id, "x.pdf", pdfFile); return err }(),
		"delete":       f.store.DeleteAttachment(ctx, eve, id, pdf),
		"other card":   func() error { _, _, err := f.store.OpenAttachment(ctx, alice, other, pdf); return err }(),
		"delete other": f.store.DeleteAttachment(ctx, alice, other, pdf),
	} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", name, err)
		}
	}

	// A file moved to another attachment does not open: the purpose binds
	// it to its id.
	if err := os.WriteFile(filepath.Join(f.files, strconv.FormatInt(png, 10)), sealed, 0o600); err != nil { //nolint:gosec // G703: test path
		t.Fatal(err)
	}
	if _, _, err := f.store.OpenAttachment(ctx, alice, id, png); !errors.Is(err, secret.ErrCorrupt) {
		t.Errorf("swapped file: %v, want ErrCorrupt", err)
	}

	// Refused files.
	var inv Invalid
	for name, tc := range map[string]struct {
		data    []byte
		problem string
	}{
		"empty": {nil, "file.empty"},
		"text":  {[]byte("<html><script>alert(1)</script>"), "file.type"},
		"large": {append(append([]byte{}, pdfFile...), make([]byte, MaxFileSize)...), "file.size"},
	} {
		if _, err := f.store.Attach(ctx, alice, id, name, tc.data); !errors.As(err, &inv) || inv["file"] != tc.problem {
			t.Errorf("%s: %v, want %s", name, err, tc.problem)
		}
	}
	for range MaxFiles {
		if _, err := f.store.Attach(ctx, alice, other, "e-card.pdf", pdfFile); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.store.Attach(ctx, alice, other, "e-card.pdf", pdfFile); !errors.As(err, &inv) || inv["file"] != "file.count" {
		t.Errorf("too many files: %v", err)
	}
	for _, p := range inv {
		if !contains(FileProblems, p) {
			t.Errorf("problem %q is not in FileProblems", p)
		}
	}

	// Deleting an attachment, then the card, removes the files.
	if err := f.store.DeleteAttachment(ctx, bob, id, png); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.files, strconv.FormatInt(png, 10))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file of the deleted attachment: %v", err)
	}
	if err := f.store.Delete(ctx, alice, other); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Delete(ctx, alice, id); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(f.files); err != nil || len(entries) != 0 {
		t.Errorf("files left after deleting the cards: %d, %v", len(entries), err)
	}
	var rows int
	if err := f.db.QueryRowContext(ctx, "SELECT count(*) FROM attachments").Scan(&rows); err != nil || rows != 0 {
		t.Errorf("attachments left: %d, %v", rows, err)
	}

	// Without a directory or a key, no attachment.
	if _, err := NewStore(f.db, f.keys, nil).Attach(ctx, alice, id, "x.pdf", pdfFile); !errors.Is(err, ErrNoFiles) {
		t.Errorf("without directory: %v, want ErrNoFiles", err)
	}
	if _, err := NewStore(f.db, nil, nil).WithFiles(f.files).Attach(ctx, alice, id, "x.pdf", pdfFile); !errors.Is(err, ErrNoKey) {
		t.Errorf("without key: %v, want ErrNoKey", err)
	}
}

func TestSweepFiles(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if n, err := f.store.SweepFiles(ctx); err != nil || n != 0 {
		t.Errorf("SweepFiles without directory = %d, %v", n, err)
	}
	alice, personal := f.user("Alice")
	id := f.create(alice, giftInput(personal))
	kept, err := f.store.Attach(ctx, alice, id, "e-card.pdf", pdfFile)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-sweepAge - time.Minute)
	for _, name := range []string{"999", "998.tmp", "997"} {
		path := filepath.Join(f.files, name)
		if err := os.WriteFile(path, []byte("stray"), 0o600); err != nil {
			t.Fatal(err)
		}
		if name != "997" {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	// 997 is recent: it may be an upload about to commit.
	if n, err := f.store.SweepFiles(ctx); err != nil || n != 2 {
		t.Errorf("SweepFiles = %d, %v; want 2", n, err)
	}
	if _, err := os.Stat(filepath.Join(f.files, "997")); err != nil {
		t.Errorf("the recent stray file was swept: %v", err)
	}
	if _, _, err := f.store.OpenAttachment(ctx, alice, id, kept); err != nil {
		t.Errorf("the attachment was swept: %v", err)
	}
}

func TestRotateKeyWithAttachments(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	id := f.create(alice, giftInput(personal))
	att, err := f.store.Attach(ctx, alice, id, "e-card.pdf", pdfFile)
	if err != nil {
		t.Fatal(err)
	}
	newKey := newKey(t)
	both, _ := secret.NewKeyring(newKey, f.keyBytes)
	during := NewStore(f.db, both, nil).WithFiles(f.files)
	if stale, err := during.CheckKeys(ctx); err != nil || stale != 3 {
		t.Errorf("CheckKeys during the rotation: %d stale, %v; want 3", stale, err)
	}
	r, err := during.RotateKey(ctx)
	if err != nil || r.Files != 1 {
		t.Fatalf("RotateKey = %+v, %v", r, err)
	}
	after, _ := secret.NewKeyring(newKey)
	store := NewStore(f.db, after, nil).WithFiles(f.files)
	if stale, err := store.CheckKeys(ctx); err != nil || stale != 0 {
		t.Errorf("CheckKeys after the rotation: %d stale, %v", stale, err)
	}
	if _, data, err := store.OpenAttachment(ctx, alice, id, att); err != nil || !bytes.Equal(data, pdfFile) {
		t.Errorf("attachment after the rotation: %v", err)
	}
	// A truncated or damaged file is logged and skipped, not fatal.
	second, err := store.Attach(ctx, alice, id, "photo.png", pngFile)
	if err != nil {
		t.Fatal(err)
	}
	third, err := store.Attach(ctx, alice, id, "photo.png", pngFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.files, strconv.FormatInt(second, 10)), []byte("abc"), 0o600); err != nil { //nolint:gosec // G703: test path
		t.Fatal(err)
	}
	damaged, _ := os.ReadFile(filepath.Join(f.files, strconv.FormatInt(third, 10))) //nolint:gosec // G304: test path
	damaged[len(damaged)-1] ^= 0xff
	if err := os.WriteFile(filepath.Join(f.files, strconv.FormatInt(third, 10)), damaged, 0o600); err != nil { //nolint:gosec // G703: test path
		t.Fatal(err)
	}
	if _, err := store.CheckKeys(ctx); err != nil {
		t.Errorf("CheckKeys with damaged files: %v", err)
	}
	if _, err := store.RotateKey(ctx); err != nil {
		t.Errorf("RotateKey with damaged files: %v", err)
	}
	// A missing file is logged, not fatal: its content is lost anyway.
	if err := os.Remove(filepath.Join(f.files, strconv.FormatInt(att, 10))); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CheckKeys(ctx); err != nil {
		t.Errorf("CheckKeys with a missing file: %v", err)
	}
	if _, err := during.RotateKey(ctx); err != nil {
		t.Errorf("RotateKey with a missing file: %v", err)
	}
}

func TestAttachmentIDsAreNotReused(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	alice, personal := f.user("Alice")
	id := f.create(alice, giftInput(personal))
	first, err := f.store.Attach(ctx, alice, id, "e-card.pdf", pdfFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.DeleteAttachment(ctx, alice, id, first); err != nil {
		t.Fatal(err)
	}
	if second, err := f.store.Attach(ctx, alice, id, "e-card.pdf", pdfFile); err != nil || second == first {
		t.Errorf("the id of a deleted attachment was reused: %d, %v", second, err)
	}
}
