package jellyfin

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// P3-1 Session Remote Control slice. All state and handlers in this file are
// slice-local: the integrator wires routeP3SessionRemote from the authenticated
// portion of the main router. Nothing here edits handlers.go, parity.go,
// dto.go, auth files, go.mod, or go.sum.
//
// Resource frugality contract:
//   - CGO_ENABLED=0 compatible (pure Go, stdlib only)
//   - Zero new Go dependencies
//   - Zero background goroutines or timers: per-session state is stored in a
//     package-level sync.Mutex-guarded map capped at 256 sessions, with lazy
//     pruning of entries older than 30s on each access.
//   - +<=0.3 MiB RSS: each session entry holds at most 32 small command structs
//     and 16 user IDs; the global cap bounds total memory.

const (
	// p31MaxSessions caps the number of sessions with remote-control state.
	p31MaxSessions = 256
	// p31MaxCommandsPerSession caps the command queue per session.
	p31MaxCommandsPerSession = 32
	// p31MaxAdditionalUsers caps additional users per session.
	p31MaxAdditionalUsers = 16
	// p31StateTTL is the lazy-prune age for session state entries.
	p31StateTTL = 30 * time.Second
	// p31MaxBodyBytes bounds the raw request body for command payloads (16 KiB).
	p31MaxBodyBytes = 16 * 1024
)

// p31SystemCommands are the valid GeneralCommandType values accepted by
// POST /Sessions/{id}/System/{command}. These extend the client-facing
// p14aGeneralCommandTypes with server system commands.
var p31SystemCommands = map[string]struct{}{
	"Restart": {}, "Shutdown": {}, "ServerRestart": {}, "ServerShutdown": {},
	"Refresh": {}, "Update": {}, "InstallUpdate": {},
}

// p31PlayCommands are the valid PlayCommand enum values for POST /Sessions/{id}/Playing.
var p31PlayCommands = map[string]struct{}{
	"PlayNow": {}, "PlayNext": {}, "PlayLast": {}, "PlayInstantMix": {}, "PlayShuffle": {},
}

// p31PlaystateCommands are the valid PlaystateCommand enum values for
// POST /Sessions/{id}/Playing/{command}.
var p31PlaystateCommands = map[string]struct{}{
	"Stop": {}, "Pause": {}, "Unpause": {}, "NextTrack": {}, "PreviousTrack": {},
	"Seek": {}, "Rewind": {}, "FastForward": {}, "PlayPause": {},
}

// p31GeneralCommand is the Jellyfin 10.10 GeneralCommand body.
type p31GeneralCommand struct {
	Name              string            `json:"Name"`
	ControllingUserId string            `json:"ControllingUserId"`
	Arguments         map[string]string `json:"Arguments"`
}

// p31MessageCommand is the Jellyfin 10.10 MessageCommand body.
type p31MessageCommand struct {
	Header    string `json:"Header"`
	Text      string `json:"Text"`
	TimeoutMs *int   `json:"TimeoutMs"`
}

// p31QueuedCommand is one enqueued remote command with its enqueue timestamp.
type p31QueuedCommand struct {
	MessageType string
	Payload     any
	EnqueuedAt  time.Time
}

// p31SessionState holds the bounded remote-control state for one session.
type p31SessionState struct {
	Commands        []p31QueuedCommand
	AdditionalUsers map[string]struct{}
	LastAccess      time.Time
}

// p31StateMu guards p31States. It is a package-level mutex because the P3-1
// slice owns its state and the Handler struct must not be modified.
var (
	p31StateMu sync.Mutex
	p31States  = make(map[string]*p31SessionState)
)

// p31PruneLocked drops entries older than p31StateTTL. Call with p31StateMu held.
func p31PruneLocked(now time.Time) {
	for key, st := range p31States {
		if now.Sub(st.LastAccess) > p31StateTTL {
			delete(p31States, key)
		}
	}
}

