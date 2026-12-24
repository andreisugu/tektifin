package jellyfin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
	"github.com/andreisugu/tektifin/internal/subtitles"
)

// Handler serves the Jellyfin 10.10 REST API surface for Fladder, Findroid, Infuse, Kodi, and Seerr.
type Handler struct {
	cfg       *config.Config
	store     *store.Store
	dav       storage.Backend
	fetcher   *metadata.Fetcher
	scanner   *metadata.Scanner
	subs      *subtitles.Client
	qc        *QuickConnectStore
	active    *ActiveSessionTracker
	auth      *authRateLimiter
	qcInit    *authRateLimiter // per-IP limit for /QuickConnect/Initiate
	qcConnect *authRateLimiter // per-IP limit for /QuickConnect/Connect
	ws        *WSHub
	serverID  string

	// Network policy, parsed once from config so no request pays for CIDR parsing.
	trustedProxies []*net.IPNet
	lanNets        []*net.IPNet
	corsOrigins    map[string]struct{}
	corsAllowAll   bool

	// Detached work (scrobbles, refreshes, remote-search enrichment) runs under
	// bgCtx and is counted in bgWG, so Close can cancel it and wait instead of
	// letting it race the handler's dependencies being torn down. bgMu makes Close
	// terminal: once it flips bgClosed no new job can be registered, so bgWG is
	// never Added to while Wait is running.
	bgMu     sync.Mutex
	bgClosed bool
	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup

	// trickMu guards trickCache, the bounded TTL memo of .trickplay listings that
	// keeps item detail at one storage listing per item per 10 minutes.
	trickMu    sync.Mutex
	trickCache map[string]trickplayCacheEntry

	// playstateStops suppresses exact stop retries independently per session.
	playstateStops *playstateStopTracker

	// now is injectable in tests for deterministic parental-schedule checks.
	now func() time.Time

	// Optional lightweight metrics hook (nil when /metrics is disabled).
	onAuthFailure func()
}

// SetAuthFailureHook registers an optional callback invoked on failed logins.
func (h *Handler) SetAuthFailureHook(fn func()) {
	h.onAuthFailure = fn
}

// SyncPlayGroupCount returns the current number of active SyncPlay rooms.
func (h *Handler) SyncPlayGroupCount() int {
	manager := p4SyncPlayManagerFor(h)
	manager.mu.Lock()
	defer manager.mu.Unlock()
	manager.evictIdleLocked(h.nowTime())
	return len(manager.rooms)
}

// NewHandler wires all Jellyfin API dependencies.
func NewHandler(cfg *config.Config, st *store.Store, dav storage.Backend, fetcher *metadata.Fetcher, scanner *metadata.Scanner, serverID string) *Handler {
	h := &Handler{
		cfg:            cfg,
		store:          st,
		dav:            dav,
		fetcher:        fetcher,
		scanner:        scanner,
		subs:           subtitles.NewClient(),
		qc:             NewQuickConnectStore(),
		active:         NewActiveSessionTracker(),
		auth:           newAuthRateLimiter(),
		qcInit:         newRateLimiter(qcInitiateRateLimitMax, qcRateLimitWindow, qcRateLimitMaxKeys),
		qcConnect:      newRateLimiter(qcConnectRateLimitMax, qcRateLimitWindow, qcRateLimitMaxKeys),
		ws:             NewWSHub(),
		serverID:       serverID,
		trickCache:     make(map[string]trickplayCacheEntry),
		playstateStops: newPlaystateStopTracker(),
		now:            time.Now,
	}
	h.bgCtx, h.bgCancel = context.WithCancel(context.Background())
	h.trustedProxies = parseIPNets(cfg.GetTrustedProxies())
	h.lanNets = parseIPNets(cfg.GetLANCIDRs())
	h.corsOrigins, h.corsAllowAll = parseCORSOrigins(cfg.GetCORSAllowedOrigins())
	h.ws.SessionsSnapshot = h.wsSessionsSnapshot
	if scanner != nil {
		// One scan can add, refresh or prune any number of rows. Reported here with
		// concrete IDs, a targeted scan lets clients refresh exactly what moved and
		// lets the trickplay memo drop only the items whose files changed, instead
		// of a bare "library changed" that forces every grid and tile listing to
		// start over.
		scanner.SetChangeFunc(func(addedIDs, updatedIDs, removedIDs []string) {
			for _, ids := range [][]string{addedIDs, updatedIDs, removedIDs} {
				for _, id := range ids {
					h.trickplayCacheInvalidate(id)
				}
			}
			// Non-nil slices keep ItemsAdded/ItemsUpdated/ItemsRemoved as [] on the
			// wire; native clients decode them as arrays, not nullable.
			h.ws.BroadcastLibraryChanged(nonNilIDs(addedIDs), nonNilIDs(updatedIDs), nonNilIDs(removedIDs))
		})
	}
	return h
}

// runBackground detaches fn onto its own goroutine under a timeout derived from
// the handler context. bgWG makes Close wait for it and bgCancel aborts it, so no
// scrobble or refresh outlives the handler that started it.
func (h *Handler) runBackground(timeout time.Duration, fn func(ctx context.Context)) {
	h.bgMu.Lock()
	if h.bgClosed {
		h.bgMu.Unlock()
		return
	}
	h.bgWG.Add(1)
	h.bgMu.Unlock()
	parent := h.bgCtx
	if parent == nil {
		parent = context.Background()
	}
	go func() {
		defer h.bgWG.Done()
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		fn(ctx)
	}()
}

// parseCORSOrigins normalizes the allowlist once: an empty list, or one that still
// contains "*", keeps the wildcard behaviour every native client expects.
func parseCORSOrigins(origins []string) (map[string]struct{}, bool) {
	set := make(map[string]struct{}, len(origins))
	for _, o := range origins {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if o == "*" {
			return nil, true
		}
		set[strings.ToLower(o)] = struct{}{}
	}
	if len(set) == 0 {
		return nil, true
	}
	return set, false
}

// QuickConnect exposes the shared QuickConnectStore to /admin.
func (h *Handler) QuickConnect() *QuickConnectStore { return h.qc }

// ActiveSessions exposes currently playing streams to /admin.
func (h *Handler) ActiveSessions() *ActiveSessionTracker { return h.active }

// hasCollections reports whether any BoxSet exists; Jellyfin only offers the
// Collections view to users once at least one collection does.
func (h *Handler) hasCollections() bool {
	if h.store == nil {
		return false
	}
	c, err := h.store.GetCounts()
	return err == nil && c.BoxSetCount > 0
}

// userDto renders one user with the server-wide collections view flag.
func (h *Handler) userDto(u *store.User) UserDto {
	return toUserDto(u, h.serverID, h.hasCollections())
}

// pushUserDataChanged mirrors Jellyfin's UserDataChanged event to that user's own
// sockets, which is what makes played/favorite state sync across their devices.
func (h *Handler) pushUserDataChanged(userID string, ud *store.UserData, itemID, kind string) {
	if h.ws == nil || userID == "" || ud == nil {
		return
	}
	dto := toUserDataDto(&store.Item{ID: itemID, Kind: kind, UserData: ud})
	h.ws.BroadcastUserDataChanged(userID, dto)
}

// ServeHTTP dispatches Jellyfin 10.10 endpoints with case-insensitive path matching and CORS headers.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.applyCORS(w, r)
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS, HEAD")
	w.Header().Set("Access-Control-Allow-Headers", "Authorization, X-Emby-Authorization, X-Emby-Token, X-MediaBrowser-Token, Content-Type, Range")
	w.Header().Set("Access-Control-Expose-Headers", "Content-Range, Accept-Ranges, Content-Length, ETag")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if compressibleRequest(r) {
		gw := newGzipResponseWriter(w)
		h.serve(gw, r)
		_ = gw.Close()
		return
	}
	h.serve(w, r)
}

