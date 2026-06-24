package server

import (
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// === Dev mode: static files are read from disk on every request ===
//
// Minification and the in-memory cache are gone, so any change under web/* is
// picked up without restarting the server (a browser Ctrl+F5 is enough).
// Cache-Control: no-cache keeps the browser from caching too.

const staticDir = "web"

// LoadAndMinifyStatic is kept for compatibility with main.go.
// It only sanity-checks that web/ exists and is readable.
func LoadAndMinifyStatic(webDir string) error {
	if _, err := os.Stat(webDir); err != nil {
		return fmt.Errorf("web dir not accessible: %w", err)
	}
	return nil
}

var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "application/javascript; charset=utf-8",
	".json": "application/json; charset=utf-8",
	".svg":  "image/svg+xml",
	".png":  "image/png",
	".ico":  "image/x-icon",
}

// StaticHandler reads the file from disk on every request — no caching.
func StaticHandler(w http.ResponseWriter, r *http.Request) {
	urlPath := r.URL.Path
	if urlPath == "/" {
		urlPath = "/index.html"
	}

	// Directory-traversal guard: only relative paths inside web/.
	clean := filepath.Clean(strings.TrimPrefix(urlPath, "/"))
	if clean == "." || strings.HasPrefix(clean, "..") || strings.Contains(clean, "..") {
		http.NotFound(w, r)
		return
	}

	full := filepath.Join(staticDir, clean)
	data, err := os.ReadFile(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	ct, ok := contentTypes[filepath.Ext(clean)]
	if !ok {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Write(data)
}

// --- gzip middleware ---

type gzipResponseWriter struct {
	io.Writer
	http.ResponseWriter
}

func (w *gzipResponseWriter) Write(b []byte) (int, error) {
	return w.Writer.Write(b)
}

// SecurityHeadersMiddleware adds protective HTTP headers to every response.
func SecurityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; "+
				"script-src 'self' https://cdn.jsdelivr.net; "+
				"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; "+
				"font-src https://fonts.gstatic.com; "+
				"img-src 'self' https://*.steamstatic.com https://cdn-front.dmarket.com data:; "+
				"connect-src 'self'")
		next.ServeHTTP(w, r)
	})
}

// GzipMiddleware gzip-compresses responses for clients that support it.
func GzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}

		gz, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		defer gz.Close()

		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length")

		next.ServeHTTP(&gzipResponseWriter{Writer: gz, ResponseWriter: w}, r)
	})
}
