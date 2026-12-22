package admin

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/jellyfin"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

//go:embed admin.html
var adminHTML []byte

// Handler serves the embedded /admin console and /internal/rescan webhook.
type Handler struct {
	cfg      *config.Config
	store    *store.Store
	dav      storage.Backend
	scanner  *metadata.Scanner
	qc       *jellyfin.QuickConnectStore
	active   *jellyfin.ActiveSessionTracker
	serverID string

	// Network policy, parsed once so no request pays for CIDR parsing.
	trustedProxies   []*net.IPNet
	adminAllowedNets []*net.IPNet

	serverVersion string
	startedAt     time.Time
}

// SetServerInfo sets the runtime version and start timestamp reported by
// /admin/api/diagnostics.
func (h *Handler) SetServerInfo(version string, startedAt time.Time) {
	h.serverVersion = version
	h.startedAt = startedAt
}

func NewHandler(cfg *config.Config, st *store.Store, dav storage.Backend, sc *metadata.Scanner, qc *jellyfin.QuickConnectStore, active *jellyfin.ActiveSessionTracker, serverID string) *Handler {
	return &Handler{
		cfg:              cfg,
		store:            st,
		dav:              dav,
		scanner:          sc,
		qc:               qc,
		active:           active,
		serverID:         serverID,
		trustedProxies:   jellyfin.ParseIPNets(cfg.GetTrustedProxies()),
		adminAllowedNets: jellyfin.ParseIPNets(cfg.GetAdminAllowedCIDRs()),
	}
}

// HandleInternalRescan accepts loopback (127.0.0.1/::1) or valid internal token POSTs from
// external automation (e.g. Sonarr/Radarr).
func (h *Handler) HandleInternalRescan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	wantTok := h.cfg.GetInternalToken()
	// Accept the renamed header first, falling back to the pre-rename one so an
	// already-deployed caller (external automation) keeps rescanning through the upgrade.
	gotTok := strings.TrimSpace(r.Header.Get("X-Tektifin-Token"))
	if gotTok == "" {
		gotTok = strings.TrimSpace(r.Header.Get("X-FinLite-Token"))
	}
	if wantTok != "" {
		// Constant-time compare: a byte-wise != leaks the token prefix through
		// response timing to anyone who can reach this endpoint.
		if subtle.ConstantTimeCompare([]byte(gotTok), []byte(wantTok)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	} else {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			http.Error(w, "loopback only", http.StatusForbidden)
			return
		}
		// When no internal token is set (loopback-only mode), reject any request
		// that carries forwarding headers: a proxy in front could be spoofing the
		// loopback peer address.
		for _, hdr := range []string{"X-Forwarded-For", "X-Real-IP", "CF-Connecting-IP", "Forwarded", "X-Forwarded-Host", "X-Forwarded-Proto"} {
			if r.Header.Get(hdr) != "" {
				http.Error(w, "forwarding headers not allowed", http.StatusForbidden)
				return
			}
		}
	}
	var req rescanRequest
	// The body is optional and most callers send none, so an empty payload is not
	// an error while a malformed or oversized one is reported explicitly.
	if err := decodeOptionalJSONBody(w, r, rescanBodyLimit, &req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json body"})
		return
	}
	query := r.URL.Query()
	paths := rescanPaths(r, req)
	if len(paths) > rescanMaxPaths {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("too many paths (max %d)", rescanMaxPaths)})
		return
	}
	wait := req.Wait || query.Get("wait") == "1" || strings.EqualFold(query.Get("wait"), "true")
	forceMeta := req.ForceMeta || query.Get("force_meta") == "1"
	forceReprobe := req.ForceReprobe || query.Get("force_reprobe") == "1"

	if h.scanner == nil {
		// Without a scanner nothing can start; report success either way so a
		// fire-and-forget caller and a waiting caller both see a coherent answer.
		code := http.StatusAccepted
		if wait {
			code = http.StatusOK
		}
		writeJSON(w, code, map[string]any{"ok": true, "started": false})
		return
	}

	if len(paths) > 0 {
		if wait {
			// ScanPaths validates before it claims the slot, so a bad path answers
			// 400 while a storage failure mid-scan keeps its partial result.
			res, err := h.scanner.ScanPaths(r.Context(), paths, forceMeta, forceReprobe)
			switch {
			case errors.Is(err, metadata.ErrScanRunning):
				writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
			case err != nil && res == nil:
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			case err != nil:
				writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error(), "result": res})
			default:
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
			}
			return
		}
		started, err := h.scanner.TriggerPathsAsync(paths, forceMeta, forceReprobe)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "started": started, "paths": paths})
		return
	}

	if wait {
		err := h.scanner.ScanSyncOpts(r.Context(), forceMeta, forceReprobe)
		switch {
		case errors.Is(err, metadata.ErrScanRunning):
			writeJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error()})
		case err != nil:
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		default:
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "scan": h.scanner.Status()})
		}
		return
	}
	started := h.scanner.TriggerAsyncOpts(forceMeta, forceReprobe)
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "started": started})
}

