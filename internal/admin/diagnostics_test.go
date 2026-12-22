package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// diagnosticsRequest calls HandleDiagnostics directly with the given token.
func diagnosticsRequest(h *Handler, method, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/admin/api/diagnostics", nil)
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	rec := httptest.NewRecorder()
	h.HandleDiagnostics(rec, req, "1.10.0-test", time.Now().Add(-time.Hour))
	return rec
}

// newDiagnosticsEnv wires an admin handler over a file-backed store whose
// config DataDir matches, so cfg.DBPath() reflects the real database path.
func newDiagnosticsEnv(t *testing.T) (*Handler, *store.Store) {
	t.Helper()
	dataDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = dataDir

	st, err := store.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(cfg, st, nil, nil, nil, nil, serverID)
	return h, st
}

// TestDiagnosticsUnauthorized pins that /admin/api/diagnostics rejects requests
// without a valid admin session token.
func TestDiagnosticsUnauthorized(t *testing.T) {
	h, st := newDiagnosticsEnv(t)

	// No token at all.
	rec := diagnosticsRequest(h, http.MethodGet, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
	}

	// Garbage token.
	rec = diagnosticsRequest(h, http.MethodGet, "not-a-real-token")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("garbage token = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
	}

	// Valid session but non-admin user.
	nonAdmin, err := st.CreateUser("kid", "secret123", false, "auto")
	if err != nil {
		t.Fatalf("create non-admin: %v", err)
	}
	sess, err := st.CreateSession(nonAdmin.ID, "Test", "TestDevice", "dev-kid", "1.0", false, "")
	if err != nil {
		t.Fatalf("create non-admin session: %v", err)
	}
	rec = diagnosticsRequest(h, http.MethodGet, sess.Token)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-admin token = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
	}
}

// TestDiagnosticsMethodNotAllowed pins that only GET is accepted.
func TestDiagnosticsMethodNotAllowed(t *testing.T) {
	h, st := newDiagnosticsEnv(t)
	tok := adminToken(t, st)

	rec := diagnosticsRequest(h, http.MethodPost, tok)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d, want 405 (body=%s)", rec.Code, rec.Body.String())
	}
}

// TestDiagnosticsCIDRRestricted pins that admin_allowed_cidrs gates access
// before authentication is even checked.
func TestDiagnosticsCIDRRestricted(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = dataDir
	cfg.AdminAllowedCIDRs = []string{"10.0.0.0/8"}

	st, err := store.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(cfg, st, nil, nil, nil, nil, serverID)

	tok := adminToken(t, st)

	// httptest.NewRequest sets RemoteAddr to 192.0.2.1:1234, which is not in 10.0.0.0/8.
	rec := diagnosticsRequest(h, http.MethodGet, tok)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("CIDR-restricted = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "admin access restricted") {
		t.Fatalf("unexpected 403 body: %s", rec.Body.String())
	}
}

