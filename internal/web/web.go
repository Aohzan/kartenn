// Package web serves the pages, the static files and the health endpoint of
// Kartenn.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/Aohzan/kartenn/internal/i18n"
)

//go:embed templates static
var embedded embed.FS

// Pinger is the part of *sql.DB that /healthz checks.
type Pinger interface {
	PingContext(ctx context.Context) error
}

// Options configure the Server. I18n is required.
type Options struct {
	Version string
	BaseURL *url.URL
	I18n    *i18n.Bundle
	// DB, when set, must answer for /healthz to report ok.
	DB Pinger
}

// Server holds the parsed templates and the static files.
type Server struct {
	opts   Options
	assets *assets
	pages  map[string]*template.Template
}

// pageData is what every page template receives.
type pageData struct {
	// L translates: {{.L.T "key"}}.
	L       *i18n.Locale
	Version string
	// Data is the page's own content.
	Data any
}

// errorPage is the Data of templates/error.html: catalog keys of its texts.
type errorPage struct {
	Status      int
	Title, Text string
}

// errorPages are the error statuses with a translated page.
var errorPages = map[int]errorPage{
	http.StatusNotFound:            {http.StatusNotFound, "error.not_found.title", "error.not_found.text"},
	http.StatusMethodNotAllowed:    {http.StatusMethodNotAllowed, "error.method.title", "error.method.text"},
	http.StatusInternalServerError: {http.StatusInternalServerError, "error.internal.title", "error.internal.text"},
}

// New parses the embedded templates and indexes the static files.
func New(opts Options) (*Server, error) {
	if opts.I18n == nil {
		return nil, errors.New("web: the i18n bundle is required")
	}
	static, err := fs.Sub(embedded, "static")
	if err != nil {
		return nil, err
	}
	s := &Server{opts: opts}
	if s.assets, err = newAssets(static); err != nil {
		return nil, err
	}
	if s.pages, err = parsePages(embedded, template.FuncMap{"asset": s.assets.url}); err != nil {
		return nil, err
	}
	return s, nil
}

// parsePages parses templates/layout.html with each other template of the
// folder: a page defines the "title" and "main" blocks of the layout.
func parsePages(fsys fs.FS, funcs template.FuncMap) (map[string]*template.Template, error) {
	layout, err := template.New("layout.html").Funcs(funcs).ParseFS(fsys, "templates/layout.html")
	if err != nil {
		return nil, err
	}
	files, err := fs.Glob(fsys, "templates/*.html")
	if err != nil {
		return nil, err
	}
	pages := map[string]*template.Template{}
	for _, file := range files {
		name := strings.TrimSuffix(path.Base(file), ".html")
		if name == "layout" {
			continue
		}
		clone, err := layout.Clone()
		if err != nil {
			return nil, err
		}
		if pages[name], err = clone.ParseFS(fsys, file); err != nil {
			return nil, err
		}
	}
	return pages, nil
}

// Handler returns the routes of the application, behind the security headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /static/{version}/{path...}", s.assets.serve)
	mux.HandleFunc("GET /{$}", s.home)
	https := s.opts.BaseURL != nil && s.opts.BaseURL.Scheme == "https"
	return securityHeaders(https, s.withErrorPages(mux))
}

// withErrorPages serves the mux, with the translated error page where it
// has no route for the path (404) or for the method (405). A catch-all
// route would answer 404 instead of 405 to a wrong method.
func (s *Server) withErrorPages(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallback, pattern := mux.Handler(r)
		if pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		rec := &statusRecorder{header: http.Header{}}
		fallback.ServeHTTP(rec, r)
		if allow := rec.header.Get("Allow"); allow != "" {
			w.Header().Set("Allow", allow)
		}
		s.renderError(w, r, rec.status)
	})
}

// statusRecorder keeps the status and headers of the mux's own error
// handlers, and drops their plain text body.
type statusRecorder struct {
	header http.Header
	status int
}

func (rec *statusRecorder) Header() http.Header { return rec.header }

func (rec *statusRecorder) Write(b []byte) (int, error) {
	rec.WriteHeader(http.StatusOK)
	return len(b), nil
}

func (rec *statusRecorder) WriteHeader(status int) {
	if rec.status == 0 {
		rec.status = status
	}
}

// renderError renders the error page of status, or of 404 for a status
// without one.
func (s *Server) renderError(w http.ResponseWriter, r *http.Request, status int) {
	page, ok := errorPages[status]
	if !ok {
		page = errorPages[http.StatusNotFound]
	}
	s.render(w, r, page.Status, "error", page)
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if s.opts.DB != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := s.opts.DB.PingContext(ctx); err != nil {
			slog.ErrorContext(ctx, "healthz: database unavailable", "error", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, "database unavailable\n")
			return
		}
	}
	_, _ = io.WriteString(w, "ok\n")
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusOK, "home", nil)
}

// locale picks the language of the request. Users do not log in yet: once
// they do, their own setting comes first.
func (s *Server) locale(r *http.Request) *i18n.Locale {
	return s.opts.I18n.Match("", r.Header.Get("Accept-Language"))
}

// render executes a page into a buffer first, so that a template error
// gives a clean, translated 500 instead of half a page.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	l := s.locale(r)
	buf, err := s.execute(page, pageData{L: l, Version: s.opts.Version, Data: data})
	if err != nil {
		slog.ErrorContext(r.Context(), "render", "page", page, "error", err)
		status = http.StatusInternalServerError
		if buf, err = s.execute("error", pageData{L: l, Version: s.opts.Version, Data: errorPages[status]}); err != nil {
			slog.ErrorContext(r.Context(), "render", "page", "error", "error", err)
			http.Error(w, http.StatusText(status), status)
			return
		}
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Language", l.Lang())
	h.Set("Cache-Control", "no-cache")
	h.Add("Vary", "Accept-Language")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w) // only fails when the client is gone
}

func (s *Server) execute(page string, data pageData) (*bytes.Buffer, error) {
	t, ok := s.pages[page]
	if !ok {
		return nil, fmt.Errorf("no page %q", page)
	}
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", data); err != nil {
		return nil, err
	}
	return &buf, nil
}
