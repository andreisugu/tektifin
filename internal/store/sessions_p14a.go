package store

import (
	"database/sql"
	"encoding/json"
	"strings"
)

// P1-4 sessions/devices slice. All tables and functions in this file are
// slice-owned: the integrator calls MigrateSessionsP14a during startup and
// wires the handler routes. Nothing here edits store.go, users.go, or items.go.

const (
	// maxSessionCapabilitiesBytes bounds one stored capability payload (4 KiB).
	maxSessionCapabilitiesBytes = 4 * 1024
	// maxDeviceOptionsBytes bounds one stored device-options payload (16 KiB).
	maxDeviceOptionsBytes = 16 * 1024
	// maxDeviceOptionRows caps retained device-options rows (1024 devices).
	// Older rows are pruned first when the cap is exceeded.
	maxDeviceOptionRows = 1024
	// maxSessionViewingBytes bounds one viewing item id (a 32-char normalized GUID).
	maxSessionViewingBytes = 64
)

// SessionCapabilities mirrors the client-reported ClientCapabilitiesDto.
// Stored as JSON per session token; never advertised beyond what the client sent.
type SessionCapabilities struct {
	PlayableMediaTypes           []string `json:"PlayableMediaTypes"`
	SupportedCommands            []string `json:"SupportedCommands"`
	SupportsMediaControl         bool     `json:"SupportsMediaControl"`
	SupportsPersistentIdentifier bool     `json:"SupportsPersistentIdentifier"`
	IconUrl                      string   `json:"IconUrl,omitempty"`
}

// DeviceOptions mirrors DeviceOptionsDto for one device.
type DeviceOptions struct {
	DeviceID   string `json:"DeviceId"`
	CustomName string `json:"CustomName,omitempty"`
}

// SessionViewing records which item a session is currently viewing (NowViewingItem).
type SessionViewing struct {
	SessionToken string `json:"session_token"`
	ItemID       string `json:"item_id"`
}

// DeviceInfo aggregates one device across its sessions for DeviceInfoDto.
type DeviceInfo struct {
	DeviceID         string
	Name             string
	AppName          string
	AppVersion       string
	LastUserID       string
	LastUserName     string
	DateLastActivity int64
	CustomName       string
	Capabilities     *SessionCapabilities
}

