package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/andreisugu/tektifin/internal/jellyfin"
)

// setupBodyLimit caps the first-run admin creation payload at 8 KiB.
const setupBodyLimit = 8 * 1024

// setupMu serializes first-run admin creation across all Handler instances so
// two concurrent POST /api/setup/admin requests cannot both observe an empty
// user table and create two administrators. The critical section is short: one
// ListUsers plus at most one CreateUser.
var setupMu sync.Mutex

// HandleSetupStatus serves GET /api/setup/status with {"needs_setup": true}
// while the user table is empty. It is intentionally unauthenticated — the
// login page polls it to decide whether to show the first-run card — and
// reveals nothing beyond that single boolean.
func (h *Handler) HandleSetupStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	users, err := h.store.ListUsers()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"needs_setup": len(users) == 0})
}

// setupAdminRequest is the POST /api/setup/admin payload. ServerName is
// optional; when present it renames the instance in memory for the current
// process (persisting it to config.yml is wired with the config integration).
type setupAdminRequest struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	ServerName string `json:"server_name"`
}

// HandleSetupAdmin serves POST /api/setup/admin: it creates the very first
// admin account on a fresh install. Once any user exists it refuses with
// 403 {"error": "setup already completed"}, so the endpoint closes itself
// after first use. When admin_allowed_cidrs is configured the same CIDR
// allowlist that guards /admin is enforced here too.
func (h *Handler) HandleSetupAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")

	// Reuse the admin CIDR allowlist check from ServeHTTP.
	if len(h.adminAllowedNets) > 0 {
		clientIP := jellyfin.ClientIPForRequest(r, h.trustedProxies)
		if !jellyfin.IPInNets(clientIP, h.adminAllowedNets) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "admin access restricted"})
			return
		}
	}

	setupMu.Lock()
	defer setupMu.Unlock()

	users, err := h.store.ListUsers()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal error"})
		return
	}
	if len(users) > 0 {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "setup already completed"})
		return
	}

	var req setupAdminRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, setupBodyLimit))
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json body"})
		return
	}

	username := strings.TrimSpace(req.Username)
	if err := validateSetupUsername(username); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if n := utf8.RuneCountInString(req.Password); n < 8 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "password must be at least 8 characters"})
		return
	}
	// bcrypt refuses passwords longer than 72 bytes; reject it here with a
	// clear message instead of surfacing the hash error.
	if len(req.Password) > 72 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "password must be at most 72 bytes"})
		return
	}

	serverName := strings.TrimSpace(req.ServerName)
	if serverName != "" {
		if err := validateSetupServerName(serverName); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
	}

	// Same creation path as `tekt user add -admin`: bcrypt hashing and the
	// store defaults happen inside CreateUser.
	u, err := h.store.CreateUser(username, req.Password, true, "auto")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if serverName != "" {
		// ServerName is read lock-free elsewhere in the codebase (e.g.
		// /System/Info), so this in-memory rename matches existing practice;
		// config.yml persistence is added by the config integration slice.
		h.cfg.ServerName = serverName
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":       true,
		"user_id":  u.ID,
		"username": u.Username,
	})
}

// validateSetupUsername enforces 1..64 printable characters with no whitespace
// or control characters, so a username can never smuggle header or log noise.
func validateSetupUsername(username string) error {
	if username == "" {
		return errors.New("username is required")
	}
	if utf8.RuneCountInString(username) > 64 {
		return errors.New("username must be at most 64 characters")
	}
	for _, r := range username {
		if unicode.IsSpace(r) || unicode.IsControl(r) || !unicode.IsPrint(r) {
			return errors.New("username must be printable and contain no whitespace")
		}
	}
	return nil
}

// validateSetupServerName checks an optional display name: 1..64 printable
// characters, no control characters. Spaces are allowed, unlike usernames.
func validateSetupServerName(name string) error {
	if utf8.RuneCountInString(name) > 64 {
		return errors.New("server_name must be at most 64 characters")
	}
	for _, r := range name {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return errors.New("server_name must be printable")
		}
	}
	return nil
}