// p31GetState returns a snapshot copy of the session state, creating it if needed.
// Lazy-prunes expired entries and enforces the global session cap. Call with no lock held.
func p31GetState(sessionKey string) p31SessionState {
	p31StateMu.Lock()
	defer p31StateMu.Unlock()
	now := time.Now()
	p31PruneLocked(now)
	st, ok := p31States[sessionKey]
	if !ok {
		if len(p31States) >= p31MaxSessions {
			// Evict the oldest entry to make room.
			var oldestKey string
			var oldest time.Time
			for k, v := range p31States {
				if oldestKey == "" || v.LastAccess.Before(oldest) {
					oldestKey = k
					oldest = v.LastAccess
				}
			}
			if oldestKey != "" {
				delete(p31States, oldestKey)
			}
		}
		st = &p31SessionState{
			Commands:        make([]p31QueuedCommand, 0, p31MaxCommandsPerSession),
			AdditionalUsers: make(map[string]struct{}, p31MaxAdditionalUsers),
			LastAccess:      now,
		}
		p31States[sessionKey] = st
	}
	st.LastAccess = now
	cp := p31SessionState{
		Commands:        append([]p31QueuedCommand(nil), st.Commands...),
		AdditionalUsers: make(map[string]struct{}, len(st.AdditionalUsers)),
		LastAccess:      st.LastAccess,
	}
	for k := range st.AdditionalUsers {
		cp.AdditionalUsers[k] = struct{}{}
	}
	return cp
}

// p31EnqueueCommand appends a command to the session queue, enforcing the
// per-session bound. Call with no lock held.
func p31EnqueueCommand(sessionKey string, msgType string, payload any) {
	p31StateMu.Lock()
	defer p31StateMu.Unlock()
	now := time.Now()
	p31PruneLocked(now)
	st, ok := p31States[sessionKey]
	if !ok {
		if len(p31States) >= p31MaxSessions {
			var oldestKey string
			var oldest time.Time
			for k, v := range p31States {
				if oldestKey == "" || v.LastAccess.Before(oldest) {
					oldestKey = k
					oldest = v.LastAccess
				}
			}
			if oldestKey != "" {
				delete(p31States, oldestKey)
			}
		}
		st = &p31SessionState{
			Commands:        make([]p31QueuedCommand, 0, p31MaxCommandsPerSession),
			AdditionalUsers: make(map[string]struct{}, p31MaxAdditionalUsers),
			LastAccess:      now,
		}
		p31States[sessionKey] = st
	}
	st.LastAccess = now
	if len(st.Commands) >= p31MaxCommandsPerSession {
		// Drop the oldest command to make room.
		st.Commands = st.Commands[1:]
	}
	st.Commands = append(st.Commands, p31QueuedCommand{
		MessageType: msgType,
		Payload:     payload,
		EnqueuedAt:  now,
	})
}

// p31AddAdditionalUser adds a user to the session's additional-users set.
func p31AddAdditionalUser(sessionKey, userID string) {
	p31StateMu.Lock()
	defer p31StateMu.Unlock()
	now := time.Now()
	p31PruneLocked(now)
	st, ok := p31States[sessionKey]
	if !ok {
		if len(p31States) >= p31MaxSessions {
			var oldestKey string
			var oldest time.Time
			for k, v := range p31States {
				if oldestKey == "" || v.LastAccess.Before(oldest) {
					oldestKey = k
					oldest = v.LastAccess
				}
			}
			if oldestKey != "" {
				delete(p31States, oldestKey)
			}
		}
		st = &p31SessionState{
			Commands:        make([]p31QueuedCommand, 0, p31MaxCommandsPerSession),
			AdditionalUsers: make(map[string]struct{}, p31MaxAdditionalUsers),
			LastAccess:      now,
		}
		p31States[sessionKey] = st
	}
	st.LastAccess = now
	if len(st.AdditionalUsers) < p31MaxAdditionalUsers {
		st.AdditionalUsers[userID] = struct{}{}
	}
}

// p31RemoveAdditionalUser removes a user from the session's additional-users set.
func p31RemoveAdditionalUser(sessionKey, userID string) {
	p31StateMu.Lock()
	defer p31StateMu.Unlock()
	st, ok := p31States[sessionKey]
	if !ok {
		return
	}
	st.LastAccess = time.Now()
	delete(st.AdditionalUsers, userID)
}

