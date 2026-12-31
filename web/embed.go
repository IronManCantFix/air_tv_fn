package web

import (
	"embed"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
)

//go:embed index.html app.css app.js api.mjs state.mjs hlsplayer.mjs
var assets embed.FS

const contentSecurityPolicy = "default-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self'; style-src 'self'; script-src 'self'; frame-ancestors 'self'; base-uri 'self'"

var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8",
}

// Handler serves the embedded AIR_TV web UI with strict security headers.
// Only GET and HEAD requests are accepted.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		// Embedded assets carry a zero ModTime, so without an explicit policy browsers
		// may heuristically cache an old app.js. A stale page would then miss the
		// X-AirTV-Client header the API expects and start failing with 403 after an
		// update, so require revalidation on every load.
		h.Set("Cache-Control", "no-cache")

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}

		clean := path.Clean("/" + r.URL.Path)
		name := strings.TrimPrefix(clean, "/")
		if name == "" {
			name = "index.html"
		}

		f, err := assets.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()

		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}

		ext := path.Ext(name)
		if ct, ok := contentTypes[ext]; ok {
			h.Set("Content-Type", ct)
		} else if ct := mime.TypeByExtension(ext); ct != "" {
			h.Set("Content-Type", ct)
		}

		// Embedded files implement io.ReadSeeker; ServeContent handles HEAD, range, and caching cleanly.
		if rs, ok := f.(io.ReadSeeker); ok {
			http.ServeContent(w, r, info.Name(), info.ModTime(), rs)
			return
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = io.Copy(w, f)
	})
}
