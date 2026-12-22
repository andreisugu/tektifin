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

// defaultVersion is the cache-busting value used when no explicit version is set.
const defaultVersion = "1.10.0"

// versionPlaceholder is replaced with the runtime version in served index.html.
const versionPlaceholder = "__VERSION__"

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
	version string
}

// NewHandler returns a Handler with the default version for cache-busting.
// Deprecated: prefer NewHandlerWithVersion so the runtime version is baked into
// index.html asset URLs.
func NewHandler(dataDir string) *Handler {
	return NewHandlerWithVersion(dataDir, defaultVersion)
}

// NewHandlerWithVersion returns a Handler that stamps index.html asset URLs with
// the given version string (sanitized to alphanumeric, dot and dash characters).
func NewHandlerWithVersion(dataDir, version string) *Handler {
	h := &Handler{
		wasmDir: filepath.Join(dataDir, "wasm"),
		version: sanitizeVersion(version),
	}
	h.loadAssets()
	return h
}

// SetVersion updates the cache-busting version and rebuilds the index.html asset
// so subsequent responses carry the new ?v= value.
func (h *Handler) SetVersion(v string) {
	v = sanitizeVersion(v)
	if v == h.version {
		return
	}
	h.version = v
	h.rebuildIndex()
}

// sanitizeVersion trims v and strips every character outside [A-Za-z0-9.-] so the
// result is safe to embed in a URL query parameter. Empty results fall back to
// the default version.
func sanitizeVersion(v string) string {
	v = strings.TrimSpace(v)
	var b strings.Builder
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return defaultVersion
	}
	return b.String()
}

// loadAssets reads every embedded static file, applies the version placeholder
// replacement for index.html, and pre-computes gzip + ETag for each asset.
func (h *Handler) loadAssets() {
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
		if p == "index.html" {
			raw = bytes.ReplaceAll(raw, []byte(versionPlaceholder), []byte(h.version))
		}
		assets["/"+p] = buildCachedAsset(p, raw)
		return nil
	})
	h.assets = assets
}

// rebuildIndex re-reads index.html from the embedded FS, applies the current
// version placeholder replacement, and swaps the cached asset atomically.
func (h *Handler) rebuildIndex() {
	sub, err := fs.Sub(embeddedFS, "static")
	if err != nil {
		return
	}
	raw, err := fs.ReadFile(sub, "index.html")
	if err != nil {
		return
	}
	raw = bytes.ReplaceAll(raw, []byte(versionPlaceholder), []byte(h.version))
	h.assets["/index.html"] = buildCachedAsset("index.html", raw)
}

// buildCachedAsset computes the gzip-compressed form and strong ETag for raw.
func buildCachedAsset(name string, raw []byte) cachedAsset {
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
	return cachedAsset{
		raw:         raw,
		gz:          gz,
		etag:        etag,
		contentType: contentTypeFor(name),
	}
}

func contentTypeFor(name string) string {
	base := strings.ToLower(filepath.Base(name))
	if base == "manifest.json" {
		return "application/manifest+json; charset=utf-8"
	}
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
		return "image/svg+xml; charset=utf-8"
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