// MigrateSessionsP14a creates the slice-owned tables. Idempotent: safe to call
// on every startup; the integrator wires this into Store.Open or startup.
//
// session_capabilities_p14a and session_viewing_p14a reference sessions(token)
// with ON DELETE CASCADE so rows are removed automatically when their session
// is deleted. Existing databases created before this constraint are repaired by
// the orphan cleanup below; the shared DeleteSession/PruneStaleSessions in
// users.go must also delete these rows explicitly for databases where the
// foreign key was not applied.
func (s *Store) MigrateSessionsP14a() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS session_capabilities_p14a (
	session_token TEXT PRIMARY KEY REFERENCES sessions(token) ON DELETE CASCADE,
	capabilities_json TEXT NOT NULL DEFAULT '{}',
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_session_caps_p14a_updated ON session_capabilities_p14a(updated_at DESC);

CREATE TABLE IF NOT EXISTS device_options_p14a (
	device_id TEXT PRIMARY KEY,
	custom_name TEXT NOT NULL DEFAULT '',
	options_json TEXT NOT NULL DEFAULT '{}',
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_device_options_p14a_updated ON device_options_p14a(updated_at DESC);

CREATE TABLE IF NOT EXISTS session_viewing_p14a (
	session_token TEXT PRIMARY KEY REFERENCES sessions(token) ON DELETE CASCADE,
	item_id TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_session_viewing_p14a_updated ON session_viewing_p14a(updated_at DESC);
`)
	if err != nil {
		return err
	}
	// Repair orphaned rows from databases created before the FK constraint existed.
	// This is idempotent: rows that already reference a live session are untouched.
	_, err = s.db.Exec(`
DELETE FROM session_capabilities_p14a
 WHERE session_token NOT IN (SELECT token FROM sessions);
DELETE FROM session_viewing_p14a
 WHERE session_token NOT IN (SELECT token FROM sessions);
`)
	return err
}

// SetSessionCapabilities persists bounded client capabilities for one session.
// The payload is capped at 4 KiB; oversized JSON is rejected rather than stored.
func (s *Store) SetSessionCapabilities(sessionToken string, caps *SessionCapabilities) error {
	if sessionToken == "" || caps == nil {
		return nil
	}
	if caps.PlayableMediaTypes == nil {
		caps.PlayableMediaTypes = []string{}
	}
	if caps.SupportedCommands == nil {
		caps.SupportedCommands = []string{}
	}
	raw, err := json.Marshal(caps)
	if err != nil {
		return err
	}
	if len(raw) > maxSessionCapabilitiesBytes {
		return errPayloadTooLarge
	}
	_, err = s.db.Exec(
		`INSERT INTO session_capabilities_p14a(session_token, capabilities_json, updated_at)
		 VALUES(?, ?, ?)
		 ON CONFLICT(session_token) DO UPDATE SET capabilities_json = excluded.capabilities_json, updated_at = excluded.updated_at`,
		sessionToken, string(raw), nowUnix(),
	)
	return err
}

// GetSessionCapabilities returns the stored capabilities for a session, or nil.
func (s *Store) GetSessionCapabilities(sessionToken string) (*SessionCapabilities, error) {
	if sessionToken == "" {
		return nil, nil
	}
	var raw string
	err := s.reader().QueryRow(
		`SELECT capabilities_json FROM session_capabilities_p14a WHERE session_token = ?`,
		sessionToken,
	).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var caps SessionCapabilities
	if err := json.Unmarshal([]byte(raw), &caps); err != nil {
		return nil, err
	}
	return &caps, nil
}

// DeleteSessionCapabilities removes capabilities when a session ends.
func (s *Store) DeleteSessionCapabilities(sessionToken string) error {
	_, err := s.db.Exec(`DELETE FROM session_capabilities_p14a WHERE session_token = ?`, sessionToken)
	return err
}

// SetDeviceCustomName persists a device's custom name. Authorization (self/admin)
// is enforced by the caller; this function only validates bounds.
func (s *Store) SetDeviceCustomName(deviceID, customName string) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return ErrNotFound
	}
	customName = strings.TrimSpace(customName)
	opts := DeviceOptions{DeviceID: deviceID, CustomName: customName}
	raw, err := json.Marshal(opts)
	if err != nil {
		return err
	}
	if len(raw) > maxDeviceOptionsBytes {
		return errPayloadTooLarge
	}
	_, err = s.db.Exec(
		`INSERT INTO device_options_p14a(device_id, custom_name, options_json, updated_at)
		 VALUES(?, ?, ?, ?)
		 ON CONFLICT(device_id) DO UPDATE SET custom_name = excluded.custom_name, options_json = excluded.options_json, updated_at = excluded.updated_at`,
		deviceID, customName, string(raw), nowUnix(),
	)
	if err != nil {
		return err
	}
	return s.pruneDeviceOptionsIfNeeded()
}

// GetDeviceCustomName returns the custom name for a device, or "".
func (s *Store) GetDeviceCustomName(deviceID string) (string, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return "", nil
	}
	var name string
	err := s.reader().QueryRow(
		`SELECT custom_name FROM device_options_p14a WHERE device_id = ?`,
		deviceID,
	).Scan(&name)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return name, err
}

// GetDeviceOptions returns the full options for a device, or nil if absent.
func (s *Store) GetDeviceOptions(deviceID string) (*DeviceOptions, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return nil, nil
	}
	var raw string
	err := s.reader().QueryRow(
		`SELECT options_json FROM device_options_p14a WHERE device_id = ?`,
		deviceID,
	).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var opts DeviceOptions
	if err := json.Unmarshal([]byte(raw), &opts); err != nil {
		return nil, err
	}
	return &opts, nil
}

// pruneDeviceOptionsIfNeeded drops the oldest rows when the cap is exceeded.
// Runs at most one DELETE per write; the cap keeps the table bounded.
func (s *Store) pruneDeviceOptionsIfNeeded() error {
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM device_options_p14a`).Scan(&count); err != nil {
		return err
	}
	if count <= maxDeviceOptionRows {
		return nil
	}
	excess := count - maxDeviceOptionRows
	_, err := s.db.Exec(`
		DELETE FROM device_options_p14a WHERE device_id IN (
			SELECT device_id FROM device_options_p14a ORDER BY updated_at ASC LIMIT ?
		)`, excess)
	return err
}

// SetSessionViewing records the item a session is currently viewing.
// itemID is normalized; empty clears the viewing state.
func (s *Store) SetSessionViewing(sessionToken, itemID string) error {
	if sessionToken == "" {
		return nil
	}
	itemID = NormalizeID(itemID)
	if len(itemID) > maxSessionViewingBytes {
		itemID = itemID[:maxSessionViewingBytes]
	}
	_, err := s.db.Exec(
		`INSERT INTO session_viewing_p14a(session_token, item_id, updated_at)
		 VALUES(?, ?, ?)
		 ON CONFLICT(session_token) DO UPDATE SET item_id = excluded.item_id, updated_at = excluded.updated_at`,
		sessionToken, itemID, nowUnix(),
	)
	return err
}

// GetSessionViewing returns the item ID a session is viewing, or "".
func (s *Store) GetSessionViewing(sessionToken string) (string, error) {
	if sessionToken == "" {
		return "", nil
	}
	var itemID string
	err := s.reader().QueryRow(
		`SELECT item_id FROM session_viewing_p14a WHERE session_token = ?`,
		sessionToken,
	).Scan(&itemID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return itemID, err
}

// DeleteSessionViewing clears viewing state when a session ends.
func (s *Store) DeleteSessionViewing(sessionToken string) error {
	_, err := s.db.Exec(`DELETE FROM session_viewing_p14a WHERE session_token = ?`, sessionToken)
	return err
}

// p14aDeviceKey keeps identical device IDs separate when different users own
// them, matching official Jellyfin's DeviceInfo list cardinality.
type p14aDeviceKey struct {
	userID   string
	deviceID string
}

// ListDevicesP14a returns aggregated device info for the caller, batched in one
// query per section (sessions, custom names, capabilities) to avoid N+1 lookups.
// Semantics:
//   - isAdmin=true, userID="" → all user/device pairs
//   - isAdmin=true, userID!="" → only that user's devices (store-level filter)
//   - isAdmin=false → only userID's devices (caller's own; handler enforces admin)
func (s *Store) ListDevicesP14a(userID string, isAdmin bool) ([]DeviceInfo, error) {
	userID = NormalizeID(userID)

	// One query: sessions joined with users, ordered by last activity.
	var rows *sql.Rows
	var err error
	switch {
	case isAdmin && userID == "":
		rows, err = s.reader().Query(`
			SELECT s.device_id, s.device, s.client, s.version, s.user_id, u.username, s.last_seen_at, s.token
			FROM sessions s JOIN users u ON u.id = s.user_id
			WHERE s.is_api_key = 0
			ORDER BY s.last_seen_at DESC`)
	case isAdmin:
		rows, err = s.reader().Query(`
			SELECT s.device_id, s.device, s.client, s.version, s.user_id, u.username, s.last_seen_at, s.token
			FROM sessions s JOIN users u ON u.id = s.user_id
			WHERE s.is_api_key = 0 AND s.user_id = ?
			ORDER BY s.last_seen_at DESC`, userID)
	default:
		rows, err = s.reader().Query(`
			SELECT s.device_id, s.device, s.client, s.version, s.user_id, u.username, s.last_seen_at, s.token
			FROM sessions s JOIN users u ON u.id = s.user_id
			WHERE s.is_api_key = 0 AND s.user_id = ?
			ORDER BY s.last_seen_at DESC`, userID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// Aggregate by user and device, keeping the most recently active session
	// for each pair as the source for name/app/version/last-user fields.
	byDevice := make(map[p14aDeviceKey]*DeviceInfo)
	order := make([]p14aDeviceKey, 0)
	tokensByDevice := make(map[p14aDeviceKey][]string)
	for rows.Next() {
		var deviceID, device, client, version, uid, username, token string
		var lastSeen int64
		if err := rows.Scan(&deviceID, &device, &client, &version, &uid, &username, &lastSeen, &token); err != nil {
			return nil, err
		}
		if deviceID == "" {
			deviceID = token[:minIntStore(16, len(token))]
		}
		key := p14aDeviceKey{userID: uid, deviceID: deviceID}
		di, exists := byDevice[key]
		if !exists {
			di = &DeviceInfo{DeviceID: deviceID}
			byDevice[key] = di
			order = append(order, key)
		}
		tokensByDevice[key] = append(tokensByDevice[key], token)
		if di.DateLastActivity == 0 {
			di.Name = device
			di.AppName = client
			di.AppVersion = version
			di.LastUserID = uid
			di.LastUserName = username
			di.DateLastActivity = lastSeen
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(order) > 0 {
		// Custom names belong to the device ID, which can be shared by users.
		deviceIDs := make([]string, 0, len(order))
		seenDeviceIDs := make(map[string]bool)
		for _, key := range order {
			if !seenDeviceIDs[key.deviceID] {
				seenDeviceIDs[key.deviceID] = true
				deviceIDs = append(deviceIDs, key.deviceID)
			}
		}
		placeholders := make([]string, len(deviceIDs))
		args := make([]any, len(deviceIDs))
		for i, id := range deviceIDs {
			placeholders[i] = "?"
			args[i] = id
		}
		nameRows, err := s.reader().Query(
			`SELECT device_id, custom_name FROM device_options_p14a WHERE device_id IN (`+strings.Join(placeholders, ",")+`)`,
			args...,
		)
		if err != nil {
			return nil, err
		}
		names := make(map[string]string)
		for nameRows.Next() {
			var id, name string
			if err := nameRows.Scan(&id, &name); err == nil {
				names[id] = name
			}
		}
		nameRows.Close()
		for key, di := range byDevice {
			if name, ok := names[key.deviceID]; ok {
				di.CustomName = name
			}
		}

		// Capabilities remain session-specific: use the most recent token for
		// each user/device pair rather than merging tokens across users.
		capTokens := make([]string, 0, len(order))
		for _, key := range order {
			if toks := tokensByDevice[key]; len(toks) > 0 {
				capTokens = append(capTokens, toks[0])
			}
		}
		if len(capTokens) > 0 {
			capPlaceholders := make([]string, len(capTokens))
			capArgs := make([]any, len(capTokens))
			for i, tok := range capTokens {
				capPlaceholders[i] = "?"
				capArgs[i] = tok
			}
			capRows, err := s.reader().Query(
				`SELECT session_token, capabilities_json FROM session_capabilities_p14a WHERE session_token IN (`+strings.Join(capPlaceholders, ",")+`)`,
				capArgs...,
			)
			if err != nil {
				return nil, err
			}
			capsByToken := make(map[string]*SessionCapabilities)
			for capRows.Next() {
				var tok, raw string
				if err := capRows.Scan(&tok, &raw); err != nil {
					continue
				}
				var caps SessionCapabilities
				if err := json.Unmarshal([]byte(raw), &caps); err == nil {
					capsByToken[tok] = &caps
				}
			}
			capRows.Close()
			for key, toks := range tokensByDevice {
				if len(toks) > 0 {
					if caps, ok := capsByToken[toks[0]]; ok {
						if di, exists := byDevice[key]; exists {
							di.Capabilities = caps
						}
					}
				}
			}
		}
	}

	out := make([]DeviceInfo, 0, len(order))
	for _, key := range order {
		out = append(out, *byDevice[key])
	}
	return out, nil
}

// GetDeviceInfoP14a returns one device's aggregated info by device_id.
// Authorization (self/admin) is enforced by the caller.
//
// Like ListDevicesP14a, sessions with an empty device_id are identified by the
// first 16 characters of their session token. When deviceID does not match any
// stored device_id, this function falls back to matching that token prefix.
func (s *Store) GetDeviceInfoP14a(deviceID string) (*DeviceInfo, error) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return nil, ErrNotFound
	}

	// Find the most recent session for this device. First try an exact device_id
	// match; if none, fall back to a token-prefix match for sessions whose
	// device_id is empty (same fallback ListDevicesP14a uses).
	var token, device, client, version, uid, username string
	var lastSeen int64
	err := s.reader().QueryRow(`
		SELECT s.token, s.device, s.client, s.version, s.user_id, u.username, s.last_seen_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.is_api_key = 0 AND s.device_id = ?
		ORDER BY s.last_seen_at DESC LIMIT 1`, deviceID,
	).Scan(&token, &device, &client, &version, &uid, &username, &lastSeen)
	if err == sql.ErrNoRows {
		// Fallback: match by token prefix for sessions with empty device_id.
		err = s.reader().QueryRow(`
			SELECT s.token, s.device, s.client, s.version, s.user_id, u.username, s.last_seen_at
			FROM sessions s JOIN users u ON u.id = s.user_id
			WHERE s.is_api_key = 0 AND s.device_id = '' AND substr(s.token, 1, 16) = ?
			ORDER BY s.last_seen_at DESC LIMIT 1`, deviceID,
		).Scan(&token, &device, &client, &version, &uid, &username, &lastSeen)
	}
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	di := &DeviceInfo{
		DeviceID:         deviceID,
		Name:             device,
		AppName:          client,
		AppVersion:       version,
		LastUserID:       uid,
		LastUserName:     username,
		DateLastActivity: lastSeen,
	}

	// Custom name.
	if name, err := s.GetDeviceCustomName(deviceID); err == nil {
		di.CustomName = name
	}

	// Capabilities from the most recent session.
	if caps, err := s.GetSessionCapabilities(token); err == nil && caps != nil {
		di.Capabilities = caps
	}

	return di, nil
}

// minIntStore is a local helper to avoid depending on jellyfin package internals.
func minIntStore(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ErrPayloadTooLarge is returned when a capability or options payload exceeds
// its hard cap. Handlers map this to a 400 validation problem.
var ErrPayloadTooLarge = &payloadTooLargeError{}

// errPayloadTooLarge is kept as an alias for in-package tests.
var errPayloadTooLarge = ErrPayloadTooLarge

type payloadTooLargeError struct{}

func (e *payloadTooLargeError) Error() string { return "payload too large" }
