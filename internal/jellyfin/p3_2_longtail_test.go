package jellyfin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

// p3RouteParts splits a request target the same way Handler.serve does.
func p3RouteParts(target string) (segs, lowSegs []string, lowerTrim string) {
	trimmed := strings.TrimRight(target, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	lowerTrim = strings.ToLower(trimmed)
	return splitPath(trimmed), splitPath(lowerTrim), lowerTrim
}

// p3Invoke drives the P3 routing hooks directly, mirroring p2Invoke: the
// authenticated hook runs first, then the public hook.
func p3Invoke(h *Handler, method, target string, u *store.User) (*httptest.ResponseRecorder, bool) {
	req := httptest.NewRequest(method, target, nil)
	if u != nil {
		req = withAuth(req, u, nil, ClientMeta{})
	}
	segs, lowSegs, lowerTrim := p3RouteParts(target)
	rec := httptest.NewRecorder()
	handled := h.routeP3LongTailAuth(rec, req, segs, lowSegs, lowerTrim)
	if !handled {
		handled = h.routeP3LongTailPublic(rec, req, segs, lowSegs, lowerTrim)
	}
	return rec, handled
}

func p3WriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o640); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestP3_2_RoutingHooks(t *testing.T) {
	env := newP15Env(t)
	paths := []string{
		"/FallbackFont/Fonts",
		"/FallbackFont/Fonts/a.ttf",
		"/Tmdb/ClientConfiguration",
		"/Videos/" + env.itemID + "/ms/Attachments/0",
	}
	for _, p := range paths {
		// No P3 route is public in official Jellyfin 10.10.7.
		req := httptest.NewRequest(http.MethodGet, p, nil)
		segs, lowSegs, lowerTrim := p3RouteParts(p)
		if env.h.routeP3LongTailPublic(httptest.NewRecorder(), req, segs, lowSegs, lowerTrim) {
			t.Fatalf("public hook must not handle %s", p)
		}
		// Unauthenticated callers get a 401 from the authenticated hook.
		rec, handled := p3Invoke(env.h, http.MethodGet, p, nil)
		if !handled || rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s unauthenticated: handled=%v code=%d", p, handled, rec.Code)
		}
		// Non-GET/HEAD methods are not matched and fall through the router.
		rec, handled = p3Invoke(env.h, http.MethodPost, p, env.viewer)
		if handled {
			t.Fatalf("POST %s must not be handled, code=%d", p, rec.Code)
		}
	}
	// Near-miss shapes do not match.
	for _, p := range []string{
		"/FallbackFont/Fonts/a.ttf/extra",
		"/Videos/x/y/Attachments",
		"/Videos/x/y/Attachments/0/extra",
		"/Tmdb/ClientConfiguration/extra",
	} {
		_, handled := p3Invoke(env.h, http.MethodGet, p, env.viewer)
		if handled {
			t.Fatalf("near-miss %s must not be handled", p)
		}
	}
	// HEAD is matched like GET.
	rec, handled := p3Invoke(env.h, http.MethodHead, "/Tmdb/ClientConfiguration", env.viewer)
	if !handled || rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD tmdb config: handled=%v code=%d body=%q", handled, rec.Code, rec.Body.String())
	}
}