// serve routes one request onto w; aliases under /jellyfin and /emby are trimmed first.
func (h *Handler) serve(w http.ResponseWriter, r *http.Request) {
	rawPath := r.URL.Path
	lower := strings.ToLower(rawPath)
	if strings.HasPrefix(lower, "/jellyfin/") {
		rawPath = rawPath[len("/jellyfin"):]
		lower = lower[len("/jellyfin"):]
	} else if strings.HasPrefix(lower, "/emby/") {
		rawPath = rawPath[len("/emby"):]
		lower = lower[len("/emby"):]
	}
	trimmed := strings.TrimRight(rawPath, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	lowerTrim := strings.ToLower(trimmed)
	segs := splitPath(trimmed)
	lowSegs := splitPath(lowerTrim)

	// --- Public Unauthenticated Endpoints ---
	switch {
	case lowerTrim == "/health" || lowerTrim == "/healthz":
		if lowerTrim == "/health" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Healthy"))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "server": h.cfg.GetServerName()})
		return
	case lowerTrim == "/system/info/public":
		h.handleSystemInfoPublic(w, r)
		return
	case lowerTrim == "/system/ping":
		writeJSON(w, http.StatusOK, "Jellyfin Server")
		return
	case lowerTrim == "/branding/configuration":
		writeJSON(w, http.StatusOK, map[string]any{"LoginDisclaimer": "", "CustomCss": "", "SplashscreenEnabled": false})
		return
	case lowerTrim == "/quickconnect/enabled":
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		if h.cfg.IsQuickConnectDisabled() {
			writeJSON(w, http.StatusOK, false)
			return
		}
		writeJSON(w, http.StatusOK, true)
		return
	case lowerTrim == "/quickconnect/initiate" && (r.Method == http.MethodPost || r.Method == http.MethodGet):
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		if h.cfg.IsQuickConnectDisabled() {
			writeWireException(w, wireExceptionAuthentication)
			return
		}
		h.handleQuickConnectInitiate(w, r)
		return
	case lowerTrim == "/quickconnect/connect" && r.Method == http.MethodGet:
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		if h.cfg.IsQuickConnectDisabled() {
			writeWireException(w, wireExceptionAuthentication)
			return
		}
		h.handleQuickConnectConnect(w, r)
		return
	case lowerTrim == "/users/authenticatewithquickconnect" && r.Method == http.MethodPost:
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		if h.cfg.IsQuickConnectDisabled() {
			writeWireException(w, wireExceptionAuthentication)
			return
		}
		h.handleAuthenticateWithQuickConnect(w, r)
		return
	case lowerTrim == "/users/public":
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		h.handleUsersPublic(w, r)
		return
	case lowerTrim == "/users/authenticatebyname" && r.Method == http.MethodPost:
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		h.handleAuthenticateByName(w, r)
		return
	case lowerTrim == "/api/auth/forward" && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		h.HandleForwardAuth(w, r, h.cfg.GetForwardAuthHeader())
		return
	case lowerTrim == "/users/forgotpassword" && r.Method == http.MethodPost:
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		h.handleForgotPassword(w, r)
		return
	case lowerTrim == "/users/forgotpassword/pin" && r.Method == http.MethodPost:
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-store")
		}
		h.handleForgotPasswordPin(w, r)
		return
	// Public artwork reads only: POST/DELETE fall through to the authenticated
	// admin upload/delete routes instead of being served anonymously.
	case len(lowSegs) == 5 && lowSegs[0] == "items" && lowSegs[2] == "images" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.handleGetItemImageByIndex(w, r, segs[1], segs[3], segs[4])
		return
	case len(lowSegs) >= 4 && lowSegs[0] == "items" && lowSegs[2] == "images" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.handleItemImage(w, r, segs[1], segs[3])
		return
	case len(lowSegs) >= 3 && lowSegs[0] == "users" && lowSegs[2] == "images" && r.Method == http.MethodGet:
		h.handleGetUserImage(w, r, segs[1])
		return
	// External subtitle stream delivery matches Jellyfin 10.10.7's [AllowAnonymous]
	// SubtitleController so native players (libmpv/Fladder/ExoPlayer/<track>) can
	// fetch DeliveryUrl without an Authorization header. When a caller DOES pass
	// credentials, validate them and enforce item ACL / parental caps as usual.
	case isSubtitleRoute(lowSegs) && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		cm := ParseMediaBrowserAuth(r)
		if cm.Token != "" {
			sess, u, err := h.store.LookupSession(cm.Token)
			if err != nil {
				writeAuthChallenge(w)
				return
			}
			if !h.authorizeSession(w, r, sess, u, lowSegs, lowerTrim) {
				return
			}
			r = withAuth(r, u, sess, cm)
		}
		itemID, sourceID, idx, ext := subtitleRouteParts(segs, lowSegs)
		h.handleSubtitleStream(w, r, itemID, sourceID, idx, ext)
		return
	}
	if h.routeP2MediaBrandingPublic(w, r, segs, lowSegs, lowerTrim) {
		return
	}
	if h.routeP3LongTailPublic(w, r, segs, lowSegs, lowerTrim) {
		return
	}

	// --- Authenticate all remaining Jellyfin endpoints ---
	cm := ParseMediaBrowserAuth(r)
	sess, u, err := h.store.LookupSession(cm.Token)
	if err != nil {
		writeAuthChallenge(w)
		return
	}
	if !h.authorizeSession(w, r, sess, u, lowSegs, lowerTrim) {
		return
	}
	r = withAuth(r, u, sess, cm)

	// Authenticated API responses must never be cached by Cloudflare or any CDN.
	// Set no-store unless an explicit Cache-Control was already written (e.g. images).
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}

	// --- Authenticated Endpoints ---
	if h.routeP2LibraryStructure(w, r, segs, lowSegs, lowerTrim) {
		return
	}
	if h.routeP2LibraryItems(w, r, segs, lowSegs, lowerTrim) {
		return
	}
	if h.routeP2MetadataRemote(w, r, segs, lowSegs, lowerTrim) {
		return
	}
	if h.routeP2MediaBrandingAuth(w, r, segs, lowSegs, lowerTrim) {
		return
	}
	if h.routeP2Diagnostics(w, r, segs, lowSegs, lowerTrim) {
		return
	}
	if h.routeP3SessionRemote(w, r, segs, lowSegs, lowerTrim) {
		return
	}
	if h.routeP3LongTailAuth(w, r, segs, lowSegs, lowerTrim) {
		return
	}
	if h.routeP4SyncPlay(w, r, segs, lowSegs, lowerTrim) {
		return
	}
	switch {
	case lowerTrim == "/api/totp/status" && r.Method == http.MethodGet:
		h.HandleTOTPStatus(w, r)
		return
	case lowerTrim == "/api/totp/setup" && r.Method == http.MethodPost:
		h.HandleTOTPSetup(w, r)
		return
	case lowerTrim == "/api/totp/verify" && r.Method == http.MethodPost:
		h.HandleTOTPVerify(w, r)
		return
	case lowerTrim == "/api/totp/disable" && r.Method == http.MethodPost:
		h.HandleTOTPDisable(w, r)
		return
	case lowerTrim == "/socket" && r.Method == http.MethodGet:
		// Jellyfin's realtime API; unauthenticated callers already got 401 above.
		h.handleWebSocket(w, r)
		return
	case lowerTrim == "/quickconnect/authorize" && r.Method == http.MethodPost:
		h.handleQuickConnectAuthorize(w, r)
		return

	// Item Images Inventory + Admin Upload/Delete (public GET lives above)
	case len(lowSegs) == 3 && lowSegs[0] == "items" && lowSegs[2] == "images" && r.Method == http.MethodGet:
		h.handleItemImages(w, r, segs[1])
		return
	case len(lowSegs) == 6 && lowSegs[0] == "items" && lowSegs[2] == "images" && lowSegs[5] == "index" && r.Method == http.MethodPost:
		h.handleUpdateItemImageIndex(w, r, segs[1], segs[3], segs[4])
		return
	case len(lowSegs) == 5 && lowSegs[0] == "items" && lowSegs[2] == "images" && r.Method == http.MethodPost:
		h.handleSetItemImageByIndex(w, r, segs[1], segs[3], segs[4])
		return
	case len(lowSegs) >= 4 && lowSegs[0] == "items" && lowSegs[2] == "images" && r.Method == http.MethodPost:
		h.handleUploadItemImage(w, r, segs[1], segs[3])
		return
	case len(lowSegs) == 5 && lowSegs[0] == "items" && lowSegs[2] == "images" && r.Method == http.MethodDelete:
		h.handleDeleteItemImageByIndex(w, r, segs[1], segs[3], segs[4])
		return
	case len(lowSegs) >= 4 && lowSegs[0] == "items" && lowSegs[2] == "images" && r.Method == http.MethodDelete:
		h.handleDeleteItemImage(w, r, segs[1], segs[3])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "items" && lowSegs[2] == "externalidinfos" && r.Method == http.MethodGet:
		h.handleExternalIDInfos(w, r, segs[1])
		return
	case len(lowSegs) >= 3 && lowSegs[0] == "users" && lowSegs[2] == "images" && r.Method == http.MethodPost:
		h.handleUploadUserImage(w, r, segs[1])
		return
	case len(lowSegs) >= 3 && lowSegs[0] == "users" && lowSegs[2] == "images" && r.Method == http.MethodDelete:
		h.handleDeleteUserImage(w, r, segs[1])
		return
	case lowerTrim == "/userimage":
		switch r.Method {
		case http.MethodGet:
			h.handleGetUserImageOfficial(w, r)
		case http.MethodPost:
			h.handlePostUserImageOfficial(w, r)
		case http.MethodDelete:
			h.handleDeleteUserImageOfficial(w, r)
		default:
			writeWireException(w, wireExceptionMethodNotAllowed)
		}
		return
	case (len(lowSegs) == 3 && lowSegs[0] == "users" && lowSegs[2] == "password" || lowerTrim == "/users/password") && r.Method == http.MethodPost:
		targetUID := u.ID
		explicitTarget := false
		if len(segs) == 3 {
			targetUID = segs[1]
			explicitTarget = true
		} else if queryUserID := queryAny(r.URL.Query(), "userId", "UserId"); queryUserID != "" {
			targetUID = queryUserID
			explicitTarget = true
		}
		h.handleChangePassword(w, r, targetUID, explicitTarget)
		return
	case lowerTrim == "/devices" && r.Method == http.MethodGet:
		h.handleListDevicesP14a(w, r)
		return
	case lowerTrim == "/devices" && r.Method == http.MethodDelete:
		h.handleDeleteDevice(w, r)
		return
	case lowerTrim == "/devices/info" && r.Method == http.MethodGet:
		h.handleGetDeviceInfoP14a(w, r)
		return
	case lowerTrim == "/devices/options" && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		if r.Method == http.MethodGet {
			h.handleGetDeviceOptionsP14a(w, r)
		} else {
			h.handleUpdateDeviceOptionsP14a(w, r)
		}
		return
	case lowerTrim == "/system/info":
		h.handleSystemInfo(w, r)
		return
	case lowerTrim == "/system/endpoint":
		h.handleSystemEndpointP14b(w, r)
		return
	case lowerTrim == "/getutctime" && r.Method == http.MethodGet:
		h.handleGetUtcTimeP14b(w, r)
		return
	case lowerTrim == "/users" && r.Method == http.MethodGet:
		h.handleListUsers(w, r)
		return
	case lowerTrim == "/users" && r.Method == http.MethodPost:
		h.handleUpdateUser(w, r)
		return
	case lowerTrim == "/users/me":
		writeJSON(w, http.StatusOK, h.userDto(u))
		return
	case len(lowSegs) == 2 && lowSegs[0] == "users" && r.Method == http.MethodGet:
		h.handleGetUser(w, r, segs[1])
		return
	case lowerTrim == "/users/new" && r.Method == http.MethodPost:
		h.handleCreateUser(w, r)
		return
	case len(lowSegs) == 2 && lowSegs[0] == "users" && r.Method == http.MethodDelete:
		h.handleDeleteUser(w, r, segs[1])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "users" && lowSegs[2] == "policy" && r.Method == http.MethodPost:
		h.handleUpdateUserPolicy(w, r, segs[1])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "users" && lowSegs[2] == "groupingoptions" && r.Method == http.MethodGet:
		h.handleGroupingOptions(w, r, segs[1])
		return
	case lowerTrim == "/userviews/groupingoptions" && r.Method == http.MethodGet:
		h.handleGroupingOptions(w, r, "")
		return
	case lowerTrim == "/auth/keys" && (r.Method == http.MethodGet || r.Method == http.MethodPost):
		h.handleAuthKeys(w, r)
		return
	case len(lowSegs) == 3 && lowSegs[0] == "auth" && lowSegs[1] == "keys" && r.Method == http.MethodDelete:
		h.handleAuthKeyRevoke(w, r, segs[2])
		return
	case lowerTrim == "/auth/providers" && r.Method == http.MethodGet:
		h.handleAuthProvidersP14b(w, r)
		return
	case lowerTrim == "/auth/passwordresetproviders" && r.Method == http.MethodGet:
		h.handlePasswordResetProvidersP14b(w, r)
		return
	case lowerTrim == "/users/configuration" && r.Method == http.MethodPost:
		targetUID := queryAny(r.URL.Query(), "userId", "UserId")
		if targetUID == "" {
			targetUID = u.ID
		}
		h.handleUpdateUserConfig(w, r, targetUID)
		return
	case len(lowSegs) == 3 && lowSegs[0] == "users" && lowSegs[2] == "configuration" && r.Method == http.MethodPost:
		h.handleUpdateUserConfig(w, r, segs[1])
		return
	case lowerTrim == "/sessions/logout" && r.Method == http.MethodPost:
		_ = h.store.DeleteSession(sess.Token)
		h.active.Stop(sess.Token)
		w.WriteHeader(http.StatusNoContent)
		return
	case lowerTrim == "/sessions/playing/ping" && r.Method == http.MethodPost:
		h.active.Touch(sess.Token)
		w.WriteHeader(http.StatusNoContent)
		return
	case lowerTrim == "/videos/activeencodings":
		w.WriteHeader(http.StatusNoContent)
		return
	case lowerTrim == "/plugins" && r.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, []any{})
		return
	case lowerTrim == "/scheduledtasks" && r.Method == http.MethodGet:
		h.handleScheduledTasksListP14b(w, r)
		return
	case len(lowSegs) == 3 && lowSegs[0] == "scheduledtasks" && lowSegs[1] == "running" && (r.Method == http.MethodPost || r.Method == http.MethodDelete):
		if r.Method == http.MethodPost {
			h.handleScheduledTaskStartP14b(w, r, segs[2])
		} else {
			h.handleScheduledTaskStopP14b(w, r, segs[2])
		}
		return
	case len(lowSegs) == 3 && lowSegs[0] == "scheduledtasks" && lowSegs[2] == "triggers" && r.Method == http.MethodPost:
		h.handleScheduledTaskTriggersP14b(w, r, segs[1])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "scheduledtasks" && r.Method == http.MethodGet:
		h.handleScheduledTaskGetP14b(w, r, segs[1])
		return
	case lowerTrim == "/system/info/storage":
		h.handleSystemInfoStorage(w, r)
		return
	case lowerTrim == "/sessions/viewing" && r.Method == http.MethodPost:
		h.handleSessionsViewingP14a(w, r)
		return
	case lowerTrim == "/sessions/capabilities" && r.Method == http.MethodPost:
		h.handleSessionsCapabilitiesP14a(w, r)
		return
	case lowerTrim == "/sessions/capabilities/full" && r.Method == http.MethodPost:
		h.handleSessionsCapabilitiesFullP14a(w, r)
		return
	case lowerTrim == "/sessions" && r.Method == http.MethodGet:
		h.handleSessions(w, r)
		return
	case len(lowSegs) == 2 && lowSegs[0] == "displaypreferences":
		h.handleDisplayPrefs(w, r, segs[1])
		return

	// Views, Libraries & Media/Updated Webhook
	case (len(lowSegs) == 3 && lowSegs[0] == "users" && lowSegs[2] == "views") || lowerTrim == "/userviews":
		if len(lowSegs) == 3 {
			r = requestWithUserIDP17(r, segs[1])
		}
		h.handleViews(w, r)
		return
	case lowerTrim == "/library/mediafolders":
		h.handleViews(w, r)
		return
	case lowerTrim == "/library/virtualfolders":
		h.handleVirtualFolders(w, r)
		return
	case lowerTrim == "/library/refresh" && r.Method == http.MethodPost:
		if u.IsAdmin && h.scanner != nil {
			h.scanner.TriggerAsync(false)
		}
		w.WriteHeader(http.StatusNoContent)
		return
	case lowerTrim == "/library/media/updated" && r.Method == http.MethodPost:
		h.handleMediaUpdated(w, r)
		return
	case lowerTrim == "/items/counts":
		c, _ := h.store.GetCounts()
		writeJSON(w, http.StatusOK, map[string]any{
			"MovieCount":      c.MovieCount,
			"SeriesCount":     c.SeriesCount,
			"EpisodeCount":    c.EpisodeCount,
			"ArtistCount":     0,
			"ProgramCount":    0,
			"TrailerCount":    0,
			"SongCount":       0,
			"AlbumCount":      0,
			"MusicVideoCount": 0,
			"BoxSetCount":     c.BoxSetCount,
			"BookCount":       0,
			"ItemCount":       c.MovieCount + c.SeriesCount + c.EpisodeCount,
		})
		return

	// Native Playlists & Collections (BoxSet)
	case lowerTrim == "/playlists" && r.Method == http.MethodPost:
		h.handleCreatePlaylist(w, r)
		return
	case lowerTrim == "/playlists" && r.Method == http.MethodGet:
		h.handleListPlaylists(w, r)
		return
	case len(lowSegs) == 3 && lowSegs[0] == "playlists" && lowSegs[2] == "items":
		h.handlePlaylistItems(w, r, segs[1])
		return
	case len(lowSegs) == 6 && lowSegs[0] == "playlists" && lowSegs[2] == "items" && lowSegs[4] == "move" && r.Method == http.MethodPost:
		h.handleMovePlaylistItem(w, r, segs[1], segs[3], segs[5])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "playlists" && lowSegs[2] == "users" && r.Method == http.MethodGet:
		h.handleGetPlaylistUsers(w, r, segs[1])
		return
	case len(lowSegs) == 4 && lowSegs[0] == "playlists" && lowSegs[2] == "users":
		switch r.Method {
		case http.MethodGet:
			h.handleGetPlaylistUser(w, r, segs[1], segs[3])
		case http.MethodPost:
			h.handleUpdatePlaylistUser(w, r, segs[1], segs[3])
		case http.MethodDelete:
			h.handleRemovePlaylistUser(w, r, segs[1], segs[3])
		default:
			writeWireException(w, wireExceptionMethodNotAllowed)
		}
		return
	case len(lowSegs) == 2 && lowSegs[0] == "playlists" && r.Method == http.MethodGet:
		h.handleGetPlaylist(w, r, segs[1])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "playlists" && r.Method == http.MethodPost:
		h.handleUpdatePlaylist(w, r, segs[1])
		return
	case lowerTrim == "/collections" && r.Method == http.MethodPost:
		h.handleCreateCollection(w, r)
		return
	case lowerTrim == "/collections" && r.Method == http.MethodGet:
		h.handleListCollections(w, r)
		return
	case len(lowSegs) == 3 && lowSegs[0] == "collections" && lowSegs[2] == "items":
		h.handleCollectionItems(w, r, segs[1])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "items" && r.Method == http.MethodDelete:
		if err := h.store.DeletePlaylist(u.ID, segs[1]); err == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if u.IsAdmin {
			if err := h.store.DeleteCollection(segs[1]); err == nil {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		writeWireException(w, wireExceptionSecurity)
		return

	// In-App Metadata Edit, Identify & Single-Item Refresh
	case lowerTrim == "/items/remotesearch/series" && r.Method == http.MethodPost:
		h.handleRemoteSearch(w, r, "series")
		return
	case lowerTrim == "/items/remotesearch/movie" && r.Method == http.MethodPost:
		h.handleRemoteSearch(w, r, "movie")
		return
	case len(lowSegs) == 4 && lowSegs[0] == "items" && lowSegs[1] == "remotesearch" && lowSegs[2] == "apply" && r.Method == http.MethodPost:
		h.handleRemoteSearchApply(w, r, segs[3])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "items" && lowSegs[2] == "refresh" && r.Method == http.MethodPost:
		h.handleRefreshItem(w, r, segs[1])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "items" && r.Method == http.MethodPost:
		h.handleUpdateItemMetadata(w, r, segs[1])
		return

	// Latest, Resume, HideFromResume, NextUp & Upcoming
	case (len(lowSegs) == 4 && lowSegs[0] == "users" && lowSegs[2] == "items" && lowSegs[3] == "latest") || lowerTrim == "/items/latest":
		if len(lowSegs) == 4 {
			r = requestWithUserIDP17(r, segs[1])
		}
		h.handleLatest(w, r)
		return
	case (len(lowSegs) == 4 && lowSegs[0] == "users" && lowSegs[2] == "items" && lowSegs[3] == "resume") || lowerTrim == "/useritems/resume":
		if len(lowSegs) == 4 {
			r = requestWithUserIDP17(r, segs[1])
		}
		h.handleResume(w, r)
		return
	case len(lowSegs) == 5 && lowSegs[0] == "users" && lowSegs[2] == "items" && lowSegs[4] == "hidefromresume" && r.Method == http.MethodPost:
		h.handleHideFromResume(w, r, segs[3])
		return
	case lowerTrim == "/shows/nextup":
		h.handleNextUp(w, r)
		return
	case len(lowSegs) == 3 && lowSegs[0] == "shows" && lowSegs[2] == "nextup":
		// Jellyfin 10.10 also exposes /Shows/{seriesId}/NextUp for "next episode".
		h.handleNextUpForSeries(w, r, segs[1])
		return
	case lowerTrim == "/shows/upcoming":
		h.handleUpcoming(w, r)
		return

	// Remote Subtitle Search & Download (Keyless OpenSubtitles v3 -> WebDAV PUT)
	case len(lowSegs) == 5 && lowSegs[0] == "items" && lowSegs[2] == "remotesearch" && lowSegs[3] == "subtitles" && r.Method == http.MethodGet:
		h.handleRemoteSubtitleSearch(w, r, segs[1], segs[4])
		return
	case len(lowSegs) == 5 && lowSegs[0] == "items" && lowSegs[2] == "remotesearch" && lowSegs[3] == "subtitles" && r.Method == http.MethodPost:
		h.handleRemoteSubtitleDownload(w, r, segs[1], segs[4])
		return

	// Browse, Ancestors & Item Details
	case lowerTrim == "/items/root" || (len(lowSegs) == 4 && lowSegs[0] == "users" && lowSegs[2] == "items" && lowSegs[3] == "root"):
		h.handleRootFolder(w, r)
		return
	case lowerTrim == "/items/suggestions" || (len(lowSegs) == 3 && lowSegs[0] == "users" && lowSegs[2] == "suggestions"):
		h.handleSuggestions(w, r)
		return
	case len(lowSegs) == 3 && lowSegs[0] == "items" && lowSegs[2] == "ancestors":
		h.handleAncestors(w, r, segs[1])
		return
	case (len(lowSegs) == 3 && lowSegs[0] == "users" && lowSegs[2] == "items") || lowerTrim == "/items":
		h.handleQueryItems(w, r)
		return
	case len(lowSegs) == 4 && lowSegs[0] == "users" && lowSegs[2] == "items":
		h.handleGetItem(w, r, segs[3])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "items" && lowSegs[1] != "filters" && lowSegs[1] != "filters2":
		h.handleGetItem(w, r, segs[1])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "shows" && lowSegs[2] == "seasons":
		h.handleShowSeasons(w, r, segs[1])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "shows" && lowSegs[2] == "episodes":
		h.handleShowEpisodes(w, r, segs[1])
		return

	// Playback, MediaSegments (MKV Chapters + AniSkip), Direct-Play Streaming, Offline Download & Subtitles
	case len(lowSegs) == 3 && lowSegs[0] == "items" && lowSegs[2] == "playbackinfo":
		h.handlePlaybackInfo(w, r, segs[1])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "mediasegments":
		h.handleMediaSegments(w, r, segs[1])
		return
	case len(lowSegs) == 5 && lowSegs[0] == "videos" && lowSegs[2] == "trickplay" && lowSegs[4] == "tiles.m3u8":
		h.handleTrickplayPlaylist(w, r, segs[1], lowSegs[3])
		return
	case len(lowSegs) == 5 && lowSegs[0] == "videos" && lowSegs[2] == "trickplay":
		h.handleTrickplayTile(w, r, segs[1], lowSegs[3], segs[4])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "videos" && (lowSegs[2] == "stream" || strings.HasPrefix(lowSegs[2], "stream.")):
		h.handleVideoStream(w, r, segs[1])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "audio" && (lowSegs[2] == "stream" || strings.HasPrefix(lowSegs[2], "stream.")):
		// Theme songs and other audio items share the video streaming path, which
		// already enforces library access, Range/HEAD and container MIME types.
		h.handleVideoStream(w, r, segs[1])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "videos" && lowSegs[2] == "directurl":
		h.handleDirectUrl(w, r, segs[1])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "items" && (lowSegs[2] == "download" || lowSegs[2] == "file"):
		h.handleDownload(w, r, segs[1])
		return
	case isSubtitleRoute(lowSegs):
		itemID, sourceID, idx, ext := subtitleRouteParts(segs, lowSegs)
		h.handleSubtitleStream(w, r, itemID, sourceID, idx, ext)
		return

	// Watch Progress, Played & Favorites (isolated per user + Track Memory + Watch History + AniList Scrobble)
	case len(lowSegs) == 2 && lowSegs[0] == "playingitems" && r.Method == http.MethodPost:
		h.handlePlayingItemsStart(w, r, segs[1])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "playingitems" && r.Method == http.MethodDelete:
		h.handlePlayingItemsStopped(w, r, segs[1])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "playingitems" && lowSegs[2] == "progress" && r.Method == http.MethodPost:
		h.handlePlayingItemsProgress(w, r, segs[1])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "useritems" && lowSegs[2] == "rating" && (r.Method == http.MethodPost || r.Method == http.MethodDelete):
		if r.Method == http.MethodPost {
			h.handleUpdateRating(w, r, segs[1])
		} else {
			h.handleDeleteRating(w, r, segs[1])
		}
		return
	case lowerTrim == "/sessions/playing" && r.Method == http.MethodPost:
		h.handlePlaybackLifecycleP17(w, r, playbackStartP17)
		return
	case lowerTrim == "/sessions/playing/progress" && r.Method == http.MethodPost:
		h.handlePlaybackLifecycleP17(w, r, playbackProgressP17)
		return
	case lowerTrim == "/sessions/playing/stopped" && r.Method == http.MethodPost:
		h.handlePlaybackLifecycleP17(w, r, playbackStopP17)
		return
	case len(lowSegs) == 4 && lowSegs[0] == "users" && lowSegs[2] == "playeditems":
		h.handlePlayedToggle(w, r, segs[3])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "userplayeditems":
		h.handlePlayedToggle(w, r, segs[1])
		return
	case len(lowSegs) == 4 && lowSegs[0] == "users" && lowSegs[2] == "favoriteitems":
		h.handleFavoriteToggle(w, r, segs[3])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "userfavoriteitems":
		h.handleFavoriteToggle(w, r, segs[1])
		return

	// Genres, People (Cast), Studios, Search, Similar, Recommendations & Safe Empty Stubs
	case len(lowSegs) == 2 && lowSegs[0] == "genres" && r.Method == http.MethodGet:
		h.handleGetGenre(w, r, segs[1])
		return
	case len(lowSegs) == 2 && lowSegs[0] == "studios" && r.Method == http.MethodGet:
		h.handleGetStudio(w, r, segs[1])
		return
	case lowerTrim == "/genres":
		h.handleGenres(w, r)
		return
	case lowerTrim == "/persons":
		h.handlePersons(w, r)
		return
	case len(lowSegs) == 2 && lowSegs[0] == "persons":
		h.handleGetPerson(w, r, segs[1])
		return
	case lowerTrim == "/studios":
		h.handleStudios(w, r)
		return
	case lowerTrim == "/search/hints":
		h.handleSearchHints(w, r)
		return
	case lowerTrim == "/items/filters":
		fo, _ := h.store.GetFilterOptions(queryAny(r.URL.Query(), "parentId", "ParentId"))
		writeJSON(w, http.StatusOK, fo)
		return
	case lowerTrim == "/items/filters2" && r.Method == http.MethodGet:
		h.handleFilters2(w, r)
		return
	case len(lowSegs) == 3 && (lowSegs[0] == "items" || lowSegs[0] == "shows" || lowSegs[0] == "movies") && lowSegs[2] == "similar":
		h.handleSimilar(w, r, segs[1])
		return
	case lowerTrim == "/movies/recommendations":
		h.handleMovieRecommendations(w, r)
		return
	case len(lowSegs) == 3 && lowSegs[0] == "items" && (lowSegs[2] == "specialfeatures" || lowSegs[2] == "localtrailers"):
		h.handleItemExtras(w, r, segs[1], lowSegs[2])
		return
	case len(lowSegs) == 5 && lowSegs[0] == "users" && lowSegs[2] == "items" && (lowSegs[4] == "specialfeatures" || lowSegs[4] == "localtrailers"):
		h.handleItemExtras(w, r, segs[3], lowSegs[4])
		return
	case len(lowSegs) == 3 && lowSegs[0] == "items" && (lowSegs[2] == "thememedia" || lowSegs[2] == "themesongs" || lowSegs[2] == "themevideos"):
		h.handleItemThemes(w, r, segs[1], lowSegs[2])
		return
	case len(lowSegs) == 5 && lowSegs[0] == "users" && lowSegs[2] == "items" && (lowSegs[4] == "thememedia" || lowSegs[4] == "themesongs" || lowSegs[4] == "themevideos"):
		h.handleItemThemes(w, r, segs[3], lowSegs[4])
		return
	case ((len(lowSegs) == 3 && lowSegs[0] == "items" && lowSegs[2] == "intros") ||
		(len(lowSegs) == 5 && lowSegs[0] == "users" && lowSegs[2] == "items" && lowSegs[4] == "intros")) && r.Method == http.MethodGet:
		itemID := segs[1]
		if len(lowSegs) == 5 {
			itemID = segs[3]
		}
		h.handleItemIntros(w, r, itemID)
		return
	case lowerTrim == "/livetv/channels" || lowerTrim == "/musicgenres":
		writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}})
		return
	case lowerTrim == "/livetv/info":
		writeJSON(w, http.StatusOK, map[string]any{"IsEnabled": false, "EnabledUsers": []string{}})
		return
	case strings.HasPrefix(lowerTrim, "/localization/"):
		h.handleLocalization(w, r, lowSegs[len(lowSegs)-1])
		return
	case isUserDataRoute(lowSegs):
		// Reads serve the stored state; POSTs push it (Trakt/Infuse/Kodi sync).
		if r.Method == http.MethodPost && (len(lowSegs) == 3 || len(lowSegs) == 5) {
			targetUID := ""
			if len(lowSegs) == 5 {
				targetUID = segs[1]
			}
			h.handleUpdateUserData(w, r, targetUID, segs[len(segs)-2])
			return
		}
		h.handleItemUserData(w, r, segs, lowSegs)
		return
	default:
		writeRouteNotFound(w)
	}
}