// p31AdditionalUsers returns the current additional-users list for a session.
func p31AdditionalUsers(sessionKey string) []string {
	p31StateMu.Lock()
	defer p31StateMu.Unlock()
	st, ok := p31States[sessionKey]
	if !ok {
		return nil
	}
	st.LastAccess = time.Now()
	out := make([]string, 0, len(st.AdditionalUsers))
	for id := range st.AdditionalUsers {
		out = append(out, id)
	}
	return out
}

// p31MatchSession finds a session matching the given sessionID string. It
// lists ALL sessions (as an admin would) so we can distinguish 404 (not found)
// from 403 (exists but not owned by caller). It checks DeviceID, the first 32
// chars of Token (matching SessionInfoDto.Id), the full Token, and normalized
// versions of each. Returns the matched session or nil. The caller is
// responsible for authorization (admin or owner).
func (h *Handler) p31MatchSession(sessionID string, u *store.User) *store.Session {
	if h.store == nil || sessionID == "" || u == nil {
		return nil
	}
	// List all sessions regardless of the caller's admin status so we can
	// return 404 for non-existent sessions and 403 for existing-but-not-owned.
	// Scope session lookup strictly to sessions visible to the caller so non-admins
	// cannot probe/enumerate other users' sessions via a 404-vs-403 status leak.
	sessions, err := h.store.ListDevices(u.ID, u.IsAdmin)
	if err != nil {
		return nil
	}
	normSessionID := store.NormalizeID(sessionID)
	for i := range sessions {
		s := &sessions[i]
		// Exact DeviceID match.
		if s.DeviceID != "" && s.DeviceID == sessionID {
			return s
		}
		// Token prefix (first 32 chars) match, matching SessionInfoDto.Id.
		tokenPrefix := s.Token
		if len(tokenPrefix) > 32 {
			tokenPrefix = tokenPrefix[:32]
		}
		if tokenPrefix == sessionID {
			return s
		}
		// Full token match.
		if s.Token == sessionID {
			return s
		}
		// Normalized matches.
		if s.DeviceID != "" && store.NormalizeID(s.DeviceID) == normSessionID {
			return s
		}
		if store.NormalizeID(tokenPrefix) == normSessionID {
			return s
		}
		if store.NormalizeID(s.Token) == normSessionID {
			return s
		}
	}
	return nil
}

// p31SessionKey produces a stable map key for a session, preferring the token.
func p31SessionKey(s *store.Session) string {
	if s == nil {
		return ""
	}
	return s.Token
}

// p31AuthorizeSessionTarget checks that the caller may control the target
// session: admins can control any session; non-admins only their own.
// Returns true if authorized, false otherwise (caller writes the error).
func (h *Handler) p31AuthorizeSessionTarget(w http.ResponseWriter, target *store.Session, u *store.User) bool {
	if target == nil {
		writeWireNotFoundProblem(w)
		return false
	}
	if u.IsAdmin {
		return true
	}
	if target.UserID != u.ID {
		writeAuthorizationDenied(w)
		return false
	}
	return true
}

// p31PushGeneralCommand broadcasts a GeneralCommand WS message to all sockets
// belonging to the session owner and any additional users.
func (h *Handler) p31PushGeneralCommand(target *store.Session, cmd *p31GeneralCommand) {
	if h.ws == nil || target == nil || cmd == nil {
		return
	}
	frame := wsEncodeMessage("GeneralCommand", cmd)
	if frame == nil {
		return
	}
	allowed := map[string]struct{}{target.UserID: {}}
	for id := range p31AdditionalUsersSet(p31SessionKey(target)) {
		allowed[id] = struct{}{}
	}
	for _, c := range h.ws.snapshotClients() {
		if _, ok := allowed[c.userID]; ok {
			c.enqueue(frame)
		}
	}
}

