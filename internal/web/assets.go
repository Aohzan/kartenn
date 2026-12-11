package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
)

// assets serves the embedded static files under /static/<version>/, where
// the version is a hash of all of them: a new release changes every URL, so
// browsers may cache the files forever. Relative URLs between static files
// (the fonts of the stylesheet) keep working.
type assets struct {
	fsys    fs.FS
	version string
}

func newAssets(fsys fs.FS) (*assets, error) {
	h := sha256.New()
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		// Name and length first, so that two different trees never hash the same.
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", name, len(data))
		_, _ = h.Write(data)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("static files: %w", err)
	}
	return &assets{fsys: fsys, version: hex.EncodeToString(h.Sum(nil))[:12]}, nil
}

// url returns the versioned URL of a static file, or an error when it does
// not exist, which fails the template that asked for it.
func (a *assets) url(name string) (string, error) {
	if info, err := fs.Stat(a.fsys, name); err != nil || info.IsDir() {
		return "", fmt.Errorf("no static file %q", name)
	}
	return "/static/" + a.version + "/" + name, nil
}

// contentTypes do not depend on the mime.types of the host, absent from the
// distroless image.
var contentTypes = map[string]string{
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".woff2": "font/woff2",
	".txt":   "text/plain; charset=utf-8",
	".json":  "application/json",
}

// serve handles GET /static/{version}/{path...}.
func (a *assets) serve(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("path")
	if r.PathValue("version") != a.version {
		http.NotFound(w, r)
		return
	}
	// fs.ValidPath refuses "..": the name stays inside the embedded tree.
	if !fs.ValidPath(name) {
		http.NotFound(w, r)
		return
	}
	if info, err := fs.Stat(a.fsys, name); err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	ct, ok := contentTypes[path.Ext(name)]
	if !ok {
		ct = mime.TypeByExtension(path.Ext(name))
	}
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFileFS(w, r, a.fsys, name) //nolint:gosec // G703: a valid fs.FS path, checked above
}