// --- Quick Connect Handlers ---

// rateLimitCheck applies a per-IP sliding-window rate limit. On failure it writes
// 429 with Retry-After and returns false.
func (h *Handler) rateLimitCheck(w http.ResponseWriter, r *http.Request, limiter *authRateLimiter) bool {
	ip := h.clientIP(r)
	if ok, retryAfter := limiter.allow(ip, time.Now()); !ok {
		seconds := int((retryAfter + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		writeWireStatus(w, http.StatusTooManyRequests)
		return false
	}
	return true
}

func (h *Handler) handleQuickConnectInitiate(w http.ResponseWriter, r *http.Request) {
	if !h.rateLimitCheck(w, r, h.qcInit) {
		return
	}
	cm := ParseMediaBrowserAuth(r)
	e := h.qc.Initiate(cm)
	writeJSON(w, http.StatusOK, map[string]any{
		"Authenticated": e.Authenticated,
		"Secret":        e.Secret,
		"Code":          e.Code,
		"DeviceId":      cm.DeviceID,
		"DeviceName":    cm.Device,
		"AppName":       cm.Client,
		"AppVersion":    cm.Version,
		"DateAdded":     e.DateAdded.Format("2006-01-02T15:04:05.0000000Z"),
	})
}

func (h *Handler) handleQuickConnectConnect(w http.ResponseWriter, r *http.Request) {
	if !h.rateLimitCheck(w, r, h.qcConnect) {
		return
	}
	secret := queryAny(r.URL.Query(), "secret", "Secret")
	if strings.TrimSpace(secret) == "" {
		writeWireValidationProblem(w, "secret", "The secret field is required.")
		return
	}
	e, ok := h.qc.Connect(secret)
	if !ok {
		// QuickConnectController catches ResourceNotFoundException and returns
		// NotFound("Unknown secret"), which serializes as a JSON string.
		writeJSON(w, http.StatusNotFound, "Unknown secret")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"Authenticated": e.Authenticated,
		"Secret":        e.Secret,
		"Code":          e.Code,
		"DateAdded":     e.DateAdded.Format("2006-01-02T15:04:05.0000000Z"),
	})
}

func (h *Handler) handleQuickConnectAuthorize(w http.ResponseWriter, r *http.Request) {
	if h.cfg.IsQuickConnectDisabled() {
		writeWireException(w, wireExceptionAuthentication)
		return
	}
	u := currentUser(r)
	code := queryAny(r.URL.Query(), "code", "Code")
	if code == "" {
		var body struct {
			Code string `json:"Code"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
		code = body.Code
	}
	if strings.TrimSpace(code) == "" {
		writeWireValidationProblem(w, "code", "The code field is required.")
		return
	}
	if !h.qc.Authorize(code, u.ID) {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	writeJSON(w, http.StatusOK, true)
}

func (h *Handler) handleAuthenticateWithQuickConnect(w http.ResponseWriter, r *http.Request) {
	if !h.rateLimitCheck(w, r, h.auth) {
		return
	}
	var body struct {
		Secret string `json:"Secret"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if strings.TrimSpace(body.Secret) == "" {
		writeWireValidationProblem(w, "Secret", "The Secret field is required.")
		return
	}
	e, ok := h.qc.Consume(body.Secret)
	if !ok {
		writeWireException(w, wireExceptionAuthentication)
		return
	}
	u, err := h.store.GetUserByID(e.UserID)
	if err != nil {
		writeWireException(w, wireExceptionAuthentication)
		return
	}
	if !h.authorizeLogin(w, r, u) {
		return
	}
	cm := ParseMediaBrowserAuth(r)
	if cm.Client == "" {
		cm = e.ClientMeta
	}
	sess, err := h.store.CreateSession(u.ID, cm.Client, cm.Device, cm.DeviceID, cm.Version, false, "")
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, AuthenticationResult{
		User:        h.userDto(u),
		SessionInfo: h.sessionDtoForRequest(sess, u, r),
		AccessToken: sess.Token,
		ServerId:    h.serverID,
	})
}

// --- System & User Handlers ---

func (h *Handler) handleSystemInfoPublic(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, PublicSystemInfo{
		LocalAddress:           h.cfg.PublicURL,
		ServerName:             h.cfg.GetServerName(),
		Version:                ServerVersion,
		ProductName:            "Jellyfin Server",
		OperatingSystem:        "Linux",
		Id:                     h.serverID,
		StartupWizardCompleted: true,
	})
}

func (h *Handler) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, SystemInfo{
		PublicSystemInfo: PublicSystemInfo{
			LocalAddress:           h.cfg.PublicURL,
			ServerName:             h.cfg.GetServerName(),
			Version:                ServerVersion,
			ProductName:            "Jellyfin Server",
			OperatingSystem:        "Linux",
			Id:                     h.serverID,
			StartupWizardCompleted: true,
		},
		OperatingSystemDisplayName: "Linux (Tektifin)",
		SupportsLibraryMonitor:     true,
		WebSocketPortNumber:        8096,
		EncoderLocation:            "None",
		SystemArchitecture:         "X64",
		CompletedInstallations:     []any{},
		CastReceiverApplications:   []any{},
		ServerType:                 "Tektifin",
	})
}