// p31PushPlaystate broadcasts a Playstate WS message to the session owner and
// additional users.
func (h *Handler) p31PushPlaystate(target *store.Session, req *p31PlaystateRequest) {
	if h.ws == nil || target == nil || req == nil {
		return
	}
	frame := wsEncodeMessage("Playstate", req)
	if frame == nil {
		return
	}
	allowed := map[string]struct{}{target.UserID: {}}
	for id := range p31AdditionalUsersSet(p31SessionKey(target)) {
		allowed[id] = struct{}{}
	}
	for _, c := range h.ws.snapshotClients() {
		if _, ok := allowed[c.userID]; ok {
			c.enqueue(frame)
		}
	}
}

// p31PushPlay broadcasts a Play WS message (GeneralCommand with Name=Play) to
// the session owner and additional users.
func (h *Handler) p31PushPlay(target *store.Session, req *p31PlayRequest) {
	if h.ws == nil || target == nil || req == nil {
		return
	}
	cmd := &p31GeneralCommand{
		Name:              "Play",
		ControllingUserId: req.ControllingUserId,
		Arguments:         map[string]string{},
	}
	if len(req.ItemIds) > 0 {
		cmd.Arguments["ItemIds"] = strings.Join(req.ItemIds, ",")
	}
	if req.PlayCommand != "" {
		cmd.Arguments["PlayCommand"] = req.PlayCommand
	}
	if req.StartPositionTicks != nil {
		cmd.Arguments["StartPositionTicks"] = strconv.FormatInt(*req.StartPositionTicks, 10)
	}
	if req.MediaSourceId != nil {
		cmd.Arguments["MediaSourceId"] = *req.MediaSourceId
	}
	if req.AudioStreamIndex != nil {
		cmd.Arguments["AudioStreamIndex"] = strconv.Itoa(*req.AudioStreamIndex)
	}
	if req.SubtitleStreamIndex != nil {
		cmd.Arguments["SubtitleStreamIndex"] = strconv.Itoa(*req.SubtitleStreamIndex)
	}
	if req.StartIndex != nil {
		cmd.Arguments["StartIndex"] = strconv.Itoa(*req.StartIndex)
	}
	h.p31PushGeneralCommand(target, cmd)
}

// p31AdditionalUsersSet returns the set of additional user IDs for a session.
func p31AdditionalUsersSet(sessionKey string) map[string]struct{} {
	p31StateMu.Lock()
	defer p31StateMu.Unlock()
	st, ok := p31States[sessionKey]
	if !ok {
		return map[string]struct{}{}
	}
	st.LastAccess = time.Now()
	out := make(map[string]struct{}, len(st.AdditionalUsers))
	for id := range st.AdditionalUsers {
		out[id] = struct{}{}
	}
	return out
}

// p31PlaystateRequest matches the Jellyfin 10.10 PlaystateRequest body.
type p31PlaystateRequest struct {
	Command           string `json:"Command"`
	ControllingUserId string `json:"ControllingUserId"`
	SeekPositionTicks *int64 `json:"SeekPositionTicks"`
}

// p31PlayRequest matches the Jellyfin 10.10 PlayRequest body (query-param form).
type p31PlayRequest struct {
	PlayCommand         string   `json:"PlayCommand"`
	ItemIds             []string `json:"ItemIds"`
	ControllingUserId   string   `json:"ControllingUserId"`
	StartPositionTicks  *int64   `json:"StartPositionTicks"`
	MediaSourceId       *string  `json:"MediaSourceId"`
	AudioStreamIndex    *int     `json:"AudioStreamIndex"`
	SubtitleStreamIndex *int     `json:"SubtitleStreamIndex"`
	StartIndex          *int     `json:"StartIndex"`
}

// --- Route handlers ---