func TestP3_2_FallbackFontList(t *testing.T) {
	env := newP15Env(t)

	// Unconfigured: 200 with an exact empty JSON array, no disk access.
	rec, handled := p3Invoke(env.h, http.MethodGet, "/FallbackFont/Fonts", env.viewer)
	if !handled || rec.Code != http.StatusOK || rec.Body.String() != "[]" {
		t.Fatalf("unconfigured list: handled=%v code=%d body=%q", handled, rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("list content type = %q", ct)
	}

	// Configured but missing directory: still an empty array.
	env.h.cfg.FallbackFontDir = filepath.Join(t.TempDir(), "missing")
	rec, _ = p3Invoke(env.h, http.MethodGet, "/FallbackFont/Fonts", env.viewer)
	if rec.Code != http.StatusOK || rec.Body.String() != "[]" {
		t.Fatalf("missing dir list: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// Configured directory with mixed entries.
	dir := t.TempDir()
	env.h.cfg.FallbackFontDir = dir
	p3WriteFile(t, filepath.Join(dir, "b.ttf"), []byte("bbb"))
	p3WriteFile(t, filepath.Join(dir, "a.ttf"), []byte("a"))
	p3WriteFile(t, filepath.Join(dir, "c.otf"), []byte("cc"))
	p3WriteFile(t, filepath.Join(dir, "d.woff2"), []byte("dddd"))
	p3WriteFile(t, filepath.Join(dir, "e.ttc"), []byte("eeeee"))
	p3WriteFile(t, filepath.Join(dir, "f.txt"), []byte("not a font"))
	p3WriteFile(t, filepath.Join(dir, "subdir", "g.ttf"), []byte("nested"))
	if err := os.Symlink(filepath.Join(dir, "a.ttf"), filepath.Join(dir, "link.ttf")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	rec, handled = p3Invoke(env.h, http.MethodGet, "/FallbackFont/Fonts", env.viewer)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("list: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	var fonts []FontFile
	if err := json.Unmarshal(rec.Body.Bytes(), &fonts); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	// Only regular files with allowed extensions, sorted by size then name:
	// a.ttf(1), c.otf(2), b.ttf(3), d.woff2(4), e.ttc(5). The .txt file, the
	// subdirectory, and the symlink are all excluded.
	want := []string{"a.ttf", "c.otf", "b.ttf", "d.woff2", "e.ttc"}
	if len(fonts) != len(want) {
		t.Fatalf("list length = %d, want %d: %+v", len(fonts), len(want), fonts)
	}
	for i, name := range want {
		if fonts[i].Name == nil || *fonts[i].Name != name {
			t.Fatalf("fonts[%d].Name = %v, want %s", i, fonts[i].Name, name)
		}
		if fonts[i].Size <= 0 || fonts[i].DateCreated.IsZero() || fonts[i].DateModified.IsZero() {
			t.Fatalf("fonts[%d] incomplete: %+v", i, fonts[i])
		}
	}

	// HEAD returns headers without a body.
	rec, handled = p3Invoke(env.h, http.MethodHead, "/FallbackFont/Fonts", env.viewer)
	if !handled || rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD list: handled=%v code=%d body=%q", handled, rec.Code, rec.Body.String())
	}
}

func TestP3_2_FallbackFontListCap(t *testing.T) {
	env := newP15Env(t)
	dir := t.TempDir()
	env.h.cfg.FallbackFontDir = dir
	// Write 260 small font files with zero-padded names.
	for i := 0; i < 260; i++ {
		p3WriteFile(t, filepath.Join(dir, fmt.Sprintf("f%03d.ttf", i)), []byte("x"))
	}
	rec, handled := p3Invoke(env.h, http.MethodGet, "/FallbackFont/Fonts", env.viewer)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("capped list: handled=%v code=%d", handled, rec.Code)
	}
	var fonts []FontFile
	if err := json.Unmarshal(rec.Body.Bytes(), &fonts); err != nil {
		t.Fatalf("decode capped list: %v", err)
	}
	if len(fonts) != p3FallbackFontListMaxEntries {
		t.Fatalf("capped list length = %d, want %d", len(fonts), p3FallbackFontListMaxEntries)
	}
	if fonts[0].Name == nil || *fonts[0].Name != "f000.ttf" || fonts[len(fonts)-1].Name == nil || *fonts[len(fonts)-1].Name != "f255.ttf" {
		t.Fatalf("capped list bounds: first=%v last=%v", fonts[0].Name, fonts[len(fonts)-1].Name)
	}
}

func TestP3_2_FallbackFontGet(t *testing.T) {
	env := newP15Env(t)
	fontData := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07}

	// Unconfigured: 200 empty body (matches official Jellyfin 10.10.7).
	rec, handled := p3Invoke(env.h, http.MethodGet, "/FallbackFont/Fonts/a.ttf", env.viewer)
	if !handled || rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("unconfigured get: handled=%v code=%d body=%q", handled, rec.Code, rec.Body.String())
	}

	dir := t.TempDir()
	env.h.cfg.FallbackFontDir = dir
	fontPath := filepath.Join(dir, "a.ttf")
	p3WriteFile(t, fontPath, fontData)
	old := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(fontPath, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	// Valid font: streamed bytes with font content type and cache policy.
	rec, handled = p3Invoke(env.h, http.MethodGet, "/FallbackFont/Fonts/a.ttf", env.viewer)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("get font: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	if rec.Body.String() != string(fontData) {
		t.Fatalf("font body = %v, want %v", rec.Body.Bytes(), fontData)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "font/ttf" {
		t.Fatalf("font content type = %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != p3FallbackFontCacheMaxAge {
		t.Fatalf("font cache control = %q", cc)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("font response missing ETag")
	}

	// If-None-Match with the ETag yields 304.
	req := httptest.NewRequest(http.MethodGet, "/FallbackFont/Fonts/a.ttf", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	req.Header.Set("If-None-Match", etag)
	segs, lowSegs, lowerTrim := p3RouteParts("/FallbackFont/Fonts/a.ttf")
	rec304 := httptest.NewRecorder()
	if !env.h.routeP3LongTailAuth(rec304, req, segs, lowSegs, lowerTrim) || rec304.Code != http.StatusNotModified {
		t.Fatalf("etag 304: code=%d", rec304.Code)
	}

	// Range requests are honored by http.ServeContent.
	req = httptest.NewRequest(http.MethodGet, "/FallbackFont/Fonts/a.ttf", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	req.Header.Set("Range", "bytes=0-3")
	recRange := httptest.NewRecorder()
	env.h.routeP3LongTailAuth(recRange, req, segs, lowSegs, lowerTrim)
	if recRange.Code != http.StatusPartialContent || recRange.Body.Len() != 4 {
		t.Fatalf("range: code=%d body=%v", recRange.Code, recRange.Body.Bytes())
	}
	if cr := recRange.Header().Get("Content-Range"); cr != "bytes 0-3/8" {
		t.Fatalf("content range = %q", cr)
	}

	// If-Modified-Since after the modification time yields 304.
	req = httptest.NewRequest(http.MethodGet, "/FallbackFont/Fonts/a.ttf", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	req.Header.Set("If-Modified-Since", time.Now().UTC().Format(http.TimeFormat))
	recIms := httptest.NewRecorder()
	env.h.routeP3LongTailAuth(recIms, req, segs, lowSegs, lowerTrim)
	if recIms.Code != http.StatusNotModified {
		t.Fatalf("if-modified-since: code=%d", recIms.Code)
	}

	// Missing file: 404.
	rec, _ = p3Invoke(env.h, http.MethodGet, "/FallbackFont/Fonts/missing.ttf", env.viewer)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing font: code=%d", rec.Code)
	}

	// Strict basename validation, exercised directly on the handler.
	for _, bad := range []string{"../a.ttf", "a/b.ttf", `a\b.ttf`, "a\x00b.ttf", "..", ".", "noext", "a.exe", "a..ttf"} {
		req := httptest.NewRequest(http.MethodGet, "/FallbackFont/Fonts/x", nil)
		req = withAuth(req, env.viewer, nil, ClientMeta{})
		recBad := httptest.NewRecorder()
		env.h.handleGetFallbackFont(recBad, req, bad)
		if recBad.Code != http.StatusNotFound {
			t.Fatalf("bad name %q: code=%d, want 404", bad, recBad.Code)
		}
	}

	// A symlink escaping the font directory is rejected; a symlink contained
	// inside it is served.
	outside := filepath.Join(t.TempDir(), "secret.ttf")
	p3WriteFile(t, outside, []byte("secret"))
	if err := os.Symlink(outside, filepath.Join(dir, "evil.ttf")); err != nil {
		t.Fatalf("escape symlink: %v", err)
	}
	rec, _ = p3Invoke(env.h, http.MethodGet, "/FallbackFont/Fonts/evil.ttf", env.viewer)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("escaping symlink: code=%d, want 404", rec.Code)
	}
	if err := os.Symlink(fontPath, filepath.Join(dir, "alias.ttf")); err != nil {
		t.Fatalf("contained symlink: %v", err)
	}
	rec, _ = p3Invoke(env.h, http.MethodGet, "/FallbackFont/Fonts/alias.ttf", env.viewer)
	if rec.Code != http.StatusOK || rec.Body.String() != string(fontData) {
		t.Fatalf("contained symlink: code=%d body=%v", rec.Code, rec.Body.Bytes())
	}
}

func TestP3_2_TmdbClientConfiguration(t *testing.T) {
	env := newP15Env(t)
	rec, handled := p3Invoke(env.h, http.MethodGet, "/Tmdb/ClientConfiguration", env.viewer)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("tmdb config: handled=%v code=%d", handled, rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("tmdb content type = %q", ct)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode tmdb config: %v", err)
	}
	// Exact ConfigImageTypes key set: no images wrapper, no change_keys.
	wantKeys := []string{"BaseUrl", "SecureBaseUrl", "BackdropSizes", "LogoSizes", "PosterSizes", "ProfileSizes", "StillSizes"}
	if len(payload) != len(wantKeys) {
		t.Fatalf("tmdb keys = %v", payload)
	}
	for _, k := range wantKeys {
		if _, ok := payload[k]; !ok {
			t.Fatalf("tmdb config missing key %s: %v", k, payload)
		}
	}
	var base, secure string
	_ = json.Unmarshal(payload["BaseUrl"], &base)
	_ = json.Unmarshal(payload["SecureBaseUrl"], &secure)
	if base != "http://image.tmdb.org/t/p/" || secure != "https://image.tmdb.org/t/p/" {
		t.Fatalf("tmdb base urls = %q %q", base, secure)
	}
	for _, k := range []string{"BackdropSizes", "LogoSizes", "PosterSizes", "ProfileSizes", "StillSizes"} {
		var sizes []string
		if err := json.Unmarshal(payload[k], &sizes); err != nil || len(sizes) == 0 {
			t.Fatalf("tmdb %s = %s", k, payload[k])
		}
	}
}

func TestP3_2_GetAttachment(t *testing.T) {
	env := newP15Env(t)
	normalized := store.NormalizeID(env.itemID)
	itemDir := filepath.Join(env.h.cfg.DataDir, "attachments", normalized)
	binary := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05}
	base := "/Videos/" + env.itemID + "/ms/Attachments/"

	// Invalid and negative indexes are 400.
	for _, bad := range []string{"abc", "-1", "1.5"} {
		rec, handled := p3Invoke(env.h, http.MethodGet, base+bad, env.viewer)
		if !handled || rec.Code != http.StatusBadRequest {
			t.Fatalf("index %q: handled=%v code=%d", bad, handled, rec.Code)
		}
	}

	// Unknown item: 404 ProblemDetails.
	rec, handled := p3Invoke(env.h, http.MethodGet, "/Videos/00000000000000000000000000000000/ms/Attachments/0", env.viewer)
	if !handled || rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"status":404`) {
		t.Fatalf("missing item: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}

	// Item exists but the caller cannot access its library: 403.
	restricted, err := env.st.CreateUser("restricted", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create restricted user: %v", err)
	}
	no := false
	restricted.Policy.EnableAllFolders = &no
	restricted.EnabledLibraries = []string{store.DeterministicID("library:other")}
	rec, handled = p3Invoke(env.h, http.MethodGet, base+"0", restricted)
	if !handled || rec.Code != http.StatusForbidden {
		t.Fatalf("acl denied: handled=%v code=%d", handled, rec.Code)
	}

	// No sidecar yet: 404 JSON string (matches official Jellyfin 10.10.7).
	rec, _ = p3Invoke(env.h, http.MethodGet, base+"0", env.viewer)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "Attachment not found") {
		t.Fatalf("absent sidecar: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Exact <index> sidecar: streamed with the octet-stream fallback.
	p3WriteFile(t, filepath.Join(itemDir, "0"), binary)
	rec, handled = p3Invoke(env.h, http.MethodGet, base+"0", env.viewer)
	if !handled || rec.Code != http.StatusOK || rec.Body.String() != string(binary) {
		t.Fatalf("exact sidecar: handled=%v code=%d body=%v", handled, rec.Code, rec.Body.Bytes())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("exact sidecar content type = %q", ct)
	}

	// Range requests work on sidecars too.
	req := httptest.NewRequest(http.MethodGet, base+"0", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	req.Header.Set("Range", "bytes=1-2")
	segs, lowSegs, lowerTrim := p3RouteParts(base + "0")
	recRange := httptest.NewRecorder()
	env.h.routeP3LongTailAuth(recRange, req, segs, lowSegs, lowerTrim)
	if recRange.Code != http.StatusPartialContent || recRange.Body.String() != string(binary[1:3]) {
		t.Fatalf("sidecar range: code=%d body=%v", recRange.Code, recRange.Body.Bytes())
	}

	// <index>.<ext> sidecar: font extension drives the content type, and the
	// lexicographically first match wins when several exist.
	p3WriteFile(t, filepath.Join(itemDir, "1.ttf"), []byte("font-bytes"))
	rec, _ = p3Invoke(env.h, http.MethodGet, base+"1", env.viewer)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "font/ttf" || rec.Body.String() != "font-bytes" {
		t.Fatalf("ext sidecar: code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	p3WriteFile(t, filepath.Join(itemDir, "2.b.otf"), []byte("second"))
	p3WriteFile(t, filepath.Join(itemDir, "2.a.ttf"), []byte("first"))
	rec, _ = p3Invoke(env.h, http.MethodGet, base+"2", env.viewer)
	if rec.Code != http.StatusOK || rec.Body.String() != "first" {
		t.Fatalf("multi sidecar: code=%d body=%q", rec.Code, rec.Body.String())
	}

	// A sidecar symlink escaping the attachments root is rejected.
	outside := filepath.Join(t.TempDir(), "escape.bin")
	p3WriteFile(t, outside, binary)
	if err := os.Symlink(outside, filepath.Join(itemDir, "3.bin")); err != nil {
		t.Fatalf("escape symlink: %v", err)
	}
	rec, _ = p3Invoke(env.h, http.MethodGet, base+"3", env.viewer)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("escaping sidecar symlink: code=%d, want 404", rec.Code)
	}
}

func TestP3_2_ConfigFallbackFontDir(t *testing.T) {
	dir := t.TempDir()
	if got := config.DefaultConfig().GetFallbackFontDir(); got != "" {
		t.Fatalf("default fallback font dir = %q, want empty", got)
	}

	// YAML configuration, with secret paths blanked for hermeticity.
	yamlPath := filepath.Join(dir, "config.yml")
	yaml := "fallback_font_dir: " + dir + "\nsecrets_path: \"\"\nstream_secret_path: \"\"\n"
	if err := os.WriteFile(yamlPath, []byte(yaml), 0o640); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := config.Load(yamlPath)
	if err != nil {
		t.Fatalf("load yaml config: %v", err)
	}
	if got := cfg.GetFallbackFontDir(); got != dir {
		t.Fatalf("yaml fallback font dir = %q, want %q", got, dir)
	}

	// The environment override wins and is trimmed.
	t.Setenv("TEKTIFIN_FALLBACK_FONT_DIR", "  "+dir+"-env  ")
	cfg, err = config.Load(yamlPath)
	if err != nil {
		t.Fatalf("load env config: %v", err)
	}
	if got := cfg.GetFallbackFontDir(); got != dir+"-env" {
		t.Fatalf("env fallback font dir = %q, want %q", got, dir+"-env")
	}
}

func TestP3_2_RaceSafety(t *testing.T) {
	env := newP15Env(t)
	fontDir := t.TempDir()
	env.h.cfg.FallbackFontDir = fontDir
	p3WriteFile(t, filepath.Join(fontDir, "a.ttf"), []byte{0x00, 0x01, 0x02, 0x03})
	normalized := store.NormalizeID(env.itemID)
	p3WriteFile(t, filepath.Join(env.h.cfg.DataDir, "attachments", normalized, "0"), []byte{0x00, 0x01, 0x02})

	targets := []string{
		"/FallbackFont/Fonts",
		"/FallbackFont/Fonts/a.ttf",
		"/Tmdb/ClientConfiguration",
		"/Videos/" + env.itemID + "/ms/Attachments/0",
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				for _, target := range targets {
					rec, handled := p3Invoke(env.h, http.MethodGet, target, env.viewer)
					if !handled || rec.Code != http.StatusOK {
						t.Errorf("concurrent %s: handled=%v code=%d", target, handled, rec.Code)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}
