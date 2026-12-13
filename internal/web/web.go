package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

//go:embed static/*
var embeddedFS embed.FS

type cachedAsset struct {
	raw         []byte
	gz          []byte
	etag        string
	contentType string
}

// Handler serves the embedded Tektifin Web UI at "/" and "/web/*" plus optional
// self-hosted browser WASM decoders (JASSUB libass, E-AC-3/libav) from <dataDir>/wasm/.
// Embedded static assets are pre-compressed with gzip and tagged with strong ETags once
// at startup (~80 KiB total RAM) for 0% per-request compression CPU and instant 304s.
type Handler struct {
	assets  map[string]cachedAsset
	wasmDir string
}

func NewHandler(dataDir string) *Handler {
	sub, err := fs.Sub(embeddedFS, "static")
	if err != nil {
		panic("embed static fs: " + err.Error())
	}
	assets := make(map[string]cachedAsset)
	_ = fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		raw, rerr := fs.ReadFile(sub, p)
		if rerr != nil {
			return nil
		}
		sum := sha256.Sum256(raw)
		etag := `"` + hex.EncodeToString(sum[:8]) + `"`
		var gzBuf bytes.Buffer
		if gw, gerr := gzip.NewWriterLevel(&gzBuf, gzip.BestCompression); gerr == nil {
			_, _ = gw.Write(raw)
			_ = gw.Close()
		}
		gz := gzBuf.Bytes()
		if len(gz) >= len(raw) {
			gz = nil
		}
		assets["/"+p] = cachedAsset{
			raw:         raw,
			gz:          gz,
			etag:        etag,
			contentType: contentTypeFor(p),
		}
		return nil
	})
	return &Handler{
		assets:  assets,
		wasmDir: filepath.Join(dataDir, "wasm"),
	}
}

func contentTypeFor(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".wasm":
		return "application/wasm"
	case ".woff2":
		return "font/woff2"
	case ".ttf":
		return "font/ttf"
	case ".otf":
		return "font/otf"
	default:
		return "application/octet-stream"
	}
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept-Encoding"), "gzip")
}

func etagMatches(inm, etag string) bool {
	if inm == "" {
		return false
	}
	for _, part := range strings.Split(inm, ",") {
		tag := strings.TrimSpace(part)
		tag = strings.TrimPrefix(tag, "W/")
		if tag == etag || tag == "*" {
			return true
		}
	}
	return false
}

func serveAsset(w http.ResponseWriter, r *http.Request, a cachedAsset, cacheControl string) {
	w.Header().Set("Content-Type", a.contentType)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("ETag", a.etag)
	w.Header().Set("Vary", "Accept-Encoding")

	if etagMatches(r.Header.Get("If-None-Match"), a.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	body := a.raw
	if len(a.gz) > 0 && acceptsGzip(r) {
		w.Header().Set("Content-Encoding", "gzip")
		body = a.gz
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path

	// Self-hosted optional browser WASM assets (0 server RAM, immutable browser cache!)
	if strings.HasPrefix(p, "/wasm/") {
		rel := strings.TrimPrefix(p, "/wasm/")
		if rel == "" || strings.Contains(rel, "..") || strings.Contains(rel, "\\") {
			http.NotFound(w, r)
			return
		}
		full := filepath.Join(h.wasmDir, filepath.FromSlash(rel))
		fi, err := os.Stat(full)
		if err != nil || fi.IsDir() {
			http.NotFound(w, r)
			return
		}
		if ct := contentTypeFor(full); ct != "application/octet-stream" {
			w.Header().Set("Content-Type", ct)
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeFile(w, r, full)
		return
	}

	// Serve index.html for root / SPA routes
	if p == "/" || p == "/web" || p == "/web/" || p == "/app" || p == "/app/" {
		a, ok := h.assets["/index.html"]
		if !ok {
			http.NotFound(w, r)
			return
		}
		serveAsset(w, r, a, "no-cache")
		return
	}

	// Serve /web/* static assets cleanly with pre-compressed gzip + ETag
	if strings.HasPrefix(p, "/web/") {
		rel := strings.TrimPrefix(p, "/web")
		a, ok := h.assets[rel]
		if !ok {
			http.NotFound(w, r)
			return
		}
		cc := "no-cache"
		if r.URL.Query().Get("v") != "" {
			cc = "public, max-age=31536000, immutable"
		}
		serveAsset(w, r, a, cc)
		return
	}

	http.NotFound(w, r)
}