// rescanBodyLimit caps how much JSON /internal/rescan and /admin/api/scan read,
// and rescanMaxPaths caps how many paths a single request may queue.
const (
	rescanBodyLimit = 256 * 1024
	rescanMaxPaths  = 64
)

// rescanRequest is the optional JSON body accepted by both scan endpoints. Every
// field has a query-parameter spelling as well, so a shell one-liner and a JSON
// caller reach the same code path.
type rescanRequest struct {
	Paths        []string `json:"paths"`
	Path         string   `json:"path"`
	Wait         bool     `json:"wait"`
	ForceMeta    bool     `json:"force_meta"`
	ForceReprobe bool     `json:"force_reprobe"`
}

// decodeOptionalJSONBody decodes at most limit bytes of r.Body into v. A body that
// is absent or nothing but whitespace decodes to the zero value, which is what
// makes the payload optional; oversized bodies return *http.MaxBytesError.
func decodeOptionalJSONBody(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// rescanPaths folds the query-parameter and JSON-body path spellings into the
// ordered list ResolvePaths will validate and collapse.
func rescanPaths(r *http.Request, req rescanRequest) []string {
	query := r.URL.Query()
	paths := make([]string, 0, len(query["path"])+len(req.Paths)+1)
	for _, raw := range query["path"] {
		if p := strings.TrimSpace(raw); p != "" {
			paths = append(paths, p)
		}
	}
	for _, raw := range req.Paths {
		if p := strings.TrimSpace(raw); p != "" {
			paths = append(paths, p)
		}
	}
	if p := strings.TrimSpace(req.Path); p != "" {
		paths = append(paths, p)
	}
	return paths
}

// ServeHTTP handles /admin UI and /admin/api/* management endpoints.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Admin IP allowlist: if configured, only allow requests from allowed CIDRs.
	if len(h.adminAllowedNets) > 0 {
		clientIP := jellyfin.ClientIPForRequest(r, h.trustedProxies)
		if !jellyfin.IPInNets(clientIP, h.adminAllowedNets) {
			http.Error(w, "admin access restricted", http.StatusForbidden)
			return
		}
	}

	// All /admin/api/* responses must never be cached.
	if strings.HasPrefix(r.URL.Path, "/admin/api/") && w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}

	p := strings.TrimRight(r.URL.Path, "/")
	if p == "" || p == "/admin" || p == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(adminHTML)
		return
	}

	cm := jellyfin.ParseMediaBrowserAuth(r)
	_, u, err := h.store.LookupSession(cm.Token)
	if err != nil || !u.IsAdmin {
		http.Error(w, "admin authentication required", http.StatusUnauthorized)
		return
	}

	switch {
	case p == "/admin/api/diagnostics" && r.Method == http.MethodGet:
		h.HandleDiagnostics(w, r, h.serverVersion, h.startedAt)
	case p == "/admin/api/status" && r.Method == http.MethodGet:
		h.handleStatus(w, r)
	case p == "/admin/api/activity" && r.Method == http.MethodGet:
		h.handleActivity(w, r)
	case p == "/admin/api/quickconnect" && r.Method == http.MethodPost:
		h.handleQuickConnectApprove(w, r, u)
	case p == "/admin/api/scan" && r.Method == http.MethodPost:
		h.handleAdminScan(w, r)
	case p == "/admin/api/blurhash-backfill" && r.Method == http.MethodPost:
		n := 0
		if h.scanner != nil {
			n = h.scanner.BackfillBlurHashes()
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updated": n})
	case p == "/admin/api/backup-nas" && r.Method == http.MethodPost:
		h.handleBackupToNAS(w, r)
	case strings.HasPrefix(p, "/admin/api/export-watch/") && r.Method == http.MethodGet:
		uid := strings.TrimPrefix(p, "/admin/api/export-watch/")
		exp, err := h.store.ExportUserWatchState(uid)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tektifin-watch-%s.json"`, safeFilenamePart(exp.Username)))
		writeJSON(w, http.StatusOK, exp)
	case strings.HasPrefix(p, "/admin/api/import-watch/") && r.Method == http.MethodPost:
		uid := strings.TrimPrefix(p, "/admin/api/import-watch/")
		var exp store.WatchStateExport
		if err := json.NewDecoder(io.LimitReader(r.Body, 8*1024*1024)).Decode(&exp); err != nil {
			http.Error(w, "invalid watch export json", http.StatusBadRequest)
			return
		}
		restored, err := h.store.ImportUserWatchState(uid, &exp)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restored": restored})
	case p == "/admin/api/users" && r.Method == http.MethodGet:
		users, _ := h.store.ListUsers()
		writeJSON(w, http.StatusOK, users)
	case p == "/admin/api/users" && r.Method == http.MethodPost:
		h.handleCreateUser(w, r)
	case strings.HasPrefix(p, "/admin/api/users/") && r.Method == http.MethodPatch:
		uid := strings.TrimPrefix(p, "/admin/api/users/")
		h.handleUpdateUser(w, r, u, uid)
	case strings.HasPrefix(p, "/admin/api/users/") && r.Method == http.MethodDelete:
		uid := strings.TrimPrefix(p, "/admin/api/users/")
		if store.NormalizeID(uid) == u.ID {
			http.Error(w, "cannot delete active admin user", http.StatusBadRequest)
			return
		}
		if err := h.store.DeleteUser(uid); err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case p == "/admin/api/devices" && r.Method == http.MethodGet:
		devs, _ := h.store.ListDevices(u.ID, true)
		type devRow struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Client   string `json:"client"`
			Device   string `json:"device"`
			Version  string `json:"version"`
			LastSeen int64  `json:"last_seen_at"`
		}
		out := make([]devRow, 0, len(devs))
		for _, d := range devs {
			id := d.DeviceID
			if id == "" && len(d.Token) >= 16 {
				id = d.Token[:16]
			}
			out = append(out, devRow{ID: id, Username: d.Username, Client: d.Client, Device: d.Device, Version: d.Version, LastSeen: d.LastSeenAt})
		}
		writeJSON(w, http.StatusOK, out)
	case strings.HasPrefix(p, "/admin/api/devices/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(p, "/admin/api/devices/")
		_ = h.store.DeleteDevice(id, u.ID, true)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case p == "/admin/api/collections" && r.Method == http.MethodGet:
		cols, _ := h.store.ListCollections()
		if cols == nil {
			cols = []store.Collection{}
		}
		writeJSON(w, http.StatusOK, cols)
	case p == "/admin/api/collections" && r.Method == http.MethodPost:
		var body struct {
			Name     string   `json:"name"`
			Overview string   `json:"overview"`
			ItemIDs  []string `json:"item_ids"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		col, err := h.store.CreateCollection(body.Name, body.Overview, body.ItemIDs)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusCreated, col)
	case strings.HasPrefix(p, "/admin/api/collections/") && r.Method == http.MethodDelete:
		cid := strings.TrimPrefix(p, "/admin/api/collections/")
		_ = h.store.DeleteCollection(cid)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case p == "/admin/api/catalog" && r.Method == http.MethodGet:
		items, _, _ := h.store.QueryItems(store.ItemFilter{
			IncludeKinds: []string{"Series", "Movie"},
			Limit:        300,
		})
		type row struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
			Name string `json:"name"`
			Year int    `json:"year"`
		}
		out := make([]row, 0, len(items))
		for _, it := range items {
			out = append(out, row{ID: it.ID, Kind: it.Kind, Name: it.Name, Year: it.Year})
		}
		writeJSON(w, http.StatusOK, out)
	case p == "/admin/api/apikeys" && r.Method == http.MethodGet:
		keys, _ := h.store.ListAPIKeys()
		// The raw token is only ever returned once, at creation. Listings carry a
		// preview plus the non-secret TokenID used for revocation.
		type maskedKey struct {
			Preview   string `json:"preview"`
			TokenHash string `json:"id"`
			Label     string `json:"label"`
			CreatedAt int64  `json:"created_at"`
			LastSeen  int64  `json:"last_seen_at"`
		}
		out := make([]maskedKey, 0, len(keys))
		for _, k := range keys {
			prev := k.Token
			if len(prev) > 10 {
				prev = prev[:6] + "…" + prev[len(prev)-4:]
			}
			out = append(out, maskedKey{Preview: prev, TokenHash: store.TokenID(k.Token), Label: k.Label, CreatedAt: k.CreatedAt, LastSeen: k.LastSeenAt})
		}
		writeJSON(w, http.StatusOK, out)
	case p == "/admin/api/apikeys" && r.Method == http.MethodPost:
		var body struct {
			Label string `json:"label"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		label := strings.TrimSpace(body.Label)
		if label == "" {
			label = "API Key"
		}
		sess, err := h.store.CreateSession(u.ID, label, label, "apikey-"+store.NewRandomID()[:8], "1.0", true, label)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"token": sess.Token, "label": sess.Label})
	case strings.HasPrefix(p, "/admin/api/apikeys/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(p, "/admin/api/apikeys/")
		// Revokes by TokenID as listed, and still accepts a raw token so existing
		// scripts keep working.
		if err := h.store.DeleteAPIKeyByID(id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				http.Error(w, "api key not found", http.StatusNotFound)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case p == "/admin/api/settings" && r.Method == http.MethodPost:
		h.handleUpdateSettings(w, r)
	case p == "/admin/api/test-discord" && r.Method == http.MethodPost:
		hook := h.cfg.GetDiscordWebhook()
		if hook == "" {
			http.Error(w, "Discord webhook not configured", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		if err := metadata.SendDiscordEmbed(ctx, hook, "Tektifin Test Notification", "Connected! New episodes and movies will be reported here."); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		http.NotFound(w, r)
	}
}

// handleAdminScan is the console's scan trigger. It accepts the same optional
// paths as /internal/rescan, so the UI can offer "rescan this folder" without a
// second endpoint, but it always answers 200 with the live status a caller polls.
func (h *Handler) handleAdminScan(w http.ResponseWriter, r *http.Request) {
	var req rescanRequest
	if err := decodeOptionalJSONBody(w, r, rescanBodyLimit, &req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid json body"})
		return
	}
	query := r.URL.Query()
	forceMeta := req.ForceMeta || query.Get("force_meta") == "1"
	forceReprobe := req.ForceReprobe || query.Get("force_reprobe") == "1"
	paths := rescanPaths(r, req)
	if len(paths) > rescanMaxPaths {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": fmt.Sprintf("too many paths (max %d)", rescanMaxPaths)})
		return
	}

	started := false
	if h.scanner != nil {
		if len(paths) > 0 {
			var err error
			started, err = h.scanner.TriggerPathsAsync(paths, forceMeta, forceReprobe)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return
			}
		} else {
			started = h.scanner.TriggerAsyncOpts(forceMeta, forceReprobe)
		}
	}
	var scanStat metadata.ScanStatus
	if h.scanner != nil {
		scanStat = h.scanner.Status()
	}
	if len(paths) > 0 {
		writeJSON(w, http.StatusOK, map[string]any{"started": started, "scan": scanStat, "paths": paths})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"started": started, "scan": scanStat})
}

func (h *Handler) handleBackupToNAS(w http.ResponseWriter, r *http.Request) {
	if h.dav == nil {
		http.Error(w, "storage unavailable", http.StatusServiceUnavailable)
		return
	}
	gzBytes, err := h.store.SnapshotGzipBytes()
	if err != nil {
		http.Error(w, "snapshot failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := h.dav.PutRootPath(ctx, "MediaServerData/Backups/tektifin.db.gz", gzBytes, "application/gzip"); err != nil {
		http.Error(w, "NAS upload failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	_ = h.store.SetMeta("last_backup_at", time.Now().UTC().Format(time.RFC3339))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "bytes": len(gzBytes)})
}

func (h *Handler) handleStatus(w http.ResponseWriter, r *http.Request) {
	counts, _ := h.store.GetCounts()
	libs, _ := h.store.ListLibraries()
	lastScanAt, _ := h.store.GetMeta("last_scan_at")
	lastSummary, _ := h.store.GetMeta("last_scan_summary")
	lastBackupAt, _ := h.store.GetMeta("last_backup_at")

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	var scanStat metadata.ScanStatus
	if h.scanner != nil {
		scanStat = h.scanner.Status()
	}
	directRedirect := h.dav != nil && h.dav.CanSignStream()

	writeJSON(w, http.StatusOK, map[string]any{
		"server_name":        h.cfg.GetServerName(),
		"server_id":          h.serverID,
		"public_url":         h.cfg.PublicURL,
		"default_stream":     h.cfg.GetDefaultStreamMode(),
		"direct_redirect":    directRedirect,
		"lan_stream_base":    h.cfg.GetLANStreamBaseURL(),
		"tmdb_configured":    h.cfg.GetTMDBKey() != "",
		"discord_configured": h.cfg.GetDiscordWebhook() != "",
		"counts":             counts,
		"libraries":          libs,
		"scan":               scanStat,
		"last_scan_at":       lastScanAt,
		"last_scan_summary":  lastSummary,
		"last_backup_at":     lastBackupAt,
		"mem_alloc_mib":      float64(ms.Alloc) / (1024 * 1024),
		"mem_sys_mib":        float64(ms.Sys) / (1024 * 1024),
	})
}

func (h *Handler) handleActivity(w http.ResponseWriter, r *http.Request) {
	var streams []jellyfin.ActiveStream
	if h.active != nil {
		streams = h.active.ListLive()
	}
	if streams == nil {
		streams = []jellyfin.ActiveStream{}
	}
	history, _ := h.store.ListWatchHistory(25)
	if history == nil {
		history = []store.WatchHistoryEntry{}
	}
	stats, _ := h.store.GetUserWatchStats()
	if stats == nil {
		stats = []store.UserWatchStats{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active_streams": streams,
		"history":        history,
		"user_stats":     stats,
	})
}

func (h *Handler) handleQuickConnectApprove(w http.ResponseWriter, r *http.Request, adminUser *store.User) {
	if h.qc == nil {
		http.Error(w, "quick connect unavailable", http.StatusNotImplemented)
		return
	}
	var body struct {
		Code   string `json:"code"`
		UserID string `json:"user_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil || strings.TrimSpace(body.Code) == "" {
		http.Error(w, "6-digit code required", http.StatusBadRequest)
		return
	}
	targetUID := body.UserID
	if targetUID == "" {
		targetUID = adminUser.ID
	}
	if !h.qc.Authorize(body.Code, targetUID) {
		http.Error(w, "code not found or expired", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *Handler) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username   string `json:"username"`
		Password   string `json:"password"`
		IsAdmin    bool   `json:"is_admin"`
		StreamMode string `json:"stream_mode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if len(body.Password) < 4 {
		http.Error(w, "password must be at least 4 characters", http.StatusBadRequest)
		return
	}
	u, err := h.store.CreateUser(body.Username, body.Password, body.IsAdmin, body.StreamMode)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, u)
}

func (h *Handler) handleUpdateUser(w http.ResponseWriter, r *http.Request, caller *store.User, uid string) {
	var body struct {
		Password          string    `json:"password"`
		IsAdmin           *bool     `json:"is_admin"`
		StreamMode        string    `json:"stream_mode"`
		AudioLang         *string   `json:"audio_lang"`
		SubtitleLang      *string   `json:"subtitle_lang"`
		SubtitleMode      *string   `json:"subtitle_mode"`
		LANRedirect       *bool     `json:"lan_redirect"`
		AniListToken      *string   `json:"anilist_token"`
		EnabledLibraries  *[]string `json:"enabled_libraries"`
		MaxParentalRating *int      `json:"max_parental_rating"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	existing, err := h.store.GetUserByID(uid)
	if err != nil {
		http.Error(w, "user not found", http.StatusNotFound)
		return
	}
	// Demoting yourself would lock the console out with no path back in; the
	// DELETE path already refuses the same thing.
	if caller != nil && store.NormalizeID(uid) == caller.ID && body.IsAdmin != nil && !*body.IsAdmin {
		http.Error(w, "cannot remove your own administrator privileges", http.StatusBadRequest)
		return
	}
	if body.Password != "" {
		if len(body.Password) < 4 {
			http.Error(w, "password too short", http.StatusBadRequest)
			return
		}
		if err := h.store.UpdateUserPassword(uid, body.Password); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	isAdmin := existing.IsAdmin
	if body.IsAdmin != nil {
		isAdmin = *body.IsAdmin
	}
	mode := existing.StreamMode
	if body.StreamMode != "" {
		mode = body.StreamMode
	}
	if err := h.store.UpdateUserSettings(uid, isAdmin, mode); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.AudioLang != nil || body.SubtitleLang != nil || body.SubtitleMode != nil || body.LANRedirect != nil {
		al := existing.AudioLang
		if body.AudioLang != nil {
			al = *body.AudioLang
		}
		sl := existing.SubtitleLang
		if body.SubtitleLang != nil {
			sl = *body.SubtitleLang
		}
		sm := existing.SubtitleMode
		if body.SubtitleMode != nil {
			sm = *body.SubtitleMode
		}
		if err := h.store.UpdateUserPreferences(uid, al, sl, sm, body.LANRedirect); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if body.EnabledLibraries != nil || body.MaxParentalRating != nil {
		enLibs := existing.EnabledLibraries
		if body.EnabledLibraries != nil {
			enLibs = *body.EnabledLibraries
		}
		maxR := existing.MaxParentalRating
		if body.MaxParentalRating != nil {
			maxR = *body.MaxParentalRating
		}
		if err := h.store.UpdateUserPermissions(uid, enLibs, maxR); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if body.AniListToken != nil {
		if err := h.store.SetUserAniListToken(uid, *body.AniListToken); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	updated, _ := h.store.GetUserByID(uid)
	writeJSON(w, http.StatusOK, updated)
}

func (h *Handler) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DefaultStream  string  `json:"default_stream_mode"`
		TMDBAPIKey     *string `json:"tmdb_api_key"`
		DiscordWebhook *string `json:"discord_webhook"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	if body.DefaultStream != "" {
		if err := h.cfg.SetDefaultStreamMode(body.DefaultStream); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.TMDBAPIKey != nil {
		if err := h.cfg.SetTMDBKey(*body.TMDBAPIKey); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if body.DiscordWebhook != nil {
		if err := h.cfg.SetDiscordWebhook(*body.DiscordWebhook); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"default_stream":     h.cfg.GetDefaultStreamMode(),
		"tmdb_configured":    h.cfg.GetTMDBKey() != "",
		"discord_configured": h.cfg.GetDiscordWebhook() != "",
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// safeFilenamePart reduces a username to characters that cannot break out of the
// quoted filename argument of a Content-Disposition header, falling back to "user".
func safeFilenamePart(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "user"
	}
	return b.String()
}