// handleP3SendFullGeneralCommand serves POST /Sessions/{sessionId}/Command.
// Decodes a GeneralCommand JSON body, validates session & auth, enqueues the
// command (bounded), pushes a GeneralCommand WS message, returns 204.
func (h *Handler) handleP3SendFullGeneralCommand(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	target := h.p31MatchSession(sessionID, u)
	if !h.p31AuthorizeSessionTarget(w, target, u) {
		return
	}

	var body p31GeneralCommand
	if err := json.NewDecoder(io.LimitReader(r.Body, p31MaxBodyBytes)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if body.Name == "" {
		writeWireValidationProblem(w, "Name", "The Name field is required.")
		return
	}
	if _, ok := p14aGeneralCommandTypes[body.Name]; !ok {
		writeWireValidationProblem(w, "Name", "Invalid GeneralCommandType.")
		return
	}

	key := p31SessionKey(target)
	p31EnqueueCommand(key, "GeneralCommand", &body)
	h.p31PushGeneralCommand(target, &body)
	w.WriteHeader(http.StatusNoContent)
}

// handleP3SendGeneralCommand serves POST /Sessions/{sessionId}/Command/{command}.
// Validates {command} non-empty, session & auth; enqueues/broadcasts a
// GeneralCommand; returns 204.
func (h *Handler) handleP3SendGeneralCommand(w http.ResponseWriter, r *http.Request, sessionID, command string) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	if strings.TrimSpace(command) == "" {
		writeWireValidationProblem(w, "command", "The command field is required.")
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	target := h.p31MatchSession(sessionID, u)
	if !h.p31AuthorizeSessionTarget(w, target, u) {
		return
	}

	cmd := &p31GeneralCommand{Name: command}
	if _, ok := p14aGeneralCommandTypes[command]; !ok {
		writeWireValidationProblem(w, "command", "Invalid GeneralCommandType.")
		return
	}
	key := p31SessionKey(target)
	p31EnqueueCommand(key, "GeneralCommand", cmd)
	h.p31PushGeneralCommand(target, cmd)
	w.WriteHeader(http.StatusNoContent)
}

// handleP3SendMessageCommand serves POST /Sessions/{sessionId}/Message.
// Decodes a MessageCommand JSON body (Text required), validates session & auth,
// enqueues/broadcasts a GeneralCommand (DisplayMessage); returns 204.
func (h *Handler) handleP3SendMessageCommand(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	target := h.p31MatchSession(sessionID, u)
	if !h.p31AuthorizeSessionTarget(w, target, u) {
		return
	}

	var body p31MessageCommand
	if err := json.NewDecoder(io.LimitReader(r.Body, p31MaxBodyBytes)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeWireValidationProblem(w, "Text", "The Text field is required.")
		return
	}

	cmd := &p31GeneralCommand{
		Name: "DisplayMessage",
		Arguments: map[string]string{
			"Header": body.Header,
			"Text":   body.Text,
		},
	}
	if body.TimeoutMs != nil {
		cmd.Arguments["TimeoutMs"] = strconv.Itoa(*body.TimeoutMs)
	}
	key := p31SessionKey(target)
	p31EnqueueCommand(key, "GeneralCommand", cmd)
	h.p31PushGeneralCommand(target, cmd)
	w.WriteHeader(http.StatusNoContent)
}

// handleP3Play serves POST /Sessions/{sessionId}/Playing.
// Parses query params (playCommand, itemIds, startPositionTicks, mediaSourceId,
// audioStreamIndex, subtitleStreamIndex, startIndex), validates session & auth,
// enqueues/broadcasts a Play WS frame; returns 204.
func (h *Handler) handleP3Play(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	target := h.p31MatchSession(sessionID, u)
	if !h.p31AuthorizeSessionTarget(w, target, u) {
		return
	}

	q := r.URL.Query()
	req := &p31PlayRequest{
		PlayCommand:       queryAny(q, "playCommand", "PlayCommand"),
		ItemIds:           p14aQueryList(q, "itemIds", "ItemIds"),
		ControllingUserId: queryAny(q, "controllingUserId", "ControllingUserId"),
	}
	if raw := queryAny(q, "startPositionTicks", "StartPositionTicks"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			req.StartPositionTicks = &v
		}
	}
	if raw := queryAny(q, "mediaSourceId", "MediaSourceId"); raw != "" {
		req.MediaSourceId = &raw
	}
	if raw := queryAny(q, "audioStreamIndex", "AudioStreamIndex"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			req.AudioStreamIndex = &v
		}
	}
	if raw := queryAny(q, "subtitleStreamIndex", "SubtitleStreamIndex"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			req.SubtitleStreamIndex = &v
		}
	}
	if raw := queryAny(q, "startIndex", "StartIndex"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			req.StartIndex = &v
		}
	}
	if req.PlayCommand != "" {
		if _, ok := p31PlayCommands[req.PlayCommand]; !ok {
			writeWireValidationProblem(w, "playCommand", "Invalid PlayCommand.")
			return
		}
	}

	key := p31SessionKey(target)
	p31EnqueueCommand(key, "Play", req)
	h.p31PushPlay(target, req)
	w.WriteHeader(http.StatusNoContent)
}

