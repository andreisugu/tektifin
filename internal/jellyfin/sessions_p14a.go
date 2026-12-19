package jellyfin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

// P1-4 sessions/devices slice. All DTOs and handlers in this file are
// slice-local: the integrator wires routes and shared DTOs. Nothing here edits
// handlers.go, parity.go, dto.go, or auth files.

// maxCapabilitiesBodyBytes bounds the raw request body for capability payloads.
// The stored cap is 4 KiB (store.maxSessionCapabilitiesBytes); the request body
// limit allows ~2x overhead for JSON formatting while the store enforces the
// hard 4 KiB cap on the marshaled payload.
const maxCapabilitiesBodyBytes = 8 * 1024

// ClientCapabilitiesDto matches Jellyfin 10.10 ClientCapabilitiesDto.
// Only the fields we persist and reflect; DeviceProfile is an anti-goal.
type ClientCapabilitiesDto struct {
	PlayableMediaTypes           []string `json:"PlayableMediaTypes"`
	SupportedCommands            []string `json:"SupportedCommands"`
	SupportsMediaControl         bool     `json:"SupportsMediaControl"`
	SupportsPersistentIdentifier bool     `json:"SupportsPersistentIdentifier"`
	SupportsRemoteControl        bool     `json:"SupportsRemoteControl,omitempty"`
	IconUrl                      string   `json:"IconUrl,omitempty"`
}

// DeviceInfoDto matches Jellyfin 10.10 DeviceInfoDto. AccessToken is
// intentionally omitted: raw session tokens are never exposed.
type DeviceInfoDto struct {
	Id               string                 `json:"Id,omitempty"`
	Name             string                 `json:"Name,omitempty"`
	AppName          string                 `json:"AppName,omitempty"`
	AppVersion       string                 `json:"AppVersion,omitempty"`
	LastUserName     string                 `json:"LastUserName,omitempty"`
	LastUserId       string                 `json:"LastUserId,omitempty"`
	DateLastActivity string                 `json:"DateLastActivity,omitempty"`
	CustomName       string                 `json:"CustomName,omitempty"`
	Capabilities     *ClientCapabilitiesDto `json:"Capabilities,omitempty"`
	IconUrl          string                 `json:"IconUrl,omitempty"`
}

// DeviceOptionsDto matches Jellyfin 10.10 DeviceOptionsDto.
type DeviceOptionsDto struct {
	Id         int    `json:"Id"`
	DeviceId   string `json:"DeviceId"`
	CustomName string `json:"CustomName,omitempty"`
}

// DeviceInfoDtoQueryResult matches Jellyfin 10.10 DeviceInfoDtoQueryResult.
type DeviceInfoDtoQueryResult struct {
	Items            []DeviceInfoDto `json:"Items"`
	TotalRecordCount int             `json:"TotalRecordCount"`
	StartIndex       int             `json:"StartIndex"`
}

// toClientCapabilitiesDto converts a store.SessionCapabilities to the DTO.
func toClientCapabilitiesDto(caps *store.SessionCapabilities) *ClientCapabilitiesDto {
	if caps == nil {
		return nil
	}
	return &ClientCapabilitiesDto{
		PlayableMediaTypes:           nonNilStringSlice(caps.PlayableMediaTypes),
		SupportedCommands:            nonNilStringSlice(caps.SupportedCommands),
		SupportsMediaControl:         caps.SupportsMediaControl,
		SupportsPersistentIdentifier: caps.SupportsPersistentIdentifier,
		SupportsRemoteControl:        caps.SupportsRemoteControl,
		IconUrl:                      caps.IconUrl,
	}
}

// toDeviceInfoDto converts a store.DeviceInfo to the DTO. AccessToken is never
// populated: the raw session token stays server-side only.
func toDeviceInfoDto(di *store.DeviceInfo, serverID string) DeviceInfoDto {
	dto := DeviceInfoDto{
		Id:               di.DeviceID,
		Name:             di.Name,
		AppName:          di.AppName,
		AppVersion:       di.AppVersion,
		LastUserName:     di.LastUserName,
		LastUserId:       di.LastUserID,
		DateLastActivity: formatISO(di.DateLastActivity),
		CustomName:       di.CustomName,
		Capabilities:     toClientCapabilitiesDto(di.Capabilities),
	}
	if dto.Capabilities != nil {
		dto.IconUrl = dto.Capabilities.IconUrl
	}
	return dto
}

// --- POST /Sessions/Capabilities ---