func (h *Handler) handleUsersPublic(w http.ResponseWriter, r *http.Request) {
	if h.cfg.HidePublicUsers {
		writeJSON(w, http.StatusOK, []UserDto{})
		return
	}
	users, err := h.store.ListUsers()
	if err != nil {
		writeJSON(w, http.StatusOK, []UserDto{})
		return
	}
	local := isLocalNetworkIP(h.clientIP(r))
	deviceID := strings.TrimSpace(ParseMediaBrowserAuth(r).DeviceID)
	hasCollections := h.hasCollections()
	out := make([]UserDto, 0, len(users))
	for i := range users {
		u := &users[i]
		if u.IsHidden {
			continue
		}
		if !local && !u.EnableRemoteAccess {
			continue
		}
		if deviceID != "" && !u.Policy.EnableAllDevices && !containsString(u.Policy.EnabledDevices, deviceID) {
			continue
		}
		out = append(out, toUserDto(u, h.serverID, hasCollections))
	}
	writeJSON(w, http.StatusOK, out)
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func queryTriBool(q map[string][]string, keys ...string) *bool {
	for _, key := range keys {
		if values := q[key]; len(values) > 0 {
			if strings.EqualFold(values[0], "true") {
				v := true
				return &v
			}
			if strings.EqualFold(values[0], "false") {
				v := false
				return &v
			}
		}
	}
	return nil
}

func (h *Handler) handleListUsers(w http.ResponseWriter, r *http.Request) {
	values := r.URL.Query()
	isHidden, ok := p17BoolParamP17(w, values, "isHidden")
	if !ok {
		return
	}
	isDisabled, ok := p17BoolParamP17(w, values, "isDisabled")
	if !ok {
		return
	}
	users, err := h.store.ListUsers()
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	// Official 10.10.7 allows every authenticated caller to list users. Use
	// toUserDto rather than store.User so credential fields never enter the wire DTO.
	out := make([]UserDto, 0, len(users))
	hasCollections := h.hasCollections()
	for i := range users {
		if isHidden != nil && users[i].IsHidden != *isHidden {
			continue
		}
		if isDisabled != nil && users[i].IsDisabled != *isDisabled {
			continue
		}
		out = append(out, toUserDto(&users[i], h.serverID, hasCollections))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleGetUser(w http.ResponseWriter, r *http.Request, uid string) {
	caller := currentUser(r)
	uid = store.NormalizeID(uid)
	if uid != caller.ID && !caller.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	target, err := h.store.GetUserByID(uid)
	if err != nil {
		// Live Jellyfin 10.10.7 rejects Guid.Empty through model validation /
		// ArgumentException (400 production text). Other missing ids follow the
		// controller's NotFound("User not found") JSON-string response.
		if uid == "00000000000000000000000000000000" {
			writeWireException(w, wireExceptionArgument)
			return
		}
		writeJSON(w, http.StatusNotFound, "User not found")
		return
	}
	writeJSON(w, http.StatusOK, h.userDto(target))
}

func (h *Handler) handleUpdateUserConfig(w http.ResponseWriter, r *http.Request, targetUID string) {
	caller := currentUser(r)
	target, err := h.store.GetUserByID(targetUID)
	if err != nil {
		writeRouteNotFound(w)
		return
	}
	if !canUpdateUser(caller, target, true) {
		writeJSON(w, http.StatusForbidden, "User configuration update not allowed")
		return
	}
	var patch userConfigPatch
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&patch); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if field, message, ok := patch.validate(); !ok {
		writeWireValidationProblem(w, field, message)
		return
	}
	if err := h.store.UpdateUserConfigurationValues(target.ID, applyUserConfigPatch(target, &patch)); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleAuthenticateByName(w http.ResponseWriter, r *http.Request) {
	if !h.rateLimitCheck(w, r, h.auth) {
		return
	}
	ip := h.clientIP(r)
	var body struct {
		Username string `json:"Username"`
		Pw       string `json:"Pw"`
		Password string `json:"Password"`
		TotpCode string `json:"TotpCode"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	pw := body.Pw
	if pw == "" {
		pw = body.Password
	}
	u, err := h.store.AuthenticateUser(body.Username, pw)
	if err != nil {
		if errors.Is(err, store.ErrAuthFailed) {
			if h.onAuthFailure != nil {
				h.onAuthFailure()
			}
			writeWireException(w, wireExceptionAuthentication)
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	totpCode := strings.TrimSpace(body.TotpCode)
	if totpCode == "" {
		totpCode = strings.TrimSpace(r.Header.Get("X-Tektifin-TOTP"))
	}
	totpOK, totpErr := h.VerifyUserTOTP(u.ID, totpCode)
	if totpErr != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if !totpOK {
		if h.onAuthFailure != nil {
			h.onAuthFailure()
		}
		w.Header().Set("X-Tektifin-TOTP-Required", "true")
		writeWireException(w, wireExceptionAuthentication)
		return
	}
	h.auth.reset(ip)
	if !h.authorizeLogin(w, r, u) {
		return
	}
	cm := ParseMediaBrowserAuth(r)
	sess, err := h.store.CreateSession(u.ID, cm.Client, cm.Device, cm.DeviceID, cm.Version, false, "")
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, AuthenticationResult{
		User:        h.userDto(u),
		SessionInfo: h.sessionDtoForRequest(sess, u, r),
		AccessToken: sess.Token,
		ServerId:    h.serverID,
	})
}

func (h *Handler) handleSessions(w http.ResponseWriter, r *http.Request) {
	sess := currentSession(r)
	u := currentUser(r)
	out := []SessionInfoDto{h.sessionDtoForRequest(sess, u, r)}
	// Surface the caller's own stream first so remote-control clients see what is playing.
	if as, ok := h.active.Get(sess.Token); ok {
		h.attachNowPlaying(&out[0], as)
	}
	if u.IsAdmin {
		for _, as := range h.active.List() {
			if as.SessionKey == sess.Token {
				continue
			}
			dto := SessionInfoDto{
				Id:                       as.SessionKey[:minInt(32, len(as.SessionKey))],
				UserId:                   as.UserID,
				UserName:                 as.Username,
				AdditionalUsers:          []SessionUserInfo{},
				Client:                   as.Client,
				DeviceName:               as.Device,
				LastActivityDate:         formatISO(as.UpdatedAt),
				LastPlaybackCheckIn:      formatISO(as.UpdatedAt),
				IsActive:                 true,
				PlayableMediaTypes:       []string{"Video"},
				SupportedCommands:        []string{},
				ServerId:                 h.serverID,
				NowPlayingQueue:          []QueueItem{},
				NowPlayingQueueFullItems: []BaseItemDto{},
			}
			h.attachNowPlaying(&dto, as)
			out = append(out, dto)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleDisplayPrefs(w http.ResponseWriter, r *http.Request, prefsID string) {
	u := currentUser(r)
	client := r.URL.Query().Get("client")
	if client == "" {
		client = "default"
	}
	if r.Method == http.MethodPost {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
		if err == nil && len(raw) > 0 {
			_ = h.store.SetDisplayPrefs(u.ID, client, prefsID, string(raw))
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	saved, _ := h.store.GetDisplayPrefs(u.ID, client, prefsID)
	if saved != "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(saved))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"Id":                 prefsID,
		"SortBy":             "SortName",
		"SortOrder":          "Ascending",
		"RememberIndexing":   false,
		"RememberSorting":    false,
		"PrimaryImageHeight": 250,
		"PrimaryImageWidth":  250,
		"CustomPrefs":        map[string]string{},
		"Client":             client,
	})
}

// --- Views & Playlists ---

func (h *Handler) handleViews(w http.ResponseWriter, r *http.Request) {
	legacyMediafolders := strings.HasSuffix(strings.ToLower(r.URL.Path), "/mediafolders")
	u := currentUser(r)
	if !legacyMediafolders {
		// PROBE-NEEDED: Views' unknown-user wire shape is not captured; the
		// shared resolver currently uses the proven UserData ProblemDetails shape.
		var ok bool
		u, ok = h.resolveUserDataTargetP17(w, r, "")
		if !ok {
			return
		}
	}
	libs, err := h.store.ListLibraries()
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	includeHidden := strings.EqualFold(queryAny(r.URL.Query(), "includeHidden", "IncludeHidden"), "true")
	excluded := map[string]bool{}
	if !includeHidden && u != nil && !legacyMediafolders {
		for _, id := range u.MyMediaExcludes {
			excluded[store.NormalizeID(id)] = true
		}
	}
	allowed := make([]store.Library, 0, len(libs))
	for _, l := range libs {
		if u != nil && !u.CanAccessLibrary(l.ID) {
			continue
		}
		if excluded[l.ID] {
			continue
		}
		allowed = append(allowed, l)
	}
	if legacyMediafolders && u != nil && len(u.OrderedViews) > 0 {
		// Keep the legacy route's caller-scoped ordering unchanged.
		rank := map[string]int{}
		for i, id := range u.OrderedViews {
			rank[store.NormalizeID(id)] = i + 1
		}
		for i := 1; i < len(allowed); i++ {
			for j := i; j > 0; j-- {
				ra, rb := rank[allowed[j].ID], rank[allowed[j-1].ID]
				if ra > 0 && (rb == 0 || ra < rb) {
					allowed[j], allowed[j-1] = allowed[j-1], allowed[j]
				} else {
					break
				}
			}
		}
	}
	items := make([]BaseItemDto, 0, len(allowed)+2)
	for _, l := range allowed {
		items = append(items, toLibraryDto(l, h.serverID))
	}
	if !legacyMediafolders {
		// Collections is a folder-policy-scoped virtual library.
		if cols, err := h.store.ListCollections(); err == nil && len(cols) > 0 {
			colViewID := store.DeterministicID("virtual:collections")
			if (u == nil || u.CanAccessLibrary(colViewID)) && !excluded[colViewID] {
				items = append(items, BaseItemDto{
					Name:              "Collections",
					ServerId:          h.serverID,
					Id:                colViewID,
					SortName:          "collections",
					Type:              "CollectionFolder",
					CollectionType:    "boxsets",
					IsFolder:          true,
					LocationType:      "FileSystem",
					Genres:            []string{},
					ProviderIds:       map[string]string{},
					ImageTags:         map[string]string{},
					BackdropImageTags: []string{},
					UserData:          UserItemDataDto{Key: colViewID, ItemId: colViewID},
				})
			}
		}
		if u != nil {
			playlists, err := h.scanVisiblePlaylists(u.ID, true)
			if err != nil {
				writeWireException(w, wireExceptionInternal)
				return
			}
			hidden := false
			for _, id := range playlistsViewPreferenceIDs(u.ID) {
				if excluded[id] {
					hidden = true
					break
				}
			}
			if len(playlists) > 0 && !hidden {
				items = append(items, h.newPlaylistsViewDto(u.ID))
			}
		}

		rank := map[string]int{}
		if u != nil {
			for i, id := range u.OrderedViews {
				rank[store.NormalizeID(id)] = i + 1
			}
		}
		rankFor := func(dto BaseItemDto) int {
			if value := rank[store.NormalizeID(dto.Id)]; value > 0 {
				return value
			}
			if dto.ParentId != "" {
				if value := rank[store.NormalizeID(dto.ParentId)]; value > 0 {
					return value
				}
			}
			if dto.CollectionType == "playlists" {
				return rank[legacyPlaylistsViewID()]
			}
			return 0
		}
		sortName := func(dto BaseItemDto) string {
			value := strings.ToLower(strings.TrimSpace(dto.SortName))
			if value == "" {
				value = strings.ToLower(strings.TrimSpace(dto.Name))
			}
			return value
		}
		sort.SliceStable(items, func(i, j int) bool {
			leftRank, rightRank := rankFor(items[i]), rankFor(items[j])
			if leftRank != rightRank {
				if leftRank == 0 {
					return false
				}
				if rightRank == 0 {
					return true
				}
				return leftRank < rightRank
			}
			left, right := sortName(items[i]), sortName(items[j])
			if left != right {
				return left < right
			}
			leftName, rightName := strings.ToLower(items[i].Name), strings.ToLower(items[j].Name)
			if leftName != rightName {
				return leftName < rightName
			}
			return items[i].Id < items[j].Id
		})
	}
	writeJSON(w, http.StatusOK, QueryResult{
		Items:            items,
		TotalRecordCount: len(items),
		StartIndex:       0,
	})
}

func (h *Handler) handleVirtualFolders(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	libs, _ := h.store.ListLibraries()
	out := make([]map[string]any, 0, len(libs))
	for _, l := range libs {
		// A restricted profile must not even learn that a hidden library exists.
		if u != nil && !u.CanAccessLibrary(l.ID) {
			continue
		}
		locations := []string{}
		if l.Prefix != "" {
			locations = append(locations, "/"+strings.TrimPrefix(l.Prefix, "/"))
		}
		out = append(out, map[string]any{
			"Name":           l.Name,
			"Locations":      locations,
			"CollectionType": l.CollectionType,
			"LibraryOptions": map[string]any{
				"PathInfos": []map[string]any{},
			},
			"ItemId":        l.ID,
			"RefreshStatus": "Idle",
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// --- Home & Browse ---

func (h *Handler) handleLatest(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if _, ok := p17Int32ParamP17(w, q, "startIndex", 0); !ok {
		return
	}
	limit, ok := p17Int32ParamP17(w, q, "limit", 16)
	if !ok {
		return
	}
	if _, ok := p17BoolParamP17(w, q, "enableTotalRecordCount"); !ok {
		return
	}
	enableUserData, ok := p17BoolParamP17(w, q, "enableUserData")
	if !ok {
		return
	}
	enableImages, ok := p17BoolParamP17(w, q, "enableImages")
	if !ok {
		return
	}
	isPlayed, ok := p17BoolParamP17(w, q, "isPlayed")
	if !ok {
		return
	}
	// PROBE-NEEDED: Latest's unknown-user wire shape is not captured; the
	// shared resolver currently uses the proven UserData ProblemDetails shape.
	u, ok := h.resolveUserDataTargetP17(w, r, "")
	if !ok {
		return
	}
	options := p17ClientDTOOptionsP17(enableUserData, enableImages)
	if limit == 0 {
		writeJSON(w, http.StatusOK, newBaseItemDTOWiresP17([]BaseItemDto{}, options))
		return
	}
	hidePlayed := u.HidePlayedInLatest || (isPlayed != nil && !*isPlayed)
	items, err := h.store.LatestItems(u.ID, queryAny(q, "parentId", "ParentId"), splitCSV(queryAny(q, "includeItemTypes", "IncludeItemTypes")), u.EffectiveLibraryIDs(), u.MaxParentalRating, hidePlayed, limit)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos := p17ClientItemDTOsP17(items, u, h.serverID)
	writeJSON(w, http.StatusOK, newBaseItemDTOWiresP17(dtos, options))
}

func (h *Handler) handleResume(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	startIndex, ok := p17Int32ParamP17(w, q, "startIndex", 0)
	if !ok {
		return
	}
	limit, ok := p17Int32ParamP17(w, q, "limit", 20)
	if !ok {
		return
	}
	if limit > store.MaxClientPageP17 {
		limit = store.MaxClientPageP17
	}
	enableTotal, ok := p17BoolParamP17(w, q, "enableTotalRecordCount")
	if !ok {
		return
	}
	enableUserData, ok := p17BoolParamP17(w, q, "enableUserData")
	if !ok {
		return
	}
	enableImages, ok := p17BoolParamP17(w, q, "enableImages")
	if !ok {
		return
	}
	// PROBE-NEEDED: Resume's unknown-user wire shape is not captured; the
	// shared resolver currently uses the proven UserData ProblemDetails shape.
	u, ok := h.resolveUserDataTargetP17(w, r, "")
	if !ok {
		return
	}
	includeTotal := enableTotal == nil || *enableTotal
	items, total, err := h.store.ResumeItemsPagedP17(u.ID, queryAny(q, "parentId", "ParentId"), u.EffectiveLibraryIDs(), u.MaxParentalRating, startIndex, limit, includeTotal)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos := p17ClientItemDTOsP17(items, u, h.serverID)
	writeJSON(w, http.StatusOK, newQueryResultWireP17(dtos, total, startIndex, p17ClientDTOOptionsP17(enableUserData, enableImages)))
}

func (h *Handler) handleNextUp(w http.ResponseWriter, r *http.Request) {
	h.serveNextUp(w, r, "")
}

// handleNextUpForSeries serves GET /Shows/{seriesId}/NextUp by pinning the series
// from the path while keeping every query parameter of /Shows/NextUp working.
func (h *Handler) handleNextUpForSeries(w http.ResponseWriter, r *http.Request, seriesID string) {
	h.serveNextUp(w, r, seriesID)
}

func (h *Handler) serveNextUp(w http.ResponseWriter, r *http.Request, seriesID string) {
	q := r.URL.Query()
	startIndex, ok := p17Int32ParamP17(w, q, "startIndex", 0)
	if !ok {
		return
	}
	limit, ok := p17Int32ParamP17(w, q, "limit", 20)
	if !ok {
		return
	}
	enableTotal, ok := p17BoolParamP17(w, q, "enableTotalRecordCount")
	if !ok {
		return
	}
	enableUserData, ok := p17BoolParamP17(w, q, "enableUserData")
	if !ok {
		return
	}
	enableImages, ok := p17BoolParamP17(w, q, "enableImages")
	if !ok {
		return
	}
	enableResumable, ok := p17BoolParamP17(w, q, "enableResumable")
	if !ok {
		return
	}
	// PROBE-NEEDED: nextUpDateCutoff (including the captured zero-valued 400),
	// disableFirstEpisode, and enableRewatching semantics remain unimplemented.
	parentID := queryAny(q, "parentId", "ParentId")
	if seriesID == "" {
		seriesID = queryAny(q, "seriesId", "SeriesId")
	}
	// PROBE-NEEDED: NextUp's unknown-user wire shape is not captured; the
	// shared resolver currently uses the proven UserData ProblemDetails shape.
	u, ok := h.resolveUserDataTargetP17(w, r, "")
	if !ok {
		return
	}
	// A pinned series is user input, so it needs the same access rule as the
	// episodes it would return; MAX/NextUp otherwise infers series from history.
	if seriesID != "" {
		ser, serErr := h.store.GetItem(seriesID, "", false)
		if serErr != nil {
			writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}})
			return
		}
		if !h.canAccessItem(u, ser) {
			writeWireException(w, wireExceptionSecurity)
			return
		}
	}
	includeTotal := enableTotal == nil || *enableTotal
	resumable := enableResumable != nil && *enableResumable
	items, total, err := h.store.NextUpItemsPagedP17(u.ID, parentID, seriesID, u.EffectiveLibraryIDs(), u.MaxParentalRating, startIndex, limit, resumable, includeTotal)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos := p17ClientItemDTOsP17(items, u, h.serverID)
	writeJSON(w, http.StatusOK, newQueryResultWireP17(dtos, total, startIndex, p17ClientDTOOptionsP17(enableUserData, enableImages)))
}

func (h *Handler) handleQueryItems(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	q := r.URL.Query()

	kinds := splitCSV(queryAny(q, "includeItemTypes", "IncludeItemTypes"))
	parentID := queryAny(q, "parentId", "ParentId")

	if h.isPlaylistsViewParent(r, parentID) {
		h.handlePlaylistViewItems(w, r)
		return
	}
	if len(kinds) == 1 && strings.EqualFold(kinds[0], "Playlist") {
		h.handleListPlaylists(w, r)
		return
	}
	// Collections virtual folder or BoxSet listing
	if (len(kinds) == 1 && strings.EqualFold(kinds[0], "BoxSet")) || store.NormalizeID(parentID) == store.DeterministicID("virtual:collections") {
		h.handleListCollections(w, r)
		return
	}
	// If parentId is a specific BoxSet collection, return its grouped items!
	if parentID != "" {
		if _, err := h.store.GetCollection(parentID); err == nil {
			h.handleCollectionItems(w, r, parentID)
			return
		}
	}

	if idsRaw := queryAny(q, "ids", "Ids"); idsRaw != "" {
		ids := splitCSV(idsRaw)
		dtos := make([]BaseItemDto, 0, len(ids))
		for _, id := range ids {
			if it, err := h.store.GetItem(id, u.ID, true); err == nil && h.canAccessItem(u, it) {
				dtos = append(dtos, toBaseItemDtoForUser(it, h.serverID, true, u, nil))
			}
		}
		writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: len(dtos), StartIndex: 0})
		return
	}

	person := queryAny(q, "person", "Person")
	if person == "" {
		if pid := queryAny(q, "personIds", "PersonIds"); pid != "" {
			person = h.store.FindPersonByID(strings.Split(pid, ",")[0])
		}
	}
	startIndex := queryInt(q, 0, "startIndex", "StartIndex")
	genres := splitMulti(queryAny(q, "genres", "Genres"))
	if gids := splitMulti(queryAny(q, "genreIds", "GenreIds")); len(gids) > 0 {
		var resolved []string
		for _, gid := range gids {
			if name := h.store.FindGenreByID(gid); name != "" {
				resolved = append(resolved, name)
			}
		}
		// An unresolvable genreIds filter must never degrade to the whole library:
		// native clients tap a genre card and expect only that genre back.
		if len(resolved) == 0 && len(genres) == 0 {
			writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: startIndex})
			return
		}
		genres = append(genres, resolved...)
	}
	studios := splitMulti(queryAny(q, "studios", "Studios"))
	if sids := splitMulti(queryAny(q, "studioIds", "StudioIds")); len(sids) > 0 {
		var resolved []string
		for _, sid := range sids {
			if name := h.store.FindStudioByID(sid); name != "" {
				resolved = append(resolved, name)
			}
		}
		if len(resolved) == 0 && len(studios) == 0 {
			writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: startIndex})
			return
		}
		studios = append(studios, resolved...)
	}

	var years []int
	for _, ys := range splitCSV(queryAny(q, "years", "Years")) {
		if y, err := strconv.Atoi(ys); err == nil && y > 1800 {
			years = append(years, y)
		}
	}
	var minRating float64
	if mr := queryAny(q, "minCommunityRating", "MinCommunityRating"); mr != "" {
		if v, err := strconv.ParseFloat(mr, 64); err == nil {
			minRating = v
		}
	}

	f := store.ItemFilter{
		UserID:            u.ID,
		ParentID:          parentID,
		IncludeKinds:      kinds,
		ExcludeKinds:      splitMulti(queryAny(q, "excludeItemTypes", "ExcludeItemTypes")),
		ExcludeIDs:        splitMulti(queryAny(q, "excludeItemIds", "ExcludeItemIds")),
		Recursive:         strings.EqualFold(queryAny(q, "recursive", "Recursive"), "true"),
		SearchTerm:        queryAny(q, "searchTerm", "SearchTerm"),
		Genres:            genres,
		Tags:              splitMulti(queryAny(q, "tags", "Tags")),
		Person:            person,
		Studios:           studios,
		NameStartsWith:    queryAny(q, "nameStartsWith", "NameStartsWith", "nameStartsWithOrGreater"),
		NameLessThan:      queryAny(q, "nameLessThan", "NameLessThan"),
		Years:             years,
		MinRating:         minRating,
		OfficialRatings:   splitMulti(queryAny(q, "officialRatings", "OfficialRatings")),
		AllowedLibraryIDs: u.EffectiveLibraryIDs(),
		MaxParentalRating: u.MaxParentalRating,
		SortBy:            queryAny(q, "sortBy", "SortBy"),
		SortOrder:         queryAny(q, "sortOrder", "SortOrder"),
		StartIndex:        startIndex,
		Limit:             queryInt(q, 100, "limit", "Limit"),
		SkipTotalCount:    strings.EqualFold(queryAny(q, "enableTotalRecordCount", "EnableTotalRecordCount"), "false"),
		IncludeSeriesInfo: true,
	}
	// Official 10.10.7 probe: isFavorite, is4K, isHd, hasSubtitles and isPlayed
	// are nullable tri-state filters parsed with the same strict helper as the
	// has* group below. Absent=nil, true/false=pointer, garbage=400 with the
	// field-specific ProblemDetails shape.
	isFavorite, ok := p17BoolParamP17(w, q, "isFavorite")
	if !ok {
		return
	}
	f.IsFavorite = isFavorite
	is4K, ok := p17BoolParamP17(w, q, "is4K")
	if !ok {
		return
	}
	f.Is4K = is4K
	isHD, ok := p17BoolParamP17(w, q, "isHd")
	if !ok {
		return
	}
	f.IsHD = isHD
	hasSubtitles, ok := p17BoolParamP17(w, q, "hasSubtitles")
	if !ok {
		return
	}
	f.HasSubtitles = hasSubtitles
	// Official 10.10.7 probe: all five has* params are nullable tri-state
	// filters. Absent=nil (no filtering), true=attribute present, false=attribute
	// absent. Invalid values return 400 ProblemDetails with the field-specific
	// errors.<camelCaseParam>.0 shape.
	hasOverview, ok := p17BoolParamP17(w, q, "hasOverview")
	if !ok {
		return
	}
	f.HasOverview = hasOverview
	hasOfficialRating, ok := p17BoolParamP17(w, q, "hasOfficialRating")
	if !ok {
		return
	}
	f.HasOfficialRating = hasOfficialRating
	hasImdbID, ok := p17BoolParamP17(w, q, "hasImdbId")
	if !ok {
		return
	}
	f.HasImdbID = hasImdbID
	hasTmdbID, ok := p17BoolParamP17(w, q, "hasTmdbId")
	if !ok {
		return
	}
	f.HasTmdbID = hasTmdbID
	hasTvdbID, ok := p17BoolParamP17(w, q, "hasTvdbId")
	if !ok {
		return
	}
	f.HasTvdbID = hasTvdbID
	// Official 10.10.7 probe Q2/Q4: hasParentalRating is a nullable tri-state
	// filter with dual semantics — standalone it matches INHERITED presence
	// (parental_level > 0, which includes children inheriting a series rating),
	// while any post-filter activator param present in the query switches it to
	// DIRECT presence (own official_rating only). Garbage returns 400 with the
	// same field-specific ProblemDetails shape as the other has* params.
	hasParentalRating, ok := p17BoolParamP17(w, q, "hasParentalRating")
	if !ok {
		return
	}
	f.HasParentalRating = hasParentalRating
	f.PostFilterActive = p17PostFilterActivatorP17(q, kinds)
	isPlayed, ok := p17BoolParamP17(w, q, "isPlayed")
	if !ok {
		return
	}
	f.IsPlayed = isPlayed
	for _, flt := range splitCSV(queryAny(q, "filters", "Filters")) {
		t := true
		switch strings.ToLower(flt) {
		case "isfavorite":
			f.IsFavorite = &t
		case "isplayed":
			f.IsPlayed = &t
		case "isunplayed":
			// Official played semantics: filters=IsUnplayed shares the same
			// aggregate/own-row logic as isPlayed=false rather than the
			// legacy IsUnplayed field (which parity.go Suggestions still uses).
			fals := false
			f.IsPlayed = &fals
		case "isresumable":
			f.IsResumable = &t
		}
	}
	fields := strings.ToLower(queryAny(q, "fields", "Fields"))
	if strings.Contains(fields, "mediasources") || strings.Contains(fields, "mediastreams") {
		f.IncludeStreams = true
	}

	items, total, err := h.store.QueryItems(f)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos := make([]BaseItemDto, 0, len(items))
	for _, it := range items {
		dtos = append(dtos, toBaseItemDtoForUser(it, h.serverID, f.IncludeStreams, u, nil))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: total, StartIndex: f.StartIndex})
}

// canAccessItem is the one access rule every item-scoped handler applies: the
// item's library must be enabled for the user, and its parental level must be
// inside the user's cap. A Season or Episode with no rating of its own inherits
// its Series' rating, which is how a capped user is kept out of a mature show's
// individual episodes.
func (h *Handler) canAccessItem(u *store.User, it *store.Item) bool {
	if u == nil || it == nil {
		return false
	}
	if !u.CanAccessLibrary(it.LibraryID) {
		return false
	}
	if u.MaxParentalRating <= 0 {
		return true
	}
	lvl := store.RatingLevel(it.OfficialRating)
	if lvl == 0 && it.SeriesID != "" && (it.Kind == "Episode" || it.Kind == "Season") {
		if ser, err := h.store.GetItem(it.SeriesID, "", false); err == nil && ser != nil {
			lvl = store.RatingLevel(ser.OfficialRating)
		}
	}
	return lvl == 0 || lvl <= u.MaxParentalRating
}

func (h *Handler) handleGetItem(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	if lib, err := h.store.GetLibrary(itemID); err == nil {
		if !u.CanAccessLibrary(lib.ID) {
			writeWireException(w, wireExceptionSecurity)
			return
		}
		writeJSON(w, http.StatusOK, toLibraryDto(*lib, h.serverID))
		return
	}
	if col, err := h.store.GetCollection(itemID); err == nil {
		writeJSON(w, http.StatusOK, toCollectionDto(*col, h.serverID))
		return
	}
	if pl, err := h.store.GetPlaylist(itemID); err == nil && pl.VisibleTo(u.ID) {
		writeJSON(w, http.StatusOK, toPlaylistDto(*pl, h.serverID))
		return
	}
	it, err := h.store.GetItem(itemID, u.ID, true)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	var sp *store.SeriesPref
	if it.SeriesID != "" {
		sp, _ = h.store.GetSeriesPref(u.ID, it.SeriesID)
	}
	dto := toBaseItemDtoForUser(it, h.serverID, true, u, sp)
	// Trickplay is advertised only on single-item detail: bulk list queries must
	// never pay for a storage listing.
	dto.Trickplay = h.trickplayInfo(r.Context(), it)
	writeJSON(w, http.StatusOK, dto)
}

func (h *Handler) handleShowSeasons(w http.ResponseWriter, r *http.Request, seriesID string) {
	u := currentUser(r)
	if ser, err := h.store.GetItem(seriesID, u.ID, false); err == nil && !h.canAccessItem(u, ser) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	items, total, err := h.store.QueryItems(store.ItemFilter{
		UserID:            u.ID,
		SeriesID:          seriesID,
		IncludeKinds:      []string{"Season"},
		SortBy:            "IndexNumber",
		SortOrder:         "Ascending",
		Limit:             200,
		IncludeSeriesInfo: true,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}})
		return
	}
	dtos := make([]BaseItemDto, 0, len(items))
	for _, it := range items {
		dtos = append(dtos, toBaseItemDto(it, h.serverID, false))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: total, StartIndex: 0})
}

func (h *Handler) handleShowEpisodes(w http.ResponseWriter, r *http.Request, seriesID string) {
	u := currentUser(r)
	if ser, err := h.store.GetItem(seriesID, u.ID, false); err == nil && !h.canAccessItem(u, ser) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	q := r.URL.Query()
	f := store.ItemFilter{
		UserID:            u.ID,
		SeriesID:          seriesID,
		SeasonID:          queryAny(q, "seasonId", "SeasonId"),
		IncludeKinds:      []string{"Episode"},
		SortBy:            "IndexNumber",
		SortOrder:         "Ascending",
		StartIndex:        queryInt(q, 0, "startIndex", "StartIndex"),
		Limit:             queryInt(q, 500, "limit", "Limit"),
		IncludeStreams:    true,
		IncludeSeriesInfo: true,
	}
	items, total, err := h.store.QueryItems(f)
	if err != nil {
		writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}})
		return
	}

	if seasonStr := queryAny(q, "season", "Season"); seasonStr != "" {
		if sNum, err := strconv.Atoi(seasonStr); err == nil {
			var filtered []*store.Item
			for _, it := range items {
				if it.SeasonNum == sNum {
					filtered = append(filtered, it)
				}
			}
			items = filtered
			total = len(items)
		}
	}
	// Support ?adjacentTo=<episodeId> prev/current/next strip used by Jellyfin/Kodi/Infuse!
	if adjID := store.NormalizeID(queryAny(q, "adjacentTo", "AdjacentTo")); adjID != "" {
		for idx, it := range items {
			if it.ID == adjID {
				start := idx - 1
				if start < 0 {
					start = 0
				}
				end := idx + 2
				if end > len(items) {
					end = len(items)
				}
				items = items[start:end]
				total = len(items)
				break
			}
		}
	}

	sp, _ := h.store.GetSeriesPref(u.ID, seriesID)
	dtos := make([]BaseItemDto, 0, len(items))
	for _, it := range items {
		dtos = append(dtos, toBaseItemDtoForUser(it, h.serverID, true, u, sp))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: total, StartIndex: f.StartIndex})
}

// --- Playback Progress, Track Memory, Active Sessions, Watch History, and AniList Scrobble ---

func (h *Handler) handlePlayedToggle(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	target, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// user_data is per item, but the item still belongs to a library and rating
	// the caller may not touch: writing it would leak the title back through
	// /Users/{id}/Items/Resume and the played filters.
	if !h.canAccessItem(u, target) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	played := r.Method == http.MethodPost
	ud, err := h.store.SetPlayed(u.ID, itemID, played)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if played {
		if target.Kind == "Episode" || target.Kind == "Movie" {
			_ = h.store.RecordWatchHistory(u.ID, target.ID, target.Name, target.SeriesName, target.RuntimeTicks/10_000_000, true)
		}
		h.maybeScrobbleAniList(u, target)
	}
	it := &store.Item{ID: store.NormalizeID(itemID), UserData: ud}
	h.pushUserDataChanged(u.ID, ud, it.ID, it.Kind)
	writeJSON(w, http.StatusOK, toUserDataDto(it))
}

func (h *Handler) maybeScrobbleAniList(u *store.User, it *store.Item) {
	if h.fetcher == nil || u == nil || strings.TrimSpace(u.AniListToken) == "" {
		return
	}
	if it == nil || it.Kind != "Episode" || it.SeriesID == "" || it.EpisodeNum <= 0 {
		return
	}
	ser, err := h.store.GetItem(it.SeriesID, "", false)
	if err != nil {
		return
	}
	aniID := ser.ProviderIDs["AniList"]
	if aniID == "" {
		return
	}
	tok := u.AniListToken
	epNum := it.EpisodeNum
	username := u.Username
	h.runBackground(10*time.Second, func(ctx context.Context) {
		if err := h.fetcher.ScrobbleAniList(ctx, tok, aniID, epNum); err != nil {
			log.Printf("[scrobble] user=%s anilist=%s ep=%d err=%v", username, aniID, epNum, err)
		}
	})
}

func (h *Handler) handleFavoriteToggle(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	target, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// Favoriting returns the title in every favorites list and in the item's own
	// UserData, so the caller must be allowed to see it first.
	if !h.canAccessItem(u, target) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	fav := r.Method == http.MethodPost
	ud, err := h.store.SetFavorite(u.ID, itemID, fav)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	it := &store.Item{ID: store.NormalizeID(itemID), UserData: ud}
	h.pushUserDataChanged(u.ID, ud, it.ID, it.Kind)
	writeJSON(w, http.StatusOK, toUserDataDto(it))
}

// --- Genres, People, Studios, Search, Similar & Recommendations ---

// resolveBrowseTargetUser resolves the effective user for the browse endpoints
// (Genres, Persons, Studios, Search/Hints). Self by default; a non-admin
// cross-user target is 403 (existing behavior); an admin may target another
// user. An unknown target follows the repository's user-not-found convention
// from handleGetUser: Guid.Empty -> 400 argument error, otherwise 404 "User not
// found". The returned user's EnabledLibraries and MaxParentalRating are the
// ACL scope every facet/person/item query in this slice must honor.
func (h *Handler) resolveBrowseTargetUser(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	u := currentUser(r)
	targetUID := queryAny(r.URL.Query(), "userId", "UserId")
	if targetUID == "" || store.NormalizeID(targetUID) == store.NormalizeID(u.ID) {
		return u, true
	}
	if !u.IsAdmin {
		writeJSON(w, http.StatusForbidden, "Cannot access another user's data")
		return nil, false
	}
	target, err := h.store.GetUserByID(targetUID)
	if err != nil {
		if store.NormalizeID(targetUID) == "00000000000000000000000000000000" {
			writeWireException(w, wireExceptionArgument)
			return nil, false
		}
		writeJSON(w, http.StatusNotFound, "User not found")
		return nil, false
	}
	return target, true
}

func (h *Handler) handleGenres(w http.ResponseWriter, r *http.Request) {
	targetUser, ok := h.resolveBrowseTargetUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()

	parentID := queryAny(q, "parentId", "ParentId")
	filter := store.GenreFilter{
		SearchTerm:              queryAny(q, "searchTerm", "SearchTerm"),
		NameStartsWith:          queryAny(q, "nameStartsWith", "NameStartsWith"),
		NameStartsWithOrGreater: queryAny(q, "nameStartsWithOrGreater", "NameStartsWithOrGreater"),
		NameLessThan:            queryAny(q, "nameLessThan", "NameLessThan"),
		SortBy:                  queryAny(q, "sortBy", "SortBy"),
		SortOrder:               queryAny(q, "sortOrder", "SortOrder"),
		StartIndex:              queryInt(q, 0, "startIndex", "StartIndex"),
		Limit:                   queryInt(q, 0, "limit", "Limit"),
		AllowedLibraryIDs:       targetUser.EffectiveLibraryIDs(),
		MaxParentalRating:       targetUser.MaxParentalRating,
	}
	enableTotal := strings.EqualFold(queryAny(q, "enableTotalRecordCount", "EnableTotalRecordCount"), "true")

	genres, total, err := h.store.ListGenresPaged(parentID, filter, enableTotal)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, "Failed to list genres")
		return
	}
	if !enableTotal {
		total = len(genres)
	}

	dtos := make([]BaseItemDto, 0, len(genres))
	for _, g := range genres {
		gid := store.DeterministicID("genre:" + strings.ToLower(g))
		dtos = append(dtos, BaseItemDto{
			Name:              g,
			ServerId:          h.serverID,
			Id:                gid,
			SortName:          strings.ToLower(g),
			Type:              "Genre",
			LocationType:      "Virtual",
			Genres:            []string{},
			ProviderIds:       map[string]string{},
			ImageTags:         map[string]string{},
			BackdropImageTags: []string{},
			UserData:          UserItemDataDto{Key: gid, ItemId: gid},
		})
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: total, StartIndex: filter.StartIndex})
}

func (h *Handler) handlePersons(w http.ResponseWriter, r *http.Request) {
	targetUser, ok := h.resolveBrowseTargetUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()

	filter := store.PersonFilter{
		SearchTerm:         queryAny(q, "searchTerm", "SearchTerm"),
		PersonTypes:        splitMulti(queryAny(q, "personTypes", "PersonTypes")),
		ExcludePersonTypes: splitMulti(queryAny(q, "excludePersonTypes", "ExcludePersonTypes")),
		AppearsInItemID:    queryAny(q, "appearsInItemId", "AppearsInItemId"),
		SortBy:             queryAny(q, "sortBy", "SortBy"),
		SortOrder:          queryAny(q, "sortOrder", "SortOrder"),
		StartIndex:         queryInt(q, 0, "startIndex", "StartIndex"),
		Limit:              queryInt(q, 50, "limit", "Limit"),
		AllowedLibraryIDs:  targetUser.EffectiveLibraryIDs(),
		MaxParentalRating:  targetUser.MaxParentalRating,
	}

	people, total, err := h.store.ListPeoplePaged(filter, true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, "Failed to list persons")
		return
	}

	dtos := make([]BaseItemDto, 0, len(people))
	for _, p := range people {
		pid := store.DeterministicID("person:" + strings.ToLower(p.Name))
		dtos = append(dtos, BaseItemDto{
			Name:              p.Name,
			ServerId:          h.serverID,
			Id:                pid,
			SortName:          strings.ToLower(p.Name),
			Type:              "Person",
			LocationType:      "Virtual",
			Genres:            []string{},
			ProviderIds:       map[string]string{},
			ImageTags:         map[string]string{},
			BackdropImageTags: []string{},
			UserData:          UserItemDataDto{Key: pid, ItemId: pid},
		})
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: total, StartIndex: filter.StartIndex})
}

func (h *Handler) handleGetPerson(w http.ResponseWriter, r *http.Request, nameOrID string) {
	name := pathUnescape(nameOrID)
	if isHexUUID(name) {
		if resolved := h.store.FindPersonByID(name); resolved != "" {
			name = resolved
		}
	}
	pid := store.DeterministicID("person:" + strings.ToLower(name))
	writeJSON(w, http.StatusOK, BaseItemDto{
		Name:              name,
		ServerId:          h.serverID,
		Id:                pid,
		SortName:          strings.ToLower(name),
		Type:              "Person",
		LocationType:      "Virtual",
		Genres:            []string{},
		ProviderIds:       map[string]string{},
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		UserData:          UserItemDataDto{Key: pid, ItemId: pid},
	})
}

func (h *Handler) handleStudios(w http.ResponseWriter, r *http.Request) {
	targetUser, ok := h.resolveBrowseTargetUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()

	parentID := queryAny(q, "parentId", "ParentId")
	filter := store.StudioFilter{
		SearchTerm:              queryAny(q, "searchTerm", "SearchTerm"),
		NameStartsWith:          queryAny(q, "nameStartsWith", "NameStartsWith"),
		NameStartsWithOrGreater: queryAny(q, "nameStartsWithOrGreater", "NameStartsWithOrGreater"),
		NameLessThan:            queryAny(q, "nameLessThan", "NameLessThan"),
		SortBy:                  queryAny(q, "sortBy", "SortBy"),
		SortOrder:               queryAny(q, "sortOrder", "SortOrder"),
		StartIndex:              queryInt(q, 0, "startIndex", "StartIndex"),
		Limit:                   queryInt(q, 0, "limit", "Limit"),
		AllowedLibraryIDs:       targetUser.EffectiveLibraryIDs(),
		MaxParentalRating:       targetUser.MaxParentalRating,
	}
	enableTotal := strings.EqualFold(queryAny(q, "enableTotalRecordCount", "EnableTotalRecordCount"), "true")

	studios, total, err := h.store.ListStudiosPaged(parentID, filter, enableTotal)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, "Failed to list studios")
		return
	}
	if !enableTotal {
		total = len(studios)
	}

	dtos := make([]BaseItemDto, 0, len(studios))
	for _, st := range studios {
		sid := store.DeterministicID("studio:" + strings.ToLower(st))
		dtos = append(dtos, BaseItemDto{
			Name:              st,
			ServerId:          h.serverID,
			Id:                sid,
			SortName:          strings.ToLower(st),
			Type:              "Studio",
			LocationType:      "Virtual",
			Genres:            []string{},
			ProviderIds:       map[string]string{},
			ImageTags:         map[string]string{},
			BackdropImageTags: []string{},
			UserData:          UserItemDataDto{Key: sid, ItemId: sid},
		})
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: total, StartIndex: filter.StartIndex})
}

func (h *Handler) handleSearchHints(w http.ResponseWriter, r *http.Request) {
	targetUser, ok := h.resolveBrowseTargetUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()

	effectiveUID := targetUser.ID

	term := queryAny(q, "searchTerm", "SearchTerm")
	startIndex := queryInt(q, 0, "startIndex", "StartIndex")
	limit := queryInt(q, 24, "limit", "Limit")

	kinds := splitCSV(queryAny(q, "includeItemTypes", "IncludeItemTypes"))
	excludeKinds := splitCSV(queryAny(q, "excludeItemTypes", "ExcludeItemTypes"))
	if len(kinds) == 0 && len(excludeKinds) == 0 {
		kinds = []string{"Series", "Movie", "Episode"}
	}

	parentID := queryAny(q, "parentId", "ParentId")

	// isMovie / isSeries shortcuts
	if strings.EqualFold(queryAny(q, "isMovie", "IsMovie"), "true") {
		kinds = []string{"Movie"}
	}
	if strings.EqualFold(queryAny(q, "isSeries", "IsSeries"), "true") {
		kinds = []string{"Series"}
	}

	// mediaTypes filter is parsed but not yet applied to QueryItems
	// (requires ItemFilter.MediaTypes field which is a later wave)
	_ = splitMulti(queryAny(q, "mediaTypes", "MediaTypes"))

	items, total, err := h.store.QueryItems(store.ItemFilter{
		UserID:            effectiveUID,
		ParentID:          parentID,
		SearchTerm:        term,
		IncludeKinds:      kinds,
		ExcludeKinds:      excludeKinds,
		AllowedLibraryIDs: targetUser.EffectiveLibraryIDs(),
		MaxParentalRating: targetUser.MaxParentalRating,
		StartIndex:        startIndex,
		Limit:             limit,
		IncludeSeriesInfo: true,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, "Search failed")
		return
	}

	// Note: includePeople/includeMedia/includeGenres/includeStudios/includeArtists
	// are SearchHint DTO field expansion concerns for a later shared-DTO wave.
	// The current SearchHint struct does not support these fields yet.

	hints := make([]SearchHint, 0, len(items))
	for _, it := range items {
		sh := SearchHint{
			ItemId:          it.ID,
			Id:              it.ID,
			Name:            it.Name,
			PrimaryImageTag: it.PrimaryImageTag,
			Type:            it.Kind,
			Series:          it.SeriesName,
			SeriesId:        it.SeriesID,
		}
		if sh.PrimaryImageTag == "" {
			sh.PrimaryImageTag = it.SeriesPrimaryTag
		}
		if it.Year > 0 {
			y := it.Year
			sh.ProductionYear = &y
		}
		if it.RuntimeTicks > 0 {
			rt := it.RuntimeTicks
			sh.RunTimeTicks = &rt
		}
		if it.Kind == "Episode" {
			sn, en := it.SeasonNum, it.EpisodeNum
			sh.ParentIndexNumber = &sn
			sh.IndexNumber = &en
			sh.MediaType = "Video"
		} else if it.Kind == "Movie" {
			sh.MediaType = "Video"
		}
		hints = append(hints, sh)
	}
	writeJSON(w, http.StatusOK, SearchHintResult{SearchHints: hints, TotalRecordCount: total})
}

func (h *Handler) handleSimilar(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	limit := queryInt(r.URL.Query(), 10, "limit", "Limit")
	it, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeJSON(w, http.StatusOK, QueryResult{Items: []BaseItemDto{}})
		return
	}
	// The baseline item is a path parameter: without this check a capped profile
	// could use a mature title as a genre/studio seed and read its name back.
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	cands, _ := h.store.SimilarItems(u.ID, it, u.EnabledLibraries, limit, u.MaxParentalRating)
	dtos := make([]BaseItemDto, 0, len(cands))
	for _, c := range cands {
		dtos = append(dtos, toBaseItemDto(c, h.serverID, false))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: len(dtos), StartIndex: 0})
}

func (h *Handler) handleMovieRecommendations(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	played, _, _ := h.store.QueryItems(store.ItemFilter{
		UserID:            u.ID,
		IncludeKinds:      []string{"Movie", "Series"},
		AllowedLibraryIDs: u.EffectiveLibraryIDs(),
		MaxParentalRating: u.MaxParentalRating,
		SortBy:            "DatePlayed",
		SortOrder:         "Descending",
		Limit:             1,
	})
	if len(played) == 0 {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	base := played[0]
	sim, _ := h.store.SimilarItems(u.ID, base, u.EnabledLibraries, 8, u.MaxParentalRating)
	if len(sim) == 0 {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	dtos := make([]BaseItemDto, 0, len(sim))
	for _, s := range sim {
		dtos = append(dtos, toBaseItemDto(s, h.serverID, false))
	}
	writeJSON(w, http.StatusOK, []map[string]any{
		{
			"Items":              dtos,
			"RecommendationType": "SimilarToRecentlyPlayed",
			"BaselineItemName":   base.Name,
			"CategoryId":         base.ID,
		},
	})
}

// --- Lazy On-Demand Image Serving ---

func (h *Handler) handleItemImage(w http.ResponseWriter, r *http.Request, itemID, imgType string) {
	if h.fetcher == nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	itemID = store.NormalizeID(itemID)
	kind := canonicalImageKind(imgType)
	filePath := h.fetcher.ImageFilePath(itemID, kind)

	if filePath == "" {
		if it, err := h.store.GetItem(itemID, "", false); err == nil {
			// Lazy on-demand Episode still & Season poster caching: download ONLY the first time viewed!
			if (kind == "Primary" || kind == "Thumb") && it.ThumbURL != "" {
				ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
				tag, bh, width, height, cerr := h.fetcher.CacheImage(ctx, it.ID, "Primary", it.ThumbURL)
				cancel()
				if cerr == nil && tag != "" {
					_ = h.store.UpdateItemPrimaryTag(it.ID, tag, bh, width, height)
					filePath = h.fetcher.ImageFilePath(it.ID, "Primary")
				}
			}
			// Fallback to Series art for Episodes/Seasons without dedicated stills
			if filePath == "" && it.SeriesID != "" {
				filePath = h.fetcher.ImageFilePath(it.SeriesID, kind)
				if filePath == "" && (kind == "Backdrop" || kind == "Thumb") {
					filePath = h.fetcher.ImageFilePath(it.SeriesID, "Primary")
				}
			}
			if filePath == "" && (kind == "Backdrop" || kind == "Thumb") {
				filePath = h.fetcher.ImageFilePath(itemID, "Primary")
			}
		} else if col, err := h.store.GetCollection(itemID); err == nil {
			// Fallback: serve first item's poster as Collection cover if collection has no custom cover!
			if items, err := h.store.GetCollectionItems(col.ID, ""); err == nil && len(items) > 0 {
				filePath = h.fetcher.ImageFilePath(items[0].ID, "Primary")
			}
		} else if kind == "Primary" {
			// Lazy on-demand cast/voice-actor headshot caching: downloaded once on first view!
			if imgURL := h.store.GetPersonImageURL(itemID); imgURL != "" {
				ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
				tag, _, _, _, cerr := h.fetcher.CacheImage(ctx, itemID, "Primary", imgURL)
				cancel()
				if cerr == nil && tag != "" {
					filePath = h.fetcher.ImageFilePath(itemID, "Primary")
				}
			}
		}
	}
	if filePath == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	f, err := os.Open(filePath)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	ct := "image/jpeg"
	if strings.HasSuffix(strings.ToLower(filePath), ".png") {
		ct = "image/png"
	}
	// Strong validator: ServeContent turns If-None-Match into 304 and serves HEAD
	// with the same headers and an empty body.
	w.Header().Set("ETag", fmt.Sprintf("\"%x-%x\"", fi.Size(), fi.ModTime().UnixNano()))
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, kind+strings.ToLower(filePath[len(filePath)-4:]), fi.ModTime(), f)
}

func canonicalImageKind(t string) string {
	switch strings.ToLower(t) {
	case "backdrop", "art", "banner":
		return "Backdrop"
	case "thumb":
		return "Thumb"
	case "logo":
		return "Logo"
	default:
		return "Primary"
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// splitMulti accepts the multi-value shapes Jellyfin clients send: comma
// separated (native apps) and pipe separated (Jellyfin Web).
func splitMulti(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '|' })
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func queryAny(q map[string][]string, keys ...string) string {
	for _, k := range keys {
		if vs, ok := q[k]; ok && len(vs) > 0 && vs[0] != "" {
			return vs[0]
		}
	}
	for _, want := range keys {
		lw := strings.ToLower(want)
		for k, vs := range q {
			if strings.ToLower(k) == lw && len(vs) > 0 && vs[0] != "" {
				return vs[0]
			}
		}
	}
	return ""
}

func queryInt(q map[string][]string, def int, keys ...string) int {
	v := queryAny(q, keys...)
	if v == "" {
		return def
	}
	if n, err := strconv.Atoi(v); err == nil {
		return n
	}
	return def
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