// TestDiagnosticsAuthorized pins that an authenticated admin receives a 200
// with all expected JSON fields populated.
func TestDiagnosticsAuthorized(t *testing.T) {
	h, st := newDiagnosticsEnv(t)
	tok := adminToken(t, st)

	rec := diagnosticsRequest(h, http.MethodGet, tok)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET diagnostics = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}

	var resp struct {
		Version       string  `json:"version"`
		GoVersion     string  `json:"go_version"`
		OS            string  `json:"os"`
		Arch          string  `json:"arch"`
		UptimeSeconds float64 `json:"uptime_seconds"`
		DB            struct {
			Path         string `json:"path"`
			SizeBytes    int64  `json:"size_bytes"`
			WALSizeBytes int64  `json:"wal_size_bytes"`
			QuickCheck   string `json:"quick_check"`
		} `json:"db"`
		Storage struct {
			Backend  string `json:"backend"`
			MediaDir string `json:"media_dir"`
		} `json:"storage"`
		Memory struct {
			AllocBytes     uint64 `json:"alloc_bytes"`
			HeapInuseBytes uint64 `json:"heap_inuse_bytes"`
			SysBytes       uint64 `json:"sys_bytes"`
			NumGoroutine   int    `json:"num_goroutine"`
			GOMEMLIMIT     string `json:"gomemlimit"`
			GOGC           string `json:"gogc"`
		} `json:"memory"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response is not valid JSON: %v\nbody: %s", err, rec.Body.String())
	}

	if resp.Version != "1.10.0-test" {
		t.Fatalf("version = %q, want 1.10.0-test", resp.Version)
	}
	if resp.GoVersion == "" {
		t.Fatal("go_version is empty")
	}
	if resp.OS == "" || resp.Arch == "" {
		t.Fatalf("os=%q arch=%q, both must be non-empty", resp.OS, resp.Arch)
	}
	if resp.UptimeSeconds <= 0 {
		t.Fatalf("uptime_seconds = %f, want > 0 (startedAt was 1h ago)", resp.UptimeSeconds)
	}
	if resp.UptimeSeconds < 3500 {
		t.Fatalf("uptime_seconds = %f, want >= 3500 (startedAt was 1h ago)", resp.UptimeSeconds)
	}

	// DB: file-backed store, so path is a real file, sizes are non-negative,
	// and quick_check returns "ok".
	if resp.DB.Path == "" || resp.DB.Path == ":memory:" {
		t.Fatalf("db.path = %q, want a real file path", resp.DB.Path)
	}
	if !filepath.IsAbs(resp.DB.Path) {
		t.Fatalf("db.path = %q, want absolute path", resp.DB.Path)
	}
	if resp.DB.SizeBytes <= 0 {
		t.Fatalf("db.size_bytes = %d, want > 0 for a migrated database", resp.DB.SizeBytes)
	}
	if resp.DB.WALSizeBytes < 0 {
		t.Fatalf("db.wal_size_bytes = %d, want >= 0", resp.DB.WALSizeBytes)
	}
	if resp.DB.QuickCheck != "ok" {
		t.Fatalf("db.quick_check = %q, want ok", resp.DB.QuickCheck)
	}

	// Storage: nil backend with no media_dir configured defaults to webdav.
	if resp.Storage.Backend != "webdav" {
		t.Fatalf("storage.backend = %q, want webdav (nil dav, no media_dir)", resp.Storage.Backend)
	}

	// Memory: all counters must be present and non-negative.
	if resp.Memory.AllocBytes == 0 {
		t.Fatal("memory.alloc_bytes = 0, want > 0")
	}
	if resp.Memory.SysBytes == 0 {
		t.Fatal("memory.sys_bytes = 0, want > 0")
	}
	if resp.Memory.NumGoroutine <= 0 {
		t.Fatalf("memory.num_goroutine = %d, want > 0", resp.Memory.NumGoroutine)
	}
}

// TestDiagnosticsAuthorizedLocalStorage pins that a LocalFS backend is
// reported as "local" with its media_dir.
func TestDiagnosticsAuthorizedLocalStorage(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = dataDir

	st, err := store.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()

	mediaDir := t.TempDir()
	cfg.MediaDir = mediaDir

	localFS, err := storage.NewLocalFS(mediaDir)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}

	h := NewHandler(cfg, st, localFS, nil, nil, nil, serverID)
	tok := adminToken(t, st)

	rec := diagnosticsRequest(h, http.MethodGet, tok)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET diagnostics = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}

	var resp struct {
		Storage struct {
			Backend  string `json:"backend"`
			MediaDir string `json:"media_dir"`
		} `json:"storage"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}
	if resp.Storage.Backend != "local" {
		t.Fatalf("storage.backend = %q, want local", resp.Storage.Backend)
	}
	if resp.Storage.MediaDir == "" {
		t.Fatal("storage.media_dir is empty, want the local root")
	}
}