// handleSessionsCapabilitiesP14a parses the official query/body forms of
// POST /Sessions/Capabilities and persists bounded capabilities for the
// authenticated session. The `id` query param, when present and different from
// the current session, is rejected: cross-session target lookup is not
// supported in this slice (official probe needed for admin cross-session updates).
func (h *Handler) handleSessionsCapabilitiesP14a(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	_ = currentUser(r) // auth context already resolved; user not needed for target check
	sess := currentSession(r)
	if sess == nil {
		writeAuthChallenge(w)
		return
	}

	// If an explicit id is given and does not match the current session, reject
	// it. We do not implement cross-session target lookup in this slice; the
	// handler always writes to the authenticated session's token.
	idParam := queryAny(r.URL.Query(), "id", "Id")
	if idParam != "" {
		currentID := sess.Token
		if len(currentID) > 32 {
			currentID = currentID[:32]
		}
		if idParam != currentID && idParam != sess.Token {
			writeWireValidationProblem(w, "id", "Cross-session target update is not supported; use the current session's id.")
			return
		}
	}

	q := r.URL.Query()
	caps := &store.SessionCapabilities{
		PlayableMediaTypes:           splitCSV(queryAny(q, "playableMediaTypes", "PlayableMediaTypes")),
		SupportedCommands:            splitCSV(queryAny(q, "supportedCommands", "SupportedCommands")),
		SupportsMediaControl:         strings.EqualFold(queryAny(q, "supportsMediaControl", "SupportsMediaControl"), "true"),
		SupportsPersistentIdentifier: strings.EqualFold(queryAny(q, "supportsPersistentIdentifier", "SupportsPersistentIdentifier"), "true"),
	}

	// Also accept a JSON body form (some clients POST a body instead of query).
	if r.Body != nil {
		var body ClientCapabilitiesDto
		if err := json.NewDecoder(io.LimitReader(r.Body, maxCapabilitiesBodyBytes)).Decode(&body); err == nil {
			if len(body.PlayableMediaTypes) > 0 {
				caps.PlayableMediaTypes = body.PlayableMediaTypes
			}
			if len(body.SupportedCommands) > 0 {
				caps.SupportedCommands = body.SupportedCommands
			}
			caps.SupportsMediaControl = body.SupportsMediaControl
			caps.SupportsPersistentIdentifier = body.SupportsPersistentIdentifier
			caps.SupportsRemoteControl = body.SupportsRemoteControl
			caps.IconUrl = body.IconUrl
		}
	}

	if err := h.store.SetSessionCapabilities(sess.Token, caps); err != nil {
		if errors.Is(err, store.ErrPayloadTooLarge) {
			writeWireValidationProblem(w, "capabilities", "The capabilities payload exceeds the 4 KiB storage limit.")
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- POST /Sessions/Capabilities/Full ---

// handleSessionsCapabilitiesFullP14a accepts the official full ClientCapabilitiesDto
// body and persists it for the authenticated session. The `id` query param, when
// present and different from the current session, is rejected: cross-session
// target lookup is not supported in this slice.
func (h *Handler) handleSessionsCapabilitiesFullP14a(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	_ = currentUser(r) // auth context already resolved; user not needed for target check
	sess := currentSession(r)
	if sess == nil {
		writeAuthChallenge(w)
		return
	}

	idParam := queryAny(r.URL.Query(), "id", "Id")
	if idParam != "" {
		currentID := sess.Token
		if len(currentID) > 32 {
			currentID = currentID[:32]
		}
		if idParam != currentID && idParam != sess.Token {
			writeWireValidationProblem(w, "id", "Cross-session target update is not supported; use the current session's id.")
			return
		}
	}

	var body ClientCapabilitiesDto
	if err := json.NewDecoder(io.LimitReader(r.Body, maxCapabilitiesBodyBytes)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	caps := &store.SessionCapabilities{
		PlayableMediaTypes:           body.PlayableMediaTypes,
		SupportedCommands:            body.SupportedCommands,
		SupportsMediaControl:         body.SupportsMediaControl,
		SupportsPersistentIdentifier: body.SupportsPersistentIdentifier,
		SupportsRemoteControl:        body.SupportsRemoteControl,
		IconUrl:                      body.IconUrl,
	}
	if err := h.store.SetSessionCapabilities(sess.Token, caps); err != nil {
		if errors.Is(err, store.ErrPayloadTooLarge) {
			writeWireValidationProblem(w, "capabilities", "The capabilities payload exceeds the 4 KiB storage limit.")
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- POST /Sessions/Viewing ---

// handleSessionsViewingP14a updates the authenticated session's NowViewingItem.
// The itemId query param is required; the item must pass the caller's ACL.
// The sessionId query param, when present and different from the current
// session, is rejected: cross-session target lookup is not supported in this
// slice.
func (h *Handler) handleSessionsViewingP14a(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	sess := currentSession(r)
	if sess == nil {
		writeAuthChallenge(w)
		return
	}

	itemID := queryAny(r.URL.Query(), "itemId", "ItemId")
	if itemID == "" {
		writeWireValidationProblem(w, "itemId", "The itemId field is required.")
		return
	}

	// If sessionId is provided and does not match the current session, reject
	// it. We do not implement cross-session target lookup in this slice.
	sessionID := queryAny(r.URL.Query(), "sessionId", "SessionId")
	if sessionID != "" {
		currentID := sess.Token
		if len(currentID) > 32 {
			currentID = currentID[:32]
		}
		if sessionID != currentID && sessionID != sess.Token {
			writeWireValidationProblem(w, "sessionId", "Cross-session target update is not supported; use the current session's id.")
			return
		}
	}

	// Fetch the item and check ACL before recording viewing state.
	it, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}

	if err := h.store.SetSessionViewing(sess.Token, it.ID); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- GET /Devices ---

// handleListDevicesP14a returns the full DeviceInfoDtoQueryResult derived from
// stored sessions, custom names, and capabilities. Non-admins see only their
// own devices; admins see all. AccessToken is never exposed.
func (h *Handler) handleListDevicesP14a(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}

	// Honor the userId query: non-admins can only list their own devices.
	targetUserID := queryAny(r.URL.Query(), "userId", "UserId")
	if targetUserID != "" && targetUserID != u.ID && !u.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	// Admin without an explicit filter sees all devices (empty userID).
	// Non-admin always scopes to their own ID.
	if targetUserID == "" && !u.IsAdmin {
		targetUserID = u.ID
	}

	devices, err := h.store.ListDevicesP14a(targetUserID, u.IsAdmin)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	items := make([]DeviceInfoDto, 0, len(devices))
	for i := range devices {
		items = append(items, toDeviceInfoDto(&devices[i], h.serverID))
	}
	writeJSON(w, http.StatusOK, DeviceInfoDtoQueryResult{
		Items:            items,
		TotalRecordCount: len(items),
		StartIndex:       0,
	})
}

// --- GET /Devices/Info ---

// handleGetDeviceInfoP14a returns one DeviceInfoDto by device id. Non-admins
// can only read their own devices; unknown ids return the official 404.
func (h *Handler) handleGetDeviceInfoP14a(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}

	deviceID := queryAny(r.URL.Query(), "id", "Id")
	if deviceID == "" {
		writeWireValidationProblem(w, "id", "The id field is required.")
		return
	}

	di, err := h.store.GetDeviceInfoP14a(deviceID)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}

	// Non-admins can only read devices that have one of their sessions.
	if !u.IsAdmin {
		sessions, err := h.store.ListDevicesP14a(u.ID, false)
		if err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		allowed := false
		for _, d := range sessions {
			if d.DeviceID == di.DeviceID {
				allowed = true
				break
			}
		}
		if !allowed {
			writeWireException(w, wireExceptionSecurity)
			return
		}
	}

	writeJSON(w, http.StatusOK, toDeviceInfoDto(di, h.serverID))
}

// --- GET /Devices/Options ---

// handleGetDeviceOptionsP14a returns the stored DeviceOptionsDto for a device.
func (h *Handler) handleGetDeviceOptionsP14a(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}

	deviceID := queryAny(r.URL.Query(), "id", "Id")
	if deviceID == "" {
		writeWireValidationProblem(w, "id", "The id field is required.")
		return
	}

	opts, err := h.store.GetDeviceOptions(deviceID)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if opts == nil {
		// Official Jellyfin returns 404 when no options row exists for the device.
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}

	// Non-admins can only read options for their own devices.
	if !u.IsAdmin {
		sessions, err := h.store.ListDevicesP14a(u.ID, false)
		if err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		allowed := false
		for _, d := range sessions {
			if d.DeviceID == deviceID {
				allowed = true
				break
			}
		}
		if !allowed {
			writeWireException(w, wireExceptionSecurity)
			return
		}
	}

	writeJSON(w, http.StatusOK, DeviceOptionsDto{
		Id:         1,
		DeviceId:   opts.DeviceID,
		CustomName: opts.CustomName,
	})
}

// --- POST /Devices/Options ---

// handleUpdateDeviceOptionsP14a persists a device's CustomName. Self (owner of
// a session on that device) or admin may update; unknown devices return 404.
func (h *Handler) handleUpdateDeviceOptionsP14a(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}

	deviceID := queryAny(r.URL.Query(), "id", "Id")
	if deviceID == "" {
		writeWireValidationProblem(w, "id", "The id field is required.")
		return
	}

	var body DeviceOptionsDto
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}

	// Verify the device exists (has at least one session).
	di, err := h.store.GetDeviceInfoP14a(deviceID)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}

	// Self/admin authorization: non-admins can only update devices they own.
	if !u.IsAdmin {
		sessions, err := h.store.ListDevicesP14a(u.ID, false)
		if err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		allowed := false
		for _, d := range sessions {
			if d.DeviceID == deviceID {
				allowed = true
				break
			}
		}
		if !allowed {
			writeWireException(w, wireExceptionSecurity)
			return
		}
	}

	customName := strings.TrimSpace(body.CustomName)
	if err := h.store.SetDeviceCustomName(deviceID, customName); err != nil {
		if errors.Is(err, store.ErrPayloadTooLarge) {
			writeWireValidationProblem(w, "customName", "The device options payload exceeds the storage limit.")
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	_ = di // device exists; di unused beyond existence check
	w.WriteHeader(http.StatusNoContent)
}
