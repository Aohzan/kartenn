package web

import (
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"

	"github.com/Aohzan/kartenn/internal/card"
)

// uploadOverhead is what a multipart body adds to the file: boundaries and
// headers.
const uploadOverhead = 64 << 10

// attach serves POST /cards/{id}/attachments, a multipart form with the
// file in "file". The file is read in memory, never in a temporary file:
// only its sealed content reaches the disk.
func (s *Server) attach(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := userFrom(ctx)
	// Membership first: a non-member gets 404 whatever the body.
	c, ok := s.readCard(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, card.MaxFileSize+uploadOverhead)
	name, data, err := readUpload(r, card.MaxFileSize)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		s.renderCard(w, r, http.StatusRequestEntityTooLarge, c, "cards.invalid.file.size")
		return
	case err != nil:
		s.renderCard(w, r, http.StatusBadRequest, c, "cards.invalid.file.empty")
		return
	}
	id, err := s.opts.Cards.Attach(ctx, user.ID, c.ID, name, data)
	var inv card.Invalid
	switch {
	case errors.As(err, &inv):
		status := http.StatusBadRequest
		if inv["file"] == "file.size" {
			status = http.StatusRequestEntityTooLarge
		}
		s.renderCard(w, r, status, c, "cards.invalid."+inv["file"])
		return
	case err != nil:
		s.cardError(w, r, err)
		return
	}
	slog.InfoContext(ctx, "attachment added", "card", c.ID, "attachment", id, "user", user.ID, "size", len(data))
	redirect(w, r, cardPath(c.ID))
}

// errNoFile means that the upload holds no "file" part.
var errNoFile = errors.New("no file in the form")

// readUpload reads the name and the content of the "file" part of a
// multipart form, at most limit + 1 bytes of it: the stores refuse a
// larger one.
func readUpload(r *http.Request, limit int64) (string, []byte, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return "", nil, err
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return "", nil, errNoFile
		}
		if err != nil {
			return "", nil, err
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		data, err := io.ReadAll(io.LimitReader(part, limit+1))
		_ = part.Close()
		return part.FileName(), data, err
	}
}

// attachment serves GET /cards/{id}/attachments/{attachment}: the file,
// always downloaded, never shown in a page of the instance.
func (s *Server) attachment(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	attachmentID, ok2 := parseID(r.PathValue("attachment"))
	if !ok || !ok2 {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	a, data, err := s.opts.Cards.OpenAttachment(r.Context(), userFrom(r.Context()).ID, id, attachmentID)
	if err != nil {
		s.cardError(w, r, err)
		return
	}
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": a.Name})
	if disposition == "" {
		disposition = "attachment"
	}
	h := w.Header()
	h.Set("Content-Type", a.Type)
	h.Set("Content-Disposition", disposition)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("Cache-Control", "no-store")
	// Opened in a tab anyway, the file gets no script nor origin.
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	_, _ = w.Write(data) // only fails when the client is gone
}

// deleteAttachment serves POST /cards/{id}/attachments/{attachment}/delete.
func (s *Server) deleteAttachment(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(r.PathValue("id"))
	attachmentID, ok2 := parseID(r.PathValue("attachment"))
	if !ok || !ok2 {
		s.renderError(w, r, http.StatusNotFound)
		return
	}
	user := userFrom(r.Context())
	if err := s.opts.Cards.DeleteAttachment(r.Context(), user.ID, id, attachmentID); err != nil {
		s.cardError(w, r, err)
		return
	}
	slog.InfoContext(r.Context(), "attachment deleted", "card", id, "attachment", attachmentID, "user", user.ID)
	redirect(w, r, cardPath(id))
}