// handleP3SendPlaystateCommand serves POST /Sessions/{sessionId}/Playing/{command}.
// Validates {command} against the PlaystateCommand enum (400 if invalid),
// session & auth; enqueues/broadcasts a Playstate WS frame; returns 204.
func (h *Handler) handleP3SendPlaystateCommand(w http.ResponseWriter, r *http.Request, sessionID, command string) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	if _, ok := p31PlaystateCommands[command]; !ok {
		writeWireValidationProblem(w, "command", "Invalid PlaystateCommand.")
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	target := h.p31MatchSession(sessionID, u)
	if !h.p31AuthorizeSessionTarget(w, target, u) {
		return
	}

	q := r.URL.Query()
	req := &p31PlaystateRequest{Command: command}
	if raw := queryAny(q, "controllingUserId", "ControllingUserId"); raw != "" {
		req.ControllingUserId = raw
	}
	if raw := queryAny(q, "seekPositionTicks", "SeekPositionTicks"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
			req.SeekPositionTicks = &v
		}
	}

	key := p31SessionKey(target)
	p31EnqueueCommand(key, "Playstate", req)
	h.p31PushPlaystate(target, req)
	w.WriteHeader(http.StatusNoContent)
}

// handleP3SendSystemCommand serves POST /Sessions/{sessionId}/System/{command}.
// Admin only. Accepts valid GeneralCommandType; validates session exists;
// returns 204. Server restart/shutdown are anti-goals (no-op).
func (h *Handler) handleP3SendSystemCommand(w http.ResponseWriter, r *http.Request, sessionID, command string) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	if _, ok := p31SystemCommands[command]; !ok {
		if _, ok := p14aGeneralCommandTypes[command]; !ok {
			writeWireValidationProblem(w, "command", "Invalid GeneralCommandType.")
			return
		}
	}
	target := h.p31MatchSession(sessionID, u)
	if target == nil {
		writeWireNotFoundProblem(w)
		return
	}
	// Server restart/shutdown are anti-goals: accept and no-op.
	w.WriteHeader(http.StatusNoContent)
}

// handleP3AddUserToSession serves POST /Sessions/{sessionId}/User/{userId}.
// Validates target session & target user exist (404 if missing) and caller is
// admin or session owner (403 otherwise); adds {userId} to the bounded
// additionalUsers set (max 16/session); returns 204.
func (h *Handler) handleP3AddUserToSession(w http.ResponseWriter, r *http.Request, sessionID, userID string) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	target := h.p31MatchSession(sessionID, u)
	if !h.p31AuthorizeSessionTarget(w, target, u) {
		return
	}
	// Validate the target user exists.
	targetUser, err := h.store.GetUserByID(userID)
	if err != nil || targetUser == nil {
		writeWireNotFoundProblem(w)
		return
	}
	p31AddAdditionalUser(p31SessionKey(target), targetUser.ID)
	w.WriteHeader(http.StatusNoContent)
}

