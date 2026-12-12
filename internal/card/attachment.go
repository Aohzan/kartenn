package card

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Aohzan/kartenn/internal/secret"
)

const (
	// MaxFileSize bounds the size of an attachment, in bytes.
	MaxFileSize = 10 << 20
	// MaxFiles bounds the number of attachments of a card.
	MaxFiles = 10
	// MaxFileName bounds the name of an attachment, in characters.
	MaxFileName = 120
	// sweepAge is the age from which SweepFiles removes a stray file: a
	// younger one may belong to an upload whose row is not committed yet.
	sweepAge = 10 * time.Minute
)

// FileTypes are the media types of the attachments, sniffed from their
// content: PDF and images.
var FileTypes = []string{"application/pdf", "image/png", "image/jpeg", "image/webp"}

// FileProblems lists every problem the Invalid of Attach may hold, under
// the field "file".
var FileProblems = []string{"file.empty", "file.size", "file.type", "file.count"}

// ErrNoFiles means that the store has no directory for the attachments.
var ErrNoFiles = errors.New("no directory for the attachments")

// Attachment is a file of a card. Its content is sealed in a file named by
// its id, under a purpose bound to that id.
type Attachment struct {
	ID     int64
	CardID int64
	Name   string
	// Type is the media type sniffed from the content.
	Type string
	Size int64
	// CreatedBy is the member who added it, 0 once deleted.
	CreatedBy     int64
	CreatedByName string
	CreatedAt     time.Time
}

// WithFiles sets the directory of the attachments, created on the first
// one, and returns the store.
func (s *Store) WithFiles(dir string) *Store {
	s.files = dir
	return s
}

func (s *Store) filePath(id int64) string {
	return filepath.Join(s.files, strconv.FormatInt(id, 10))
}

func filePurpose(id int64) string {
	return "card.attachment:" + strconv.FormatInt(id, 10)
}

// FileName cleans the name of an uploaded file: its last element, without
// control characters nor invalid UTF-8, at most MaxFileName characters;
// "attachment" when nothing is left.
func FileName(name string) string {
	name = strings.ToValidUTF8(name, "")
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > MaxFileName {
		// Keep the extension.
		ext := filepath.Ext(name)
		if utf8.RuneCountInString(ext) > 10 {
			ext = ""
		}
		r := []rune(strings.TrimSuffix(name, ext))
		name = string(r[:MaxFileName-utf8.RuneCountInString(ext)]) + ext
	}
	if name == "" || name == "." || name == ".." {
		return "attachment"
	}
	return name
}

// Attach adds a file to a card of a wallet of which the user is a member,
// and returns its id. The content is sealed before it reaches the disk.
func (s *Store) Attach(ctx context.Context, userID, cardID int64, name string, data []byte) (int64, error) {
	if s.keys == nil {
		return 0, ErrNoKey
	}
	if s.files == "" {
		return 0, ErrNoFiles
	}
	kind := http.DetectContentType(data)
	switch {
	case len(data) == 0:
		return 0, Invalid{"file": "file.empty"}
	case len(data) > MaxFileSize:
		return 0, Invalid{"file": "file.size"}
	case !slices.Contains(FileTypes, kind):
		return 0, Invalid{"file": "file.type"}
	}
	if err := os.MkdirAll(s.files, 0o700); err != nil {
		return 0, fmt.Errorf("attachments directory: %w", err)
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.lockCard(ctx, tx, userID, cardID); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM attachments WHERE card_id = $1", cardID).Scan(&n); err != nil {
			return fmt.Errorf("count attachments: %w", err)
		}
		if n >= MaxFiles {
			return Invalid{"file": "file.count"}
		}
		if err := tx.QueryRowContext(ctx,
			"INSERT INTO attachments (card_id, name, type, size, created_by, created_at) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id",
			cardID, FileName(name), kind, len(data), userID, s.now().UTC()).Scan(&id); err != nil {
			return fmt.Errorf("add attachment: %w", err)
		}
		// Written before the commit: a failed commit removes it below, a
		// crash leaves a file that SweepFiles removes.
		return s.writeFile(id, s.keys.Seal(filePurpose(id), data))
	})
	if err != nil {
		if id != 0 {
			s.removeFiles(ctx, id)
		}
		return 0, err
	}
	return id, nil
}

// writeFile writes a sealed file through a temporary file, so that a
// reader never sees half of it, and syncs both the file and the directory
// so that the commit that follows never points to a file lost in a crash.
func (s *Store) writeFile(id int64, sealed []byte) error {
	tmp := s.filePath(id) + ".tmp"
	if err := writeSynced(tmp, sealed); err != nil {
		return fmt.Errorf("write attachment %d: %w", id, err)
	}
	if err := os.Rename(tmp, s.filePath(id)); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write attachment %d: %w", id, err)
	}
	if err := syncDir(s.files); err != nil {
		return fmt.Errorf("write attachment %d: %w", id, err)
	}
	return nil
}

// writeSynced writes a new file and flushes it to the disk; on failure it
// removes it.
func writeSynced(path string, data []byte) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // G304: the name is an integer id
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// syncDir flushes the entries of a directory, such as a rename, to the
// disk.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // G304: the attachments directory
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}

