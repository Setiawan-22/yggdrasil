package app

import (
	"bytes"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

const (
	immutableCacheControl = "public, max-age=31536000, immutable"
	noCacheControl        = "no-cache"
)

var staticAssetExtensions = map[string]struct{}{
	".avif":        {},
	".bmp":         {},
	".br":          {},
	".cjs":         {},
	".css":         {},
	".eot":         {},
	".gif":         {},
	".gz":          {},
	".htm":         {},
	".html":        {},
	".ico":         {},
	".jpeg":        {},
	".jpg":         {},
	".js":          {},
	".json":        {},
	".map":         {},
	".mjs":         {},
	".mp3":         {},
	".mp4":         {},
	".ogg":         {},
	".otf":         {},
	".pdf":         {},
	".png":         {},
	".scss":        {},
	".svg":         {},
	".tiff":        {},
	".ttf":         {},
	".txt":         {},
	".wasm":        {},
	".wav":         {},
	".webm":        {},
	".webmanifest": {},
	".webp":        {},
	".woff":        {},
	".woff2":       {},
	".xml":         {},
}

// SPAHandler serves an embedded SvelteKit static build filesystem with strict
// path traversal rejection, immutable asset caching, non-fallback 404s for API
// and missing asset paths, and index.html fallback for client-side SPA routes.
func SPAHandler(uiFS fs.FS) http.Handler {
	if uiFS == nil {
		return http.NotFoundHandler()
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")

		if hasUnsafePath(r.URL.Path) || (r.URL.RawPath != "" && hasUnsafePath(r.URL.RawPath)) {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}

		cleanURLPath := path.Clean("/" + r.URL.Path)
		if isReservedNonSPA(cleanURLPath) {
			http.NotFound(w, r)
			return
		}

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		rel := strings.TrimPrefix(cleanURLPath, "/")
		if rel == "" {
			serveFSFile(w, r, uiFS, "index.html", noCacheControl)
			return
		}

		if fs.ValidPath(rel) {
			if f, err := uiFS.Open(rel); err == nil {
				stat, statErr := f.Stat()
				if statErr == nil && !stat.IsDir() {
					cacheCtrl := noCacheControl
					if strings.HasPrefix(rel, "_app/immutable/") {
						cacheCtrl = immutableCacheControl
					}
					serveOpenedFile(w, r, f, stat, rel, cacheCtrl)
					return
				}
				_ = f.Close()

				if statErr == nil && stat.IsDir() {
					subIndex := path.Join(rel, "index.html")
					if fs.ValidPath(subIndex) {
						if sf, sErr := uiFS.Open(subIndex); sErr == nil {
							sStat, sStatErr := sf.Stat()
							if sStatErr == nil && !sStat.IsDir() {
								serveOpenedFile(w, r, sf, sStat, subIndex, noCacheControl)
								return
							}
							_ = sf.Close()
						}
					}
				}
			}
		}

		if isStaticAssetPath(rel) {
			http.NotFound(w, r)
			return
		}

		serveFSFile(w, r, uiFS, "index.html", noCacheControl)
	})
}

func hasUnsafePath(raw string) bool {
	if strings.ContainsRune(raw, '\x00') || strings.ContainsRune(raw, '\\') {
		return true
	}
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "%00") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%2e%2e") {
		return true
	}
	for seg := range strings.SplitSeq(raw, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isReservedNonSPA(cleanURLPath string) bool {
	return cleanURLPath == "/api" ||
		strings.HasPrefix(cleanURLPath, "/api/") ||
		strings.HasPrefix(cleanURLPath, "/ygg.") ||
		cleanURLPath == "/healthz" ||
		strings.HasPrefix(cleanURLPath, "/healthz/") ||
		cleanURLPath == "/readyz" ||
		strings.HasPrefix(cleanURLPath, "/readyz/") ||
		cleanURLPath == "/metrics" ||
		strings.HasPrefix(cleanURLPath, "/metrics/")
}

func isStaticAssetPath(rel string) bool {
	if strings.HasPrefix(rel, "_app/") || rel == "_app" {
		return true
	}
	ext := strings.ToLower(path.Ext(path.Base(rel)))
	if ext == "" {
		return false
	}
	_, ok := staticAssetExtensions[ext]
	return ok
}

func serveFSFile(w http.ResponseWriter, r *http.Request, uiFS fs.FS, rel, cacheCtrl string) {
	if !fs.ValidPath(rel) {
		http.NotFound(w, r)
		return
	}
	f, err := uiFS.Open(rel)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		_ = f.Close()
		http.NotFound(w, r)
		return
	}
	serveOpenedFile(w, r, f, stat, rel, cacheCtrl)
}

func serveOpenedFile(w http.ResponseWriter, r *http.Request, f fs.File, stat fs.FileInfo, rel, cacheCtrl string) {
	defer f.Close()

	w.Header().Set("Cache-Control", cacheCtrl)
	if ct := mime.TypeByExtension(path.Ext(rel)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}

	if rs, ok := f.(io.ReadSeeker); ok {
		http.ServeContent(w, r, path.Base(rel), stat.ModTime(), rs)
		return
	}

	data, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "failed to read static asset", http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, path.Base(rel), time.Time{}, bytes.NewReader(data))
}
