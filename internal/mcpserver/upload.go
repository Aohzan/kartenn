package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/Aohzan/kartenn/internal/apikey"
	"github.com/Aohzan/kartenn/internal/card"
)

// uploadOverhead is what a multipart body adds to the file: boundaries and
// headers.
const uploadOverhead = 64 << 10

// uploadTool names the uploads in the log of the calls.
const uploadTool = "upload_attachment"

// upload serves POST /mcp/upload/{token}: the file of an upload prepared
// by prepare_attachment_upload, as the multipart field "file". The token
// is the only credential of the request: it works once, within
// apikey.UploadTTL, while the key that prepared it can write. A refused
// file leaves the token usable for another one.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u, err := s.opts.Keys.ClaimUpload(ctx, r.PathValue("token"))
	if errors.Is(err, apikey.ErrUploadNotFound) || errors.Is(err, apikey.ErrUploadExpired) {
		if !s.failed(ctx, clientIP(r), "mcp upload refused: unknown, used or expired url") {
			tooMany(w, failureEvery)
			return
		}
	}
	switch {
	case errors.Is(err, apikey.ErrUploadNotFound):
		uploadError(w, http.StatusNotFound, "unknown or already used upload URL: prepare a new one")
		return
	case errors.Is(err, apikey.ErrUploadExpired):
		uploadError(w, http.StatusGone, "this upload URL has expired: prepare a new one")
		return
	case errors.Is(err, apikey.ErrUploadForbidden):
		uploadError(w, http.StatusForbidden, "the API key that prepared this upload can no longer write")
		return
	case err != nil:
		slog.ErrorContext(ctx, "mcp upload", "error", err)
		uploadError(w, http.StatusInternalServerError, "internal error, see the logs of the instance")
		return
	}
	k := apikey.Key{ID: u.KeyID, UserID: u.UserID}
	if !s.allowKey(ctx, k) {
		if err := s.opts.Keys.ReleaseUpload(context.WithoutCancel(ctx), u.ID); err != nil {
			slog.ErrorContext(ctx, "mcp upload release", "error", err)
		}
		tooMany(w, keyEvery)
		return
	}
	c := &call{key: k, cardID: u.CardID, outcome: apikey.OK}
	status, text := s.receive(ctx, w, r, u)
	if status >= http.StatusBadRequest {
		c.outcome = apikey.Error
		// The token works again, for another file.
		if err := s.opts.Keys.ReleaseUpload(context.WithoutCancel(ctx), u.ID); err != nil {
			slog.ErrorContext(ctx, "mcp upload release", "error", err)
		}
		s.log(ctx, uploadTool, c, text)
		uploadError(w, status, text)
		return
	}
	s.log(ctx, uploadTool, c, "")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(text)) // only fails when the client is gone
}

// receive reads the file and attaches it to the card of the upload, as
// the key's user. It returns the status and, for a success, the JSON of
// the attachment, else the error message.
func (s *Server) receive(ctx context.Context, w http.ResponseWriter, r *http.Request, u apikey.Upload) (int, string) {
	r.Body = http.MaxBytesReader(w, r.Body, card.MaxFileSize+uploadOverhead)
	name, data, err := readFile(r, card.MaxFileSize)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return http.StatusRequestEntityTooLarge, problems["file.size"]
	case err != nil:
		return http.StatusBadRequest, "send the file as the multipart field file: curl -F 'file=@<path>' <url>"
	}
	id, err := s.opts.Cards.Attach(ctx, u.UserID, u.CardID, name, data)
	var inv card.Invalid
	switch {
	case errors.As(err, &inv):
		status := http.StatusBadRequest
		switch inv["file"] {
		case "file.size":
			status = http.StatusRequestEntityTooLarge
		case "file.type":
			status = http.StatusUnsupportedMediaType
		}
		return status, problems[inv["file"]]
	case errors.Is(err, card.ErrNotFound):
		return http.StatusNotFound, "the card no longer exists, or the user is no longer a member of its wallet"
	case err != nil:
		slog.ErrorContext(ctx, "mcp upload", "card", u.CardID, "error", err)
		return http.StatusInternalServerError, "internal error, see the logs of the instance"
	}
	slog.InfoContext(ctx, "attachment added", "card", u.CardID, "attachment", id, "user", u.UserID, "key", u.KeyID, "size", len(data))
	out := map[string]any{"attachment_id": id, "card_id": u.CardID, "size": len(data)}
	// The name, as get_card shows it: without the codes of the card.
	if secrets, err := s.secrets(ctx, u.UserID, u.CardID); err == nil {
		out["name"] = redact(card.FileName(name), secrets)
	} else {
		slog.ErrorContext(ctx, "mcp upload", "card", u.CardID, "error", err)
	}
	body, err := json.Marshal(out)
	if err != nil {
		return http.StatusInternalServerError, "internal error, see the logs of the instance"
	}
	return http.StatusCreated, string(body)
}

// errNoFile means that the upload holds no "file" part.
var errNoFile = errors.New("no file in the form")

// readFile reads the name and the content of the "file" part of a
// multipart form, at most limit + 1 bytes of it: Attach refuses a larger
// one. Read in memory, never in a temporary file.
func readFile(r *http.Request, limit int64) (string, []byte, error) {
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

func uploadError(w http.ResponseWriter, status int, text string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": text}) // only fails when the client is gone
}