// removeFiles removes the files of deleted attachments. A failure leaves a
// file without its row, which SweepFiles removes at the next start.
func (s *Store) removeFiles(ctx context.Context, ids ...int64) {
	for _, id := range ids {
		if err := os.Remove(s.filePath(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.WarnContext(ctx, "remove attachment", "attachment", id, "error", err)
		}
	}
}

const attachmentColumns = `SELECT a.id, a.card_id, a.name, a.type, a.size, coalesce(a.created_by, 0), coalesce(u.name, ''), a.created_at
FROM attachments a LEFT JOIN users u ON u.id = a.created_by`

func scanAttachment(row interface{ Scan(...any) error }) (Attachment, error) {
	var a Attachment
	err := row.Scan(&a.ID, &a.CardID, &a.Name, &a.Type, &a.Size, &a.CreatedBy, &a.CreatedByName, &a.CreatedAt)
	return a, err
}

// Attachments returns the files of a card of a wallet of which the user is
// a member, in the order they were added.
func (s *Store) Attachments(ctx context.Context, userID, cardID int64) ([]Attachment, error) {
	var list []Attachment
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.get(ctx, tx, userID, cardID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, attachmentColumns+" WHERE a.card_id = $1 ORDER BY a.id", cardID)
		if err != nil {
			return fmt.Errorf("list attachments: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			a, err := scanAttachment(rows)
			if err != nil {
				return fmt.Errorf("list attachments: %w", err)
			}
			list = append(list, a)
		}
		return rows.Err()
	})
	return list, err
}

// OpenAttachment returns a file of a card of a wallet of which the user is
// a member, and its decrypted content.
func (s *Store) OpenAttachment(ctx context.Context, userID, cardID, attachmentID int64) (Attachment, []byte, error) {
	if s.keys == nil {
		return Attachment{}, nil, ErrNoKey
	}
	var a Attachment
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.get(ctx, tx, userID, cardID); err != nil {
			return err
		}
		var err error
		a, err = scanAttachment(tx.QueryRowContext(ctx, attachmentColumns+" WHERE a.id = $1 AND a.card_id = $2", attachmentID, cardID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	if err != nil {
		return Attachment{}, nil, err
	}
	sealed, err := os.ReadFile(s.filePath(a.ID))
	if err != nil {
		return Attachment{}, nil, fmt.Errorf("read attachment %d: %w", a.ID, err)
	}
	data, err := s.keys.Open(filePurpose(a.ID), sealed)
	if err != nil {
		return Attachment{}, nil, fmt.Errorf("open attachment %d: %w", a.ID, err)
	}
	return a, data, nil
}

// DeleteAttachment deletes a file of a card of a wallet of which the user
// is a member.
func (s *Store) DeleteAttachment(ctx context.Context, userID, cardID, attachmentID int64) error {
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := s.lockCard(ctx, tx, userID, cardID); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM attachments WHERE id = $1 AND card_id = $2", attachmentID, cardID)
		if err != nil {
			return fmt.Errorf("delete attachment: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err == nil {
		s.removeFiles(ctx, attachmentID)
	}
	return err
}

// attachmentIDs returns the ids of the attachments of a card.
func attachmentIDs(ctx context.Context, q querier, query string, args ...any) ([]int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list attachments: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list attachments: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SweepFiles removes the files left without their attachment by a crash or
// a failed removal, and the temporary files, once older than sweepAge. It
// runs at startup.
func (s *Store) SweepFiles(ctx context.Context) (int, error) {
	if s.files == "" {
		return 0, nil
	}
	entries, err := os.ReadDir(s.files)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, fmt.Errorf("read attachments directory: %w", err)
	}
	ids, err := attachmentIDs(ctx, s.db, "SELECT id FROM attachments")
	if err != nil {
		return 0, err
	}
	known := map[string]bool{}
	for _, id := range ids {
		known[strconv.FormatInt(id, 10)] = true
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() || known[e.Name()] {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // renamed or removed meanwhile
		} else if err != nil {
			return removed, fmt.Errorf("read a stray attachment: %w", err)
		}
		if time.Since(info.ModTime()) < sweepAge {
			continue
		}
		if err := os.Remove(filepath.Join(s.files, e.Name())); err != nil {
			return removed, fmt.Errorf("remove a stray attachment: %w", err)
		}
		removed++
	}
	return removed, nil
}

// eachFile calls fn with the id and the sealed content of every
// attachment. A missing or truncated file is logged and skipped: its
// content is lost, and refusing to start would not bring it back.
func (s *Store) eachFile(ctx context.Context, fn func(id int64, sealed []byte) error) error {
	if s.files == "" {
		return nil
	}
	ids, err := attachmentIDs(ctx, s.db, "SELECT id FROM attachments ORDER BY id")
	if err != nil {
		return err
	}
	for _, id := range ids {
		sealed, err := os.ReadFile(s.filePath(id))
		if errors.Is(err, fs.ErrNotExist) {
			slog.WarnContext(ctx, "attachment file missing", "attachment", id)
			continue
		}
		if err != nil {
			return fmt.Errorf("read attachment %d: %w", id, err)
		}
		if len(sealed) < secret.Overhead {
			slog.WarnContext(ctx, "attachment file truncated", "attachment", id)
			continue
		}
		if err := fn(id, sealed); err != nil {
			return err
		}
	}
	return nil
}

// rotateFiles seals again with the current key the files that an older
// key sealed, and returns how many.
func (s *Store) rotateFiles(ctx context.Context) (int, error) {
	n := 0
	err := s.eachFile(ctx, func(id int64, sealed []byte) error {
		if keyID, _ := secret.KeyOf(sealed); keyID == s.keys.Current() {
			return nil
		}
		data, err := s.keys.Open(filePurpose(id), sealed)
		if errors.Is(err, secret.ErrCorrupt) {
			// Damaged: sealing it again would not repair it.
			slog.WarnContext(ctx, "attachment file corrupt", "attachment", id)
			return nil
		}
		if err != nil {
			return fmt.Errorf("attachment %d: %w", id, err)
		}
		if err := s.writeFile(id, s.keys.Seal(filePurpose(id), data)); err != nil {
			return err
		}
		n++
		return nil
	})
	return n, err
}