// handleP3RemoveUserFromSession serves DELETE /Sessions/{sessionId}/User/{userId}.
// Validates session & auth; removes {userId} from the additionalUsers set;
// returns 204.
func (h *Handler) handleP3RemoveUserFromSession(w http.ResponseWriter, r *http.Request, sessionID, userID string) {
	if r.Method != http.MethodDelete {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	target := h.p31MatchSession(sessionID, u)
	if !h.p31AuthorizeSessionTarget(w, target, u) {
		return
	}
	p31RemoveAdditionalUser(p31SessionKey(target), userID)
	w.WriteHeader(http.StatusNoContent)
}

// handleP3DisplayContent serves POST /Sessions/{sessionId}/Viewing.
// Parses query params (itemType, itemId, itemName), validates session & auth,
// updates viewing state & broadcasts a GeneralCommand (DisplayContent);
// returns 204.
func (h *Handler) handleP3DisplayContent(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	target := h.p31MatchSession(sessionID, u)
	if !h.p31AuthorizeSessionTarget(w, target, u) {
		return
	}

	q := r.URL.Query()
	itemType := queryAny(q, "itemType", "ItemType")
	itemID := queryAny(q, "itemId", "ItemId")
	itemName := queryAny(q, "itemName", "ItemName")

	cmd := &p31GeneralCommand{
		Name: "DisplayContent",
		Arguments: map[string]string{
			"ItemType": itemType,
			"ItemId":   itemID,
			"ItemName": itemName,
		},
	}
	key := p31SessionKey(target)
	p31EnqueueCommand(key, "GeneralCommand", cmd)
	h.p31PushGeneralCommand(target, cmd)
	w.WriteHeader(http.StatusNoContent)
}

// routeP3SessionRemote is the integrator hook for the nine P3-1 routes. It
// returns false for unrelated paths and methods so the main router can continue.
// The integrator calls this from the authenticated portion of the main router
// in handlers.go (after auth context is resolved).
func (h *Handler) routeP3SessionRemote(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	if len(lowSegs) < 3 || lowSegs[0] != "sessions" {
		return false
	}
	sessionID := segs[1]

	// POST /Sessions/{sessionId}/Command
	if len(lowSegs) == 3 && lowSegs[2] == "command" && r.Method == http.MethodPost {
		h.handleP3SendFullGeneralCommand(w, r, sessionID)
		return true
	}
	// POST /Sessions/{sessionId}/Command/{command}
	if len(lowSegs) == 4 && lowSegs[2] == "command" && r.Method == http.MethodPost {
		h.handleP3SendGeneralCommand(w, r, sessionID, segs[3])
		return true
	}
	// POST /Sessions/{sessionId}/Message
	if len(lowSegs) == 3 && lowSegs[2] == "message" && r.Method == http.MethodPost {
		h.handleP3SendMessageCommand(w, r, sessionID)
		return true
	}
	// POST /Sessions/{sessionId}/Playing
	if len(lowSegs) == 3 && lowSegs[2] == "playing" && r.Method == http.MethodPost {
		h.handleP3Play(w, r, sessionID)
		return true
	}
	// POST /Sessions/{sessionId}/Playing/{command}
	if len(lowSegs) == 4 && lowSegs[2] == "playing" && r.Method == http.MethodPost {
		h.handleP3SendPlaystateCommand(w, r, sessionID, segs[3])
		return true
	}
	// POST /Sessions/{sessionId}/System/{command}
	if len(lowSegs) == 4 && lowSegs[2] == "system" && r.Method == http.MethodPost {
		h.handleP3SendSystemCommand(w, r, sessionID, segs[3])
		return true
	}
	// POST /Sessions/{sessionId}/User/{userId}
	if len(lowSegs) == 4 && lowSegs[2] == "user" && r.Method == http.MethodPost {
		h.handleP3AddUserToSession(w, r, sessionID, segs[3])
		return true
	}
	// DELETE /Sessions/{sessionId}/User/{userId}
	if len(lowSegs) == 4 && lowSegs[2] == "user" && r.Method == http.MethodDelete {
		h.handleP3RemoveUserFromSession(w, r, sessionID, segs[3])
		return true
	}
	// POST /Sessions/{sessionId}/Viewing
	if len(lowSegs) == 3 && lowSegs[2] == "viewing" && r.Method == http.MethodPost {
		h.handleP3DisplayContent(w, r, sessionID)
		return true
	}
	return false
}
