package web

import (
	"compress/gzip"
	"encoding/json"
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

// TestManifestServedWithCorrectContentType pins that /web/manifest.json is
// served as application/manifest+json and that the body is valid JSON with the
// expected PWA fields.
func TestManifestServedWithCorrectContentType(t *testing.T) {
	h := NewHandler(t.TempDir())

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/web/manifest.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /web/manifest.json = %d, want 200", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if ct != "application/manifest+json; charset=utf-8" {
		t.Fatalf("manifest Content-Type = %q, want application/manifest+json; charset=utf-8", ct)
	}

	var m struct {
		Name            string `json:"name"`
		ShortName       string `json:"short_name"`
		StartURL        string `json:"start_url"`
		Scope           string `json:"scope"`
		Display         string `json:"display"`
		BackgroundColor string `json:"background_color"`
		ThemeColor      string `json:"theme_color"`
		Icons           []struct {
			Src     string `json:"src"`
			Sizes   string `json:"sizes"`
			Type    string `json:"type"`
			Purpose string `json:"purpose"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("manifest is not valid JSON: %v", err)
	}
	if m.Name != "Tektifin" || m.ShortName != "Tektifin" {
		t.Fatalf("manifest name=%q short_name=%q, want Tektifin", m.Name, m.ShortName)
	}
	if m.StartURL != "/" || m.Scope != "/" || m.Display != "standalone" {
		t.Fatalf("manifest start_url=%q scope=%q display=%q", m.StartURL, m.Scope, m.Display)
	}
	if m.BackgroundColor != "#050608" || m.ThemeColor != "#050608" {
		t.Fatalf("manifest colors bg=%q theme=%q", m.BackgroundColor, m.ThemeColor)
	}
	if len(m.Icons) == 0 {
		t.Fatal("manifest has no icons")
	}
	icon := m.Icons[0]
	if icon.Src != "/web/icon.svg" || icon.Sizes != "any" || icon.Type != "image/svg+xml" {
		t.Fatalf("manifest icon src=%q sizes=%q type=%q", icon.Src, icon.Sizes, icon.Type)
	}
	if !strings.Contains(icon.Purpose, "maskable") {
		t.Fatalf("manifest icon purpose=%q, want maskable", icon.Purpose)
	}
}

// TestIconServedWithCorrectContentType pins that /web/icon.svg is served as
// image/svg+xml with a charset and that the body is a valid SVG document.
func TestIconServedWithCorrectContentType(t *testing.T) {
	h := NewHandler(t.TempDir())

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/web/icon.svg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /web/icon.svg = %d, want 200", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if ct != "image/svg+xml; charset=utf-8" {
		t.Fatalf("icon Content-Type = %q, want image/svg+xml; charset=utf-8", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<svg") || !strings.Contains(body, "</svg>") {
		t.Fatalf("icon body is not a valid SVG document")
	}
	if !strings.Contains(body, "polygon") {
		t.Fatalf("icon body missing hexagon/play polygons")
	}
}

// TestIndexHTMLVersionReplacement pins that __VERSION__ placeholders in the
// embedded index.html are replaced with the runtime version when served, and
// that SetVersion updates subsequent responses.
func TestIndexHTMLVersionReplacement(t *testing.T) {
	h := NewHandlerWithVersion(t.TempDir(), "1.10.0")

	// Default constructor uses the default version.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	if strings.Contains(body, "__VERSION__") {
		t.Fatal("served index.html still contains __VERSION__ placeholder")
	}
	if !strings.Contains(body, "?v=1.10.0") {
		t.Fatalf("served index.html missing ?v=1.10.0 cache-buster:\n%s", body)
	}
	if !strings.Contains(body, "/web/setup.js?v=1.10.0") {
		t.Fatalf("served index.html missing setup.js script tag:\n%s", body)
	}
	if !strings.Contains(body, `rel="manifest"`) {
		t.Fatalf("served index.html missing manifest link:\n%s", body)
	}

	// SetVersion updates the cache-buster on subsequent requests.
	h.SetVersion("2.0.1-beta")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body = rec.Body.String()
	if strings.Contains(body, "__VERSION__") {
		t.Fatal("after SetVersion, index.html still contains __VERSION__")
	}
	if !strings.Contains(body, "?v=2.0.1-beta") {
		t.Fatalf("after SetVersion, index.html missing ?v=2.0.1-beta:\n%s", body)
	}
	if strings.Contains(body, "?v=1.10.0") {
		t.Fatalf("after SetVersion, index.html still has old ?v=1.10.0:\n%s", body)
	}
}

// TestSanitizeVersion pins that hostile version strings are reduced to safe
// URL-query characters and that empty input falls back to the default.
func TestSanitizeVersion(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"1.10.0", "1.10.0"},
		{"  2.0.0-rc1  ", "2.0.0-rc1"},
		{"1.0.0<script>", "1.0.0script"},
		{"1.0.0&v=evil", "1.0.0vevil"},
		{"", defaultVersion},
		{"   ", defaultVersion},
		{"!@#$%^&*()", defaultVersion},
		{"v1.2.3+build.45", "v1.2.3build.45"},
	}
	for _, tc := range cases {
		if got := sanitizeVersion(tc.in); got != tc.want {
			t.Errorf("sanitizeVersion(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestNewHandlerBackwardsCompatible pins that NewHandler still works with the
// default version for callers that have not been updated yet.
func TestNewHandlerBackwardsCompatible(t *testing.T) {
	h := NewHandler(t.TempDir())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "?v="+defaultVersion) {
		t.Fatalf("NewHandler default version missing ?v=%s:\n%s", defaultVersion, body)
	}
}
