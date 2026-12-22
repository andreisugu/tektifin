package admin

import (
	"database/sql"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/jellyfin"
	"github.com/andreisugu/tektifin/internal/storage"
)

// HandleDiagnostics serves GET /admin/api/diagnostics with runtime, database,
// storage and memory statistics for the admin console. It makes zero external
// network calls and emits zero telemetry: every value is read from the local
// process, the local SQLite file, or the local filesystem.
//
// The handler performs its own admin-auth and admin_allowed_cidrs gating so it
// can be mounted either inside ServeHTTP's switch (where auth has already run)
// or as a standalone route, matching the other /admin/api/* handlers.
func (h *Handler) HandleDiagnostics(w http.ResponseWriter, r *http.Request, serverVersion string, startedAt time.Time) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Admin IP allowlist: if configured, only allow requests from allowed CIDRs.
	if len(h.adminAllowedNets) > 0 {
		clientIP := jellyfin.ClientIPForRequest(r, h.trustedProxies)
		if !jellyfin.IPInNets(clientIP, h.adminAllowedNets) {
			http.Error(w, "admin access restricted", http.StatusForbidden)
			return
		}
	}

	// All /admin/api/* responses must never be cached.
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}

	cm := jellyfin.ParseMediaBrowserAuth(r)
	_, u, err := h.store.LookupSession(cm.Token)
	if err != nil || !u.IsAdmin {
		http.Error(w, "admin authentication required", http.StatusUnauthorized)
		return
	}

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	uptimeSeconds := float64(0)
	if !startedAt.IsZero() {
		uptimeSeconds = time.Since(startedAt).Seconds()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"version":        serverVersion,
		"go_version":     runtime.Version(),
		"os":             runtime.GOOS,
		"arch":           runtime.GOARCH,
		"uptime_seconds": uptimeSeconds,
		"db":             h.diagnosticsDB(),
		"storage":        h.diagnosticsStorage(),
		"memory": map[string]any{
			"alloc_bytes":      ms.Alloc,
			"heap_inuse_bytes": ms.HeapInuse,
			"sys_bytes":        ms.Sys,
			"num_goroutine":    runtime.NumGoroutine(),
			"gomemlimit":       os.Getenv("GOMEMLIMIT"),
			"gogc":             os.Getenv("GOGC"),
		},
	})
}

// diagnosticsDB collects SQLite file statistics and runs PRAGMA quick_check.
// For :memory: databases there is no file on disk, so sizes are zero and the
// check is reported as ok (the schema was just created and migrated cleanly).
func (h *Handler) diagnosticsDB() map[string]any {
	dbPath := h.cfg.DBPath()
	out := map[string]any{
		"path":           dbPath,
		"size_bytes":     int64(0),
		"wal_size_bytes": int64(0),
		"quick_check":    "ok",
	}

	if dbPath == ":memory:" {
		return out
	}

	if fi, err := os.Stat(dbPath); err == nil {
		out["size_bytes"] = fi.Size()
	}
	if fi, err := os.Stat(dbPath + "-wal"); err == nil {
		out["wal_size_bytes"] = fi.Size()
	}

	out["quick_check"] = runQuickCheck(dbPath)
	return out
}

// runQuickCheck opens a short-lived read-only connection to the SQLite file at
// dbPath and returns the first row of PRAGMA quick_check ("ok" on success) or
// the error message. The modernc.org/sqlite driver is registered transitively
// via the store package's blank import.
func runQuickCheck(dbPath string) string {
	// Percent-encode characters that SQLite's URI parser would otherwise treat
	// as structure rather than filename, matching the store's readDSN escaping.
	escaped := strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(dbPath)
	db, err := sql.Open("sqlite", "file:"+escaped+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return "open: " + err.Error()
	}
	defer func() { _ = db.Close() }()

	var result string
	if err := db.QueryRow("PRAGMA quick_check").Scan(&result); err != nil {
		return err.Error()
	}
	return result
}

// diagnosticsStorage reports whether media I/O is served from the local
// filesystem or a WebDAV backend, including the local media root when applicable.
func (h *Handler) diagnosticsStorage() map[string]any {
	out := map[string]any{"backend": "webdav"}
	switch d := h.dav.(type) {
	case *storage.LocalFS:
		out["backend"] = "local"
		out["media_dir"] = d.Root()
	case *storage.Client:
		out["backend"] = "webdav"
	case nil:
		if dir := h.cfg.GetMediaDir(); dir != "" {
			out["backend"] = "local"
			out["media_dir"] = dir
		}
	default:
		if dir := h.cfg.GetMediaDir(); dir != "" {
			out["backend"] = "local"
			out["media_dir"] = dir
		}
	}
	return out
}
