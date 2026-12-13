package web

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebHandlerServesSPAAndWasm(t *testing.T) {
	dir := t.TempDir()
	wasmSub := filepath.Join(dir, "wasm", "jassub")
	if err := os.MkdirAll(wasmSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wasmSub, "test.wasm"), []byte{0x00, 0x61, 0x73, 0x6d}, 0o644); err != nil {
		t.Fatal(err)
	}

	h := NewHandler(dir)

	// Root SPA index.html
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Tektifin") || !strings.Contains(rec.Body.String(), "/web/app.js") {
		t.Fatalf("GET / failed: code=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag on /")
	}

	// Conditional 304 Not Modified
	req304 := httptest.NewRequest(http.MethodGet, "/", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching ETag, got %d", rec304.Code)
	}

	// Embedded JS asset with gzip + immutable versioned cache
	reqGz := httptest.NewRequest(http.MethodGet, "/web/mkv-worker.js?v=1.3.4", nil)
	reqGz.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, reqGz)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("GET /web/mkv-worker.js gzip failed: code=%d enc=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("expected immutable Cache-Control for ?v= asset, got %q", rec.Header().Get("Cache-Control"))
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("gzip reader failed: %v", err)
	}
	raw, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !strings.Contains(string(raw), "MkvRemuxSession") {
		t.Fatalf("decompressed mkv-worker.js missing MkvRemuxSession: err=%v", err)
	}

	// Self-hosted WASM asset with proper MIME & immutable caching
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/jassub/test.wasm", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/wasm" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("GET /wasm/jassub/test.wasm failed: code=%d ct=%q cc=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
	}

	// Path traversal rejected cleanly
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/wasm/../secret", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on traversal, got %d", rec.Code)
	}
}
