package server

import (
	"io/fs"
	"net/http"
	"path"
	"strings"
)

const placeholder = `<!doctype html><html><head><meta charset="utf-8"><title>KyberForge</title></head>
<body style="background:#0b0e14;color:#e6e9ef;font-family:system-ui;padding:3rem">
<h1>KyberForge</h1><p>The web UI was not built into this binary. Run <code>make web</code> (or build the Docker image) and rebuild.</p>
<p>The API is available under <code>/api/v1</code>.</p></body></html>`

// frontend serves the embedded SPA with index.html fallback for client routes.
func (s *Server) frontend() http.Handler {
	if s.WebFS == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte(placeholder))
		})
	}
	files := http.FileServer(http.FS(s.WebFS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, 404, "no such API endpoint")
			return
		}
		p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if p == "" {
			p = "index.html"
		}
		if _, err := fs.Stat(s.WebFS, p); err != nil {
			r.URL.Path = "/" // SPA fallback
			p = "index.html"
		}
		if strings.HasPrefix(p, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}
