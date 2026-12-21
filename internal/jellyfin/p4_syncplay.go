package jellyfin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// P4-1 is deliberately slice-local. The parent router calls routeP4SyncPlay
// from its authenticated section; this file owns no router or configuration
// state and adds no workers, timers, persistence, or dependencies.
const (
	p4SyncPlayMaxBodyBytes      = 64 * 1024
	p4SyncPlayMaxRooms          = 32
	p4SyncPlayMaxParticipants   = 32
	p4SyncPlayMaxQueueItems     = 256
	p4SyncPlayMaxIDBytes        = 256
	p4SyncPlayMaxIdentityBytes  = 256
	p4SyncPlayMaxGroupNameUTF16 = 200
	p4SyncPlayIdleTTL           = 30 * time.Minute
)

var (
	errP4SyncPlayBody      = errors.New("invalid SyncPlay request body")
	errP4SyncPlayNotFound  = errors.New("SyncPlay group not found")
	errP4SyncPlayForbidden = errors.New("SyncPlay group membership required")
	errP4SyncPlayCapacity  = errors.New("SyncPlay group capacity reached")
)

// GroupInfoDto matches MediaBrowser.Model.SyncPlay.GroupInfoDto.
type GroupInfoDto struct {
	GroupId       string   `json:"GroupId"`
	GroupName     string   `json:"GroupName"`
	State         string   `json:"State"`
	Participants  []string `json:"Participants"`
	LastUpdatedAt string   `json:"LastUpdatedAt"`
}

// SyncPlayQueueItem matches MediaBrowser.Model.SyncPlay.SyncPlayQueueItem.
type SyncPlayQueueItem struct {
	ItemId         string `json:"ItemId"`
	PlaylistItemId string `json:"PlaylistItemId"`
}

// The request DTOs below intentionally use the contract's PascalCase JSON
// names. IDs remain opaque strings here; the in-memory slice does not require
// a library lookup or a database write.
type NewGroupRequestDto struct {
	GroupName string `json:"GroupName"`
}

type JoinGroupRequestDto struct {
	GroupId string `json:"GroupId"`
}

type ReadyRequestDto struct {
	When           string `json:"When"`
	PositionTicks  int64  `json:"PositionTicks"`
	IsPlaying      bool   `json:"IsPlaying"`
	PlaylistItemId string `json:"PlaylistItemId"`
}

type BufferRequestDto struct {
	When           string `json:"When"`
	PositionTicks  int64  `json:"PositionTicks"`
	IsPlaying      bool   `json:"IsPlaying"`
	PlaylistItemId string `json:"PlaylistItemId"`
}

type PingRequestDto struct {
	Ping int64 `json:"Ping"`
}

type SeekRequestDto struct {
	PositionTicks int64 `json:"PositionTicks"`
}

type NextItemRequestDto struct {
	PlaylistItemId string `json:"PlaylistItemId"`
}

type PreviousItemRequestDto struct {
	PlaylistItemId string `json:"PlaylistItemId"`
}

type SetPlaylistItemRequestDto struct {
	PlaylistItemId string `json:"PlaylistItemId"`
}

type QueueRequestDto struct {
	ItemIds []string `json:"ItemIds"`
	Mode    string   `json:"Mode"`
}

type RemoveFromPlaylistRequestDto struct {
	PlaylistItemIds  []string `json:"PlaylistItemIds"`
	ClearPlaylist    bool     `json:"ClearPlaylist"`
	ClearPlayingItem bool     `json:"ClearPlayingItem"`
}

type MovePlaylistItemRequestDto struct {
	PlaylistItemId string `json:"PlaylistItemId"`
	NewIndex       int    `json:"NewIndex"`
}

type PlayRequestDto struct {
	PlayingQueue        []string `json:"PlayingQueue"`
	PlayingItemPosition int      `json:"PlayingItemPosition"`
	StartPositionTicks  int64    `json:"StartPositionTicks"`
}

type SetRepeatModeRequestDto struct {
	Mode string `json:"Mode"`
}

type SetShuffleModeRequestDto struct {
	Mode string `json:"Mode"`
}

type IgnoreWaitRequestDto struct {
	IgnoreWait bool `json:"IgnoreWait"`
}

// GroupUpdate and its data payloads are the Data portion of a
// SyncPlayGroupUpdate WebSocket envelope.
type GroupUpdate struct {
	GroupId string `json:"GroupId"`
	Type    string `json:"Type"`
	Data    any    `json:"Data"`
}

type GroupStateUpdate struct {
	State  string `json:"State"`
	Reason string `json:"Reason"`
}

type PlayQueueUpdate struct {
	Reason             string              `json:"Reason"`
	LastUpdate         string              `json:"LastUpdate"`
	Playlist           []SyncPlayQueueItem `json:"Playlist"`
	PlayingItemIndex   int                 `json:"PlayingItemIndex"`
	StartPositionTicks int64               `json:"StartPositionTicks"`
	IsPlaying          bool                `json:"IsPlaying"`
	ShuffleMode        string              `json:"ShuffleMode"`
	RepeatMode         string              `json:"RepeatMode"`
}

// SendCommand is the Data portion of a SyncPlayCommand WebSocket envelope.
type SendCommand struct {
	Command        string `json:"Command"`
	EmittedAt      string `json:"EmittedAt"`
	GroupId        string `json:"GroupId"`
	PlaylistItemId string `json:"PlaylistItemId"`
	PositionTicks  *int64 `json:"PositionTicks,omitempty"`
	When           string `json:"When"`
}

const (
	p4StateIdle    = "Idle"
	p4StateWaiting = "Waiting"
	p4StatePaused  = "Paused"
	p4StatePlaying = "Playing"

	p4RepeatOne  = "RepeatOne"
	p4RepeatAll  = "RepeatAll"
	p4RepeatNone = "RepeatNone"

	p4ShuffleSorted  = "Sorted"
	p4ShuffleShuffle = "Shuffle"

	p4QueueModeQueue     = "Queue"
	p4QueueModeQueueNext = "QueueNext"
)

type p4SyncPlayParticipant struct {
	userID        string
	username      string
	ping          int64
	ignoreWait    bool
	ready         bool
	buffering     bool
	isPlaying     bool
	positionTicks int64
}

// p4SyncPlayQueueEntry keeps playlist IDs numeric in retained state. The
// public DTO is rendered at the WebSocket boundary, avoiding a second string
// allocation for every queued item.
type p4SyncPlayQueueEntry struct {
	itemID     string
	playlistID uint64
}

type p4SyncPlayRoom struct {
	id              string
	name            string
	state           string
	ownerSession    string
	participants    map[string]*p4SyncPlayParticipant
	queue           []p4SyncPlayQueueEntry
	playingIndex    int
	positionTicks   int64
	repeatMode      string
	shuffleMode     string
	lastUpdated     time.Time
	lastActivity    time.Time
	lastQueueChange time.Time
}

type p4SyncPlayManager struct {
	mu       sync.Mutex
	rooms    map[string]*p4SyncPlayRoom
	sessions map[string]string
}

// Handler's layout is owned by the shared router slice. Keep the slice-local
// manager registry keyed by Handler so independent servers and tests never
// share rooms. Each manager's rooms and sessions have the hard caps above;
// expired rooms are removed on the next state access.
var p4SyncPlayManagers sync.Map

func p4SyncPlayManagerFor(h *Handler) *p4SyncPlayManager {
	if value, ok := p4SyncPlayManagers.Load(h); ok {
		return value.(*p4SyncPlayManager)
	}
	candidate := &p4SyncPlayManager{
		rooms:    make(map[string]*p4SyncPlayRoom),
		sessions: make(map[string]string),
	}
	value, _ := p4SyncPlayManagers.LoadOrStore(h, candidate)
	return value.(*p4SyncPlayManager)
}

type p4SyncPlayCaller struct {
	key             string
	userID          string
	username        string
	syncPlayAccess  string
	identityTooLong bool
}

func p4SyncPlayCallerFromRequest(r *http.Request) (p4SyncPlayCaller, bool) {
	u := currentUser(r)
	if u == nil || (strings.TrimSpace(u.ID) == "" && strings.TrimSpace(u.Username) == "") {
		return p4SyncPlayCaller{}, false
	}
	userID := strings.TrimSpace(u.ID)
	if userID == "" {
		userID = strings.TrimSpace(u.Username)
	}
	username := strings.TrimSpace(u.Username)
	if username == "" {
		username = userID
	}

	var token, deviceID, sessionUsername string
	if s := currentSession(r); s != nil {
		token = strings.TrimSpace(s.Token)
		deviceID = strings.TrimSpace(s.DeviceID)
		sessionUsername = strings.TrimSpace(s.Username)
	}
	if meta, ok := r.Context().Value(ctxClientMetaKey).(ClientMeta); ok {
		if token == "" {
			token = strings.TrimSpace(meta.Token)
		}
		if deviceID == "" {
			deviceID = strings.TrimSpace(meta.DeviceID)
		}
	}
	cm := ParseMediaBrowserAuth(r)
	if token == "" {
		token = strings.TrimSpace(cm.Token)
	}
	if deviceID == "" {
		deviceID = strings.TrimSpace(cm.DeviceID)
	}
	if username == "" || username == userID {
		if sessionUsername != "" {
			username = sessionUsername
		}
	}

	// Include the user ID in the key so two manually constructed sessions with
	// the same token cannot impersonate one another. Hash the identity before
	// retaining it: tokens and device IDs stay fixed-size and are never exposed
	// in GroupInfoDto.
	prefix := userID + "\x00"
	identity := "user"
	if token != "" {
		identity = "token:" + token
	} else if deviceID != "" {
		identity = "device:" + deviceID
	}
	key := store.DeterministicID("p4-syncplay-session\x00" + prefix + identity)
	return p4SyncPlayCaller{
		key:             key,
		userID:          userID,
		username:        username,
		syncPlayAccess:  u.Policy.SyncPlayAccess,
		identityTooLong: len(userID) > p4SyncPlayMaxIdentityBytes || len(username) > p4SyncPlayMaxIdentityBytes,
	}, true
}

func p4SyncPlayAccessAllowed(access string, create bool) bool {
	switch strings.ToLower(strings.TrimSpace(access)) {
	case "", "createandjoingroups":
		return true
	case "joingroups":
		return !create
	case "none":
		return false
	default:
		// Unknown future policy values fail closed for creation, while retaining
		// join compatibility with older clients.
		return !create
	}
}

func p4SyncPlayRequireCaller(w http.ResponseWriter, r *http.Request, create bool) (p4SyncPlayCaller, bool) {
	caller, ok := p4SyncPlayCallerFromRequest(r)
	if !ok {
		writeAuthChallenge(w)
		return p4SyncPlayCaller{}, false
	}
	if caller.identityTooLong {
		writeWireException(w, wireExceptionArgument)
		return p4SyncPlayCaller{}, false
	}
	if !p4SyncPlayAccessAllowed(caller.syncPlayAccess, create) {
		writeAuthorizationDenied(w)
		return p4SyncPlayCaller{}, false
	}
	return caller, true
}

func p4SyncPlayWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errP4SyncPlayNotFound):
		writeWireException(w, wireExceptionResourceNotFound)
	case errors.Is(err, errP4SyncPlayForbidden):
		writeAuthorizationDenied(w)
	default:
		writeWireException(w, wireExceptionArgument)
	}
}

// p4SyncPlayDecodeBody reads maxBytes+1 so an oversized body is rejected rather
// than silently truncated into a different valid JSON document.
func p4SyncPlayDecodeBody(r *http.Request, dst any) error {
	if r.Body == nil {
		return errP4SyncPlayBody
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, p4SyncPlayMaxBodyBytes+1))
	if err != nil || len(raw) > p4SyncPlayMaxBodyBytes {
		return errP4SyncPlayBody
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errP4SyncPlayBody
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return errP4SyncPlayBody
	}
	return nil
}

func p4SyncPlayDecodeOrWrite(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := p4SyncPlayDecodeBody(r, dst); err != nil {
		p4SyncPlayWriteError(w, err)
		return false
	}
	return true
}

// p4SyncPlayDiscardBody applies the same wire limit to endpoints that do not
// have a JSON DTO. Their bodies are intentionally ignored after the bound is
// checked, including chunked requests with no Content-Length.
func p4SyncPlayDiscardBody(w http.ResponseWriter, r *http.Request) bool {
	if r.Body == nil {
		return true
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, p4SyncPlayMaxBodyBytes+1))
	if err != nil || len(raw) > p4SyncPlayMaxBodyBytes {
		p4SyncPlayWriteError(w, errP4SyncPlayBody)
		return false
	}
	return true
}

func p4SyncPlayNormalizeID(id string) string { return store.NormalizeID(id) }

func p4SyncPlayNewPlaylistID() uint64 {
	raw := store.NewRandomID()
	value, err := strconv.ParseUint(raw[len(raw)-16:], 16, 64)
	if err != nil {
		return uint64(time.Now().UnixNano())
	}
	return value
}

func p4SyncPlayPlaylistIDValue(id string) (uint64, bool) {
	normalized := p4SyncPlayNormalizeID(id)
	if normalized == "" || len(normalized) > 32 {
		return 0, false
	}
	value, err := strconv.ParseUint(normalized, 16, 64)
	return value, err == nil
}

func p4SyncPlayFormatPlaylistID(value uint64) string {
	raw := strconv.FormatUint(value, 16)
	if len(raw) < 32 {
		raw = strings.Repeat("0", 32-len(raw)) + raw
	}
	return raw
}

func p4SyncPlayValidID(id string, required bool) error {
	id = strings.TrimSpace(id)
	if required && id == "" {
		return errP4SyncPlayBody
	}
	if len(id) > p4SyncPlayMaxIDBytes {
		return errP4SyncPlayBody
	}
	return nil
}

func p4SyncPlayUTF16Len(value string) int {
	n := 0
	for _, r := range value {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func p4SyncPlayFormatTime(value time.Time) string {
	return value.UTC().Format("2006-01-02T15:04:05.0000000Z")
}

func p4SyncPlayTouch(room *p4SyncPlayRoom, now time.Time) {
	room.lastUpdated = now
	room.lastActivity = now
}

func (m *p4SyncPlayManager) evictIdleLocked(now time.Time) {
	for id, room := range m.rooms {
		if now.Sub(room.lastUpdated) < p4SyncPlayIdleTTL {
			continue
		}
		delete(m.rooms, id)
		for sessionKey, roomID := range m.sessions {
			if roomID == id {
				delete(m.sessions, sessionKey)
			}
		}
	}
}

func (m *p4SyncPlayManager) roomForCallerLocked(caller p4SyncPlayCaller) (*p4SyncPlayRoom, error) {
	roomID, ok := m.sessions[caller.key]
	if !ok {
		if len(m.rooms) == 0 {
			return nil, errP4SyncPlayNotFound
		}
		return nil, errP4SyncPlayForbidden
	}
	room := m.rooms[roomID]
	if room == nil {
		delete(m.sessions, caller.key)
		return nil, errP4SyncPlayNotFound
	}
	if _, ok := room.participants[caller.key]; !ok {
		delete(m.sessions, caller.key)
		return nil, errP4SyncPlayForbidden
	}
	return room, nil
}

func (m *p4SyncPlayManager) leaveLocked(caller p4SyncPlayCaller, now time.Time) []p4SyncPlayEvent {
	roomID, ok := m.sessions[caller.key]
	if !ok {
		return nil
	}
	room := m.rooms[roomID]
	if room == nil {
		delete(m.sessions, caller.key)
		return nil
	}
	remaining := p4SyncPlayUserIDs(room)
	delete(room.participants, caller.key)
	delete(m.sessions, caller.key)
	room.lastUpdated = now
	if len(room.participants) == 0 {
		delete(m.rooms, roomID)
	}
	return []p4SyncPlayEvent{
		p4SyncPlayGroupEvent(room.id, "GroupLeft", room.id, []string{caller.userID}),
		p4SyncPlayGroupEvent(room.id, "UserLeft", caller.username, remaining),
	}
}

func (m *p4SyncPlayManager) addParticipantLocked(room *p4SyncPlayRoom, caller p4SyncPlayCaller, now time.Time) error {
	if _, exists := room.participants[caller.key]; !exists {
		if len(room.participants) >= p4SyncPlayMaxParticipants {
			return errP4SyncPlayCapacity
		}
		room.participants[caller.key] = &p4SyncPlayParticipant{
			userID:   caller.userID,
			username: caller.username,
		}
	} else {
		participant := room.participants[caller.key]
		participant.userID = caller.userID
		participant.username = caller.username
	}
	m.sessions[caller.key] = room.id
	p4SyncPlayTouch(room, now)
	return nil
}

func p4SyncPlayUserIDs(room *p4SyncPlayRoom) []string {
	seen := make(map[string]struct{}, len(room.participants))
	for _, participant := range room.participants {
		if participant.userID != "" {
			seen[participant.userID] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func p4SyncPlayUserIDsExceptSession(room *p4SyncPlayRoom, sessionKey string) []string {
	seen := make(map[string]struct{}, len(room.participants))
	for key, participant := range room.participants {
		if key != sessionKey && participant.userID != "" {
			seen[participant.userID] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (room *p4SyncPlayRoom) info() GroupInfoDto {
	seen := make(map[string]struct{}, len(room.participants))
	for _, participant := range room.participants {
		name := participant.username
		if name == "" {
			name = participant.userID
		}
		if name != "" {
			seen[name] = struct{}{}
		}
	}
	participants := make([]string, 0, len(seen))
	for name := range seen {
		participants = append(participants, name)
	}
	sort.Strings(participants)
	return GroupInfoDto{
		GroupId:       room.id,
		GroupName:     room.name,
		State:         room.state,
		Participants:  participants,
		LastUpdatedAt: p4SyncPlayFormatTime(room.lastUpdated),
	}
}

type p4SyncPlayEvent struct {
	messageType string
	recipients  []string
	data        any
}

func p4SyncPlayGroupEvent(groupID, updateType string, data any, recipients []string) p4SyncPlayEvent {
	return p4SyncPlayEvent{
		messageType: "SyncPlayGroupUpdate",
		recipients:  append([]string(nil), recipients...),
		data: GroupUpdate{
			GroupId: groupID,
			Type:    updateType,
			Data:    data,
		},
	}
}

func p4SyncPlayStateEvent(room *p4SyncPlayRoom, reason string) p4SyncPlayEvent {
	return p4SyncPlayGroupEvent(room.id, "StateUpdate", GroupStateUpdate{
		State:  room.state,
		Reason: reason,
	}, p4SyncPlayUserIDs(room))
}

func (room *p4SyncPlayRoom) queueIndex(playlistItemID string) int {
	want, ok := p4SyncPlayPlaylistIDValue(playlistItemID)
	if !ok {
		return -1
	}
	for i := range room.queue {
		if room.queue[i].playlistID == want {
			return i
		}
	}
	return -1
}

func (room *p4SyncPlayRoom) currentPlaylistItemID() string {
	if room.playingIndex < 0 || room.playingIndex >= len(room.queue) {
		return ""
	}
	return p4SyncPlayFormatPlaylistID(room.queue[room.playingIndex].playlistID)
}

func p4SyncPlayQueueEvent(room *p4SyncPlayRoom, reason string) p4SyncPlayEvent {
	playlist := make([]SyncPlayQueueItem, len(room.queue))
	for i, item := range room.queue {
		playlist[i] = SyncPlayQueueItem{
			ItemId:         item.itemID,
			PlaylistItemId: p4SyncPlayFormatPlaylistID(item.playlistID),
		}
	}
	lastUpdate := room.lastQueueChange
	if lastUpdate.IsZero() {
		lastUpdate = room.lastUpdated
	}
	repeatMode := room.repeatMode
	if repeatMode == "" {
		repeatMode = p4RepeatNone
	}
	shuffleMode := room.shuffleMode
	if shuffleMode == "" {
		shuffleMode = p4ShuffleSorted
	}
	return p4SyncPlayGroupEvent(room.id, "PlayQueue", PlayQueueUpdate{
		Reason:             reason,
		LastUpdate:         p4SyncPlayFormatTime(lastUpdate),
		Playlist:           playlist,
		PlayingItemIndex:   room.playingIndex,
		StartPositionTicks: room.positionTicks,
		IsPlaying:          room.state == p4StatePlaying,
		ShuffleMode:        shuffleMode,
		RepeatMode:         repeatMode,
	}, p4SyncPlayUserIDs(room))
}

func p4SyncPlayCommandEvent(room *p4SyncPlayRoom, command string, now time.Time) p4SyncPlayEvent {
	position := room.positionTicks
	when := room.lastActivity
	if when.IsZero() {
		when = now
	}
	return p4SyncPlayEvent{
		messageType: "SyncPlayCommand",
		recipients:  p4SyncPlayUserIDs(room),
		data: SendCommand{
			Command:        command,
			EmittedAt:      p4SyncPlayFormatTime(now),
			GroupId:        room.id,
			PlaylistItemId: room.currentPlaylistItemID(),
			PositionTicks:  &position,
			When:           p4SyncPlayFormatTime(when),
		},
	}
}

// p4SyncPlayBroadcast encodes and enqueues each event without holding the room
// lock. WSHub.enqueue is non-blocking, so a slow socket cannot stall HTTP.
func (h *Handler) p4SyncPlayBroadcast(events []p4SyncPlayEvent) {
	if h == nil || h.ws == nil || len(events) == 0 {
		return
	}
	clients := h.ws.snapshotClients()
	for _, event := range events {
		if len(event.recipients) == 0 {
			continue
		}
		frame := wsEncodeMessage(event.messageType, event.data)
		if frame == nil {
			continue
		}
		allowed := make(map[string]struct{}, len(event.recipients))
		for _, id := range event.recipients {
			allowed[id] = struct{}{}
		}
		for _, client := range clients {
			if _, ok := allowed[client.userID]; ok {
				client.enqueue(frame)
			}
		}
	}
}

// p4SyncPlayMutate runs one room mutation under the manager mutex and sends
// only copied event payloads after unlocking.
func (h *Handler) p4SyncPlayMutate(w http.ResponseWriter, caller p4SyncPlayCaller, fn func(*p4SyncPlayManager, *p4SyncPlayRoom, time.Time) ([]p4SyncPlayEvent, error)) {
	manager := p4SyncPlayManagerFor(h)
	now := h.nowTime()
	manager.mu.Lock()
	manager.evictIdleLocked(now)
	room, err := manager.roomForCallerLocked(caller)
	var events []p4SyncPlayEvent
	if err == nil {
		events, err = fn(manager, room, now)
	}
	manager.mu.Unlock()
	if err != nil {
		p4SyncPlayWriteError(w, err)
		return
	}
	h.p4SyncPlayBroadcast(events)
	w.WriteHeader(http.StatusNoContent)
}

func p4SyncPlayRefreshState(room *p4SyncPlayRoom) {
	if room.state == p4StateIdle && room.playingIndex < 0 {
		return
	}
	waiting := false
	playing := false
	for _, participant := range room.participants {
		if participant.ignoreWait {
			continue
		}
		if participant.buffering || !participant.ready {
			waiting = true
		}
		if participant.isPlaying {
			playing = true
		}
	}
	if waiting {
		room.state = p4StateWaiting
	} else if playing {
		room.state = p4StatePlaying
	} else {
		room.state = p4StatePaused
	}
}

func p4SyncPlayPrepareQueue(ids []string, limit int) ([]p4SyncPlayQueueEntry, error) {
	if limit <= 0 || len(ids) == 0 {
		return []p4SyncPlayQueueEntry{}, nil
	}
	if len(ids) > limit {
		ids = ids[:limit]
	}
	out := make([]p4SyncPlayQueueEntry, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if err := p4SyncPlayValidID(id, true); err != nil {
			return nil, err
		}
		out = append(out, p4SyncPlayQueueEntry{itemID: id, playlistID: p4SyncPlayNewPlaylistID()})
	}
	return out, nil
}

func p4SyncPlayInsertQueue(queue []p4SyncPlayQueueEntry, at int, items []p4SyncPlayQueueEntry) []p4SyncPlayQueueEntry {
	if len(items) == 0 {
		return queue
	}
	oldLen := len(queue)
	queue = append(queue, make([]p4SyncPlayQueueEntry, len(items))...)
	copy(queue[at+len(items):], queue[at:oldLen])
	copy(queue[at:at+len(items)], items)
	return queue
}

func p4SyncPlayNormalizeRepeatMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "repeatone":
		return p4RepeatOne, true
	case "repeatall":
		return p4RepeatAll, true
	case "repeatnone":
		return p4RepeatNone, true
	default:
		return "", false
	}
}

func p4SyncPlayNormalizeShuffleMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "sorted":
		return p4ShuffleSorted, true
	case "shuffle":
		return p4ShuffleShuffle, true
	default:
		return "", false
	}
}

func p4SyncPlayNormalizeQueueMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "queue":
		return p4QueueModeQueue, true
	case "queuenext":
		return p4QueueModeQueueNext, true
	default:
		return "", false
	}
}

// routeP4SyncPlay dispatches the 21 SyncPlay operations. It returns false for
// non-SyncPlay paths so the parent router can continue normally.
func (h *Handler) routeP4SyncPlay(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	_ = segs
	trimmed := strings.TrimRight(lowerTrim, "/")
	if trimmed == "" && len(lowSegs) > 0 {
		trimmed = "/" + strings.Join(lowSegs, "/")
	}
	parts := splitPath(strings.ToLower(trimmed))
	if len(parts) == 3 && (parts[0] == "jellyfin" || parts[0] == "emby") {
		parts = parts[1:]
	}
	if len(parts) != 2 || parts[0] != "syncplay" {
		return false
	}
	operation := parts[1]
	switch operation {
	case "list", "new", "join", "leave", "ready", "buffering", "ping", "pause", "unpause", "stop", "seek", "nextitem", "previousitem", "setplaylistitem", "queue", "removefromplaylist", "moveplaylistitem", "setnewqueue", "setrepeatmode", "setshufflemode", "setignorewait":
	default:
		return false
	}
	if operation == "list" {
		if r.Method != http.MethodGet {
			writeWireException(w, wireExceptionMethodNotAllowed)
			return true
		}
		if !p4SyncPlayDiscardBody(w, r) {
			return true
		}
		h.handleP4SyncPlayList(w, r)
		return true
	}
	if r.Method != http.MethodPost {
		writeWireException(w, wireExceptionMethodNotAllowed)
		return true
	}
	if operation == "leave" || operation == "pause" || operation == "unpause" || operation == "stop" {
		if !p4SyncPlayDiscardBody(w, r) {
			return true
		}
	}
	switch operation {
	case "new":
		h.handleP4SyncPlayNew(w, r)
	case "join":
		h.handleP4SyncPlayJoin(w, r)
	case "leave":
		h.handleP4SyncPlayLeave(w, r)
	case "ready":
		h.handleP4SyncPlayReady(w, r)
	case "buffering":
		h.handleP4SyncPlayBuffering(w, r)
	case "ping":
		h.handleP4SyncPlayPing(w, r)
	case "pause":
		h.handleP4SyncPlayCommand(w, r, "Pause")
	case "unpause":
		h.handleP4SyncPlayCommand(w, r, "Unpause")
	case "stop":
		h.handleP4SyncPlayCommand(w, r, "Stop")
	case "seek":
		h.handleP4SyncPlaySeek(w, r)
	case "nextitem":
		h.handleP4SyncPlayNextItem(w, r)
	case "previousitem":
		h.handleP4SyncPlayPreviousItem(w, r)
	case "setplaylistitem":
		h.handleP4SyncPlaySetPlaylistItem(w, r)
	case "queue":
		h.handleP4SyncPlayQueue(w, r)
	case "removefromplaylist":
		h.handleP4SyncPlayRemoveFromPlaylist(w, r)
	case "moveplaylistitem":
		h.handleP4SyncPlayMovePlaylistItem(w, r)
	case "setnewqueue":
		h.handleP4SyncPlaySetNewQueue(w, r)
	case "setrepeatmode":
		h.handleP4SyncPlaySetRepeatMode(w, r)
	case "setshufflemode":
		h.handleP4SyncPlaySetShuffleMode(w, r)
	case "setignorewait":
		h.handleP4SyncPlaySetIgnoreWait(w, r)
	}
	return true
}

func (h *Handler) handleP4SyncPlayList(w http.ResponseWriter, r *http.Request) {
	if _, ok := p4SyncPlayRequireCaller(w, r, false); !ok {
		return
	}
	manager := p4SyncPlayManagerFor(h)
	now := h.nowTime()
	manager.mu.Lock()
	manager.evictIdleLocked(now)
	groups := make([]GroupInfoDto, 0, len(manager.rooms))
	for _, room := range manager.rooms {
		groups = append(groups, room.info())
	}
	manager.mu.Unlock()
	sort.Slice(groups, func(i, j int) bool { return groups[i].GroupId < groups[j].GroupId })
	writeJSON(w, http.StatusOK, groups)
}

func (h *Handler) handleP4SyncPlayNew(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, true)
	if !ok {
		return
	}
	var body NewGroupRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	if p4SyncPlayUTF16Len(body.GroupName) > p4SyncPlayMaxGroupNameUTF16 {
		p4SyncPlayWriteError(w, errP4SyncPlayBody)
		return
	}
	manager := p4SyncPlayManagerFor(h)
	now := h.nowTime()
	manager.mu.Lock()
	manager.evictIdleLocked(now)
	_, alreadyInRoom := manager.sessions[caller.key]
	if len(manager.rooms) >= p4SyncPlayMaxRooms && !alreadyInRoom {
		manager.mu.Unlock()
		p4SyncPlayWriteError(w, errP4SyncPlayCapacity)
		return
	}
	events := manager.leaveLocked(caller, now)
	var room *p4SyncPlayRoom
	for attempts := 0; attempts < 8; attempts++ {
		id := store.NewRandomID()
		if _, exists := manager.rooms[id]; !exists {
			room = &p4SyncPlayRoom{
				id:              id,
				name:            body.GroupName,
				state:           p4StateIdle,
				ownerSession:    caller.key,
				participants:    make(map[string]*p4SyncPlayParticipant),
				queue:           []p4SyncPlayQueueEntry{},
				playingIndex:    -1,
				repeatMode:      p4RepeatNone,
				shuffleMode:     p4ShuffleSorted,
				lastUpdated:     now,
				lastActivity:    now,
				lastQueueChange: now,
			}
			break
		}
	}
	if room == nil {
		manager.mu.Unlock()
		p4SyncPlayWriteError(w, errP4SyncPlayCapacity)
		return
	}
	manager.rooms[room.id] = room
	if err := manager.addParticipantLocked(room, caller, now); err != nil {
		delete(manager.rooms, room.id)
		manager.mu.Unlock()
		p4SyncPlayWriteError(w, err)
		return
	}
	events = append(events, p4SyncPlayGroupEvent(room.id, "GroupJoined", room.info(), []string{caller.userID}))
	manager.mu.Unlock()
	h.p4SyncPlayBroadcast(events)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP4SyncPlayJoin(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body JoinGroupRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	if err := p4SyncPlayValidID(body.GroupId, true); err != nil {
		p4SyncPlayWriteError(w, err)
		return
	}
	manager := p4SyncPlayManagerFor(h)
	now := h.nowTime()
	manager.mu.Lock()
	manager.evictIdleLocked(now)
	room := manager.rooms[p4SyncPlayNormalizeID(body.GroupId)]
	if room == nil {
		manager.mu.Unlock()
		p4SyncPlayWriteError(w, errP4SyncPlayNotFound)
		return
	}
	oldRoomID, hasOldRoom := manager.sessions[caller.key]
	alreadyMember := hasOldRoom && oldRoomID == room.id
	if !alreadyMember && len(room.participants) >= p4SyncPlayMaxParticipants {
		manager.mu.Unlock()
		p4SyncPlayWriteError(w, errP4SyncPlayCapacity)
		return
	}
	events := []p4SyncPlayEvent{}
	if hasOldRoom && !alreadyMember {
		events = append(events, manager.leaveLocked(caller, now)...)
	}
	if err := manager.addParticipantLocked(room, caller, now); err != nil {
		manager.mu.Unlock()
		p4SyncPlayWriteError(w, err)
		return
	}
	events = append(events,
		p4SyncPlayGroupEvent(room.id, "GroupJoined", room.info(), []string{caller.userID}),
		p4SyncPlayGroupEvent(room.id, "UserJoined", caller.username, p4SyncPlayUserIDsExceptSession(room, caller.key)),
	)
	manager.mu.Unlock()
	h.p4SyncPlayBroadcast(events)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP4SyncPlayLeave(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	manager := p4SyncPlayManagerFor(h)
	now := h.nowTime()
	manager.mu.Lock()
	manager.evictIdleLocked(now)
	events := manager.leaveLocked(caller, now)
	manager.mu.Unlock()
	h.p4SyncPlayBroadcast(events)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP4SyncPlayPing(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body PingRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	manager := p4SyncPlayManagerFor(h)
	now := h.nowTime()
	manager.mu.Lock()
	manager.evictIdleLocked(now)
	if roomID, exists := manager.sessions[caller.key]; exists {
		if room := manager.rooms[roomID]; room != nil {
			if participant := room.participants[caller.key]; participant != nil {
				participant.ping = body.Ping
				p4SyncPlayTouch(room, now)
			}
		}
	}
	manager.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP4SyncPlayCommand(w http.ResponseWriter, r *http.Request, command string) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		switch command {
		case "Pause":
			room.state = p4StatePaused
		case "Unpause":
			room.state = p4StatePlaying
		case "Stop":
			room.state = p4StateIdle
			room.positionTicks = 0
		}
		p4SyncPlayTouch(room, now)
		return []p4SyncPlayEvent{p4SyncPlayCommandEvent(room, command, now)}, nil
	})
}

func (h *Handler) handleP4SyncPlayReady(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body ReadyRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		participant := room.participants[caller.key]
		participant.ready = true
		participant.buffering = false
		participant.isPlaying = body.IsPlaying
		participant.positionTicks = body.PositionTicks
		if participant.positionTicks < 0 {
			participant.positionTicks = 0
		}
		if index := room.queueIndex(body.PlaylistItemId); index >= 0 {
			room.playingIndex = index
			room.positionTicks = participant.positionTicks
		} else if body.PlaylistItemId == "" || len(room.queue) == 0 {
			room.positionTicks = participant.positionTicks
		}
		p4SyncPlayRefreshState(room)
		p4SyncPlayTouch(room, now)
		return []p4SyncPlayEvent{p4SyncPlayStateEvent(room, "Ready")}, nil
	})
}

func (h *Handler) handleP4SyncPlayBuffering(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body BufferRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		participant := room.participants[caller.key]
		participant.ready = false
		participant.buffering = true
		participant.isPlaying = body.IsPlaying
		participant.positionTicks = body.PositionTicks
		if participant.positionTicks < 0 {
			participant.positionTicks = 0
		}
		if index := room.queueIndex(body.PlaylistItemId); index >= 0 {
			room.playingIndex = index
			room.positionTicks = participant.positionTicks
		} else if body.PlaylistItemId == "" || len(room.queue) == 0 {
			room.positionTicks = participant.positionTicks
		}
		p4SyncPlayRefreshState(room)
		p4SyncPlayTouch(room, now)
		return []p4SyncPlayEvent{p4SyncPlayStateEvent(room, "Buffer")}, nil
	})
}

func (h *Handler) handleP4SyncPlaySeek(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body SeekRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		room.positionTicks = body.PositionTicks
		if room.positionTicks < 0 {
			room.positionTicks = 0
		}
		p4SyncPlayTouch(room, now)
		return []p4SyncPlayEvent{p4SyncPlayCommandEvent(room, "Seek", now)}, nil
	})
}

func (h *Handler) handleP4SyncPlayNextItem(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body NextItemRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		if len(room.queue) == 0 {
			return nil, nil
		}
		if index := room.queueIndex(body.PlaylistItemId); index >= 0 {
			room.playingIndex = index
		}
		if room.repeatMode == p4RepeatOne {
			p4SyncPlayTouch(room, now)
			room.lastQueueChange = now
			return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "NextItem")}, nil
		}
		if room.playingIndex < 0 {
			room.playingIndex = 0
		} else {
			next := room.playingIndex + 1
			if next >= len(room.queue) {
				if room.repeatMode != p4RepeatAll {
					return nil, nil
				}
				next = 0
			}
			room.playingIndex = next
		}
		room.positionTicks = 0
		p4SyncPlayTouch(room, now)
		room.lastQueueChange = now
		return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "NextItem")}, nil
	})
}

func (h *Handler) handleP4SyncPlayPreviousItem(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body PreviousItemRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		if len(room.queue) == 0 {
			return nil, nil
		}
		if index := room.queueIndex(body.PlaylistItemId); index >= 0 {
			room.playingIndex = index
		}
		if room.repeatMode == p4RepeatOne {
			p4SyncPlayTouch(room, now)
			room.lastQueueChange = now
			return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "PreviousItem")}, nil
		}
		if room.playingIndex <= 0 {
			if room.repeatMode != p4RepeatAll {
				room.playingIndex = 0
				return nil, nil
			}
			room.playingIndex = len(room.queue) - 1
		} else {
			room.playingIndex--
		}
		room.positionTicks = 0
		p4SyncPlayTouch(room, now)
		room.lastQueueChange = now
		return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "PreviousItem")}, nil
	})
}

func (h *Handler) handleP4SyncPlaySetPlaylistItem(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body SetPlaylistItemRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	if err := p4SyncPlayValidID(body.PlaylistItemId, true); err != nil {
		p4SyncPlayWriteError(w, err)
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		index := room.queueIndex(body.PlaylistItemId)
		if index < 0 {
			return nil, nil
		}
		room.playingIndex = index
		room.positionTicks = 0
		p4SyncPlayTouch(room, now)
		room.lastQueueChange = now
		return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "SetCurrentItem")}, nil
	})
}

func (h *Handler) handleP4SyncPlayQueue(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body QueueRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	mode, valid := p4SyncPlayNormalizeQueueMode(body.Mode)
	if !valid {
		p4SyncPlayWriteError(w, errP4SyncPlayBody)
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		if len(body.ItemIds) == 0 || len(room.queue) >= p4SyncPlayMaxQueueItems {
			return nil, nil
		}
		items, err := p4SyncPlayPrepareQueue(body.ItemIds, p4SyncPlayMaxQueueItems-len(room.queue))
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return nil, nil
		}
		at := len(room.queue)
		reason := "Queue"
		if mode == p4QueueModeQueueNext {
			at = room.playingIndex + 1
			if at < 0 || at > len(room.queue) {
				at = 0
			}
			reason = "QueueNext"
		}
		room.queue = p4SyncPlayInsertQueue(room.queue, at, items)
		p4SyncPlayTouch(room, now)
		room.lastQueueChange = now
		return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, reason)}, nil
	})
}

func (h *Handler) handleP4SyncPlayRemoveFromPlaylist(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body RemoveFromPlaylistRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		if body.ClearPlaylist {
			room.queue = []p4SyncPlayQueueEntry{}
			room.playingIndex = -1
			room.positionTicks = 0
			room.state = p4StateIdle
			p4SyncPlayTouch(room, now)
			room.lastQueueChange = now
			return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "RemoveItems")}, nil
		}
		if len(body.PlaylistItemIds) == 0 {
			return nil, nil
		}
		remove := make(map[uint64]struct{}, len(body.PlaylistItemIds))
		for _, id := range body.PlaylistItemIds {
			if err := p4SyncPlayValidID(id, true); err != nil {
				return nil, err
			}
			if value, ok := p4SyncPlayPlaylistIDValue(id); ok {
				remove[value] = struct{}{}
			}
		}
		if len(remove) == 0 {
			return nil, nil
		}
		currentID := room.currentPlaylistItemID()
		oldIndex := room.playingIndex
		queue := make([]p4SyncPlayQueueEntry, 0, len(room.queue))
		for _, item := range room.queue {
			if _, found := remove[item.playlistID]; !found {
				queue = append(queue, item)
			}
		}
		room.queue = queue
		if currentID == "" || room.queueIndex(currentID) < 0 {
			room.playingIndex = -1
			room.positionTicks = 0
		} else {
			room.playingIndex = room.queueIndex(currentID)
		}
		if room.playingIndex < 0 && len(room.queue) > 0 && oldIndex >= 0 {
			room.playingIndex = oldIndex
			if room.playingIndex >= len(room.queue) {
				room.playingIndex = len(room.queue) - 1
			}
		}
		if body.ClearPlayingItem {
			room.playingIndex = -1
			room.positionTicks = 0
		}
		if len(room.queue) == 0 {
			room.state = p4StateIdle
		}
		p4SyncPlayTouch(room, now)
		room.lastQueueChange = now
		return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "RemoveItems")}, nil
	})
}

func (h *Handler) handleP4SyncPlayMovePlaylistItem(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body MovePlaylistItemRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	if err := p4SyncPlayValidID(body.PlaylistItemId, true); err != nil {
		p4SyncPlayWriteError(w, err)
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		oldIndex := room.queueIndex(body.PlaylistItemId)
		if oldIndex < 0 || body.NewIndex < 0 || body.NewIndex >= len(room.queue) {
			return nil, nil
		}
		currentID := room.currentPlaylistItemID()
		item := room.queue[oldIndex]
		room.queue = append(room.queue[:oldIndex], room.queue[oldIndex+1:]...)
		room.queue = p4SyncPlayInsertQueue(room.queue, body.NewIndex, []p4SyncPlayQueueEntry{item})
		if currentID != "" {
			room.playingIndex = room.queueIndex(currentID)
		} else if oldIndex == room.playingIndex {
			room.playingIndex = body.NewIndex
		}
		p4SyncPlayTouch(room, now)
		room.lastQueueChange = now
		return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "MoveItem")}, nil
	})
}

func (h *Handler) handleP4SyncPlaySetNewQueue(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body PlayRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		queue, err := p4SyncPlayPrepareQueue(body.PlayingQueue, p4SyncPlayMaxQueueItems)
		if err != nil {
			return nil, err
		}
		if len(queue) == 0 || body.PlayingItemPosition < 0 || body.PlayingItemPosition >= len(queue) {
			return nil, nil
		}
		room.queue = queue
		room.playingIndex = body.PlayingItemPosition
		room.positionTicks = body.StartPositionTicks
		if room.positionTicks < 0 {
			room.positionTicks = 0
		}
		room.state = p4StateWaiting
		for _, participant := range room.participants {
			participant.ready = false
			participant.buffering = true
		}
		p4SyncPlayTouch(room, now)
		room.lastQueueChange = now
		return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "NewPlaylist")}, nil
	})
}

func (h *Handler) handleP4SyncPlaySetRepeatMode(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body SetRepeatModeRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	mode, valid := p4SyncPlayNormalizeRepeatMode(body.Mode)
	if !valid {
		p4SyncPlayWriteError(w, errP4SyncPlayBody)
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		room.repeatMode = mode
		p4SyncPlayTouch(room, now)
		room.lastQueueChange = now
		return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "RepeatMode")}, nil
	})
}

func (h *Handler) handleP4SyncPlaySetShuffleMode(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body SetShuffleModeRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	mode, valid := p4SyncPlayNormalizeShuffleMode(body.Mode)
	if !valid {
		p4SyncPlayWriteError(w, errP4SyncPlayBody)
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		room.shuffleMode = mode
		p4SyncPlayTouch(room, now)
		room.lastQueueChange = now
		return []p4SyncPlayEvent{p4SyncPlayQueueEvent(room, "ShuffleMode")}, nil
	})
}

func (h *Handler) handleP4SyncPlaySetIgnoreWait(w http.ResponseWriter, r *http.Request) {
	caller, ok := p4SyncPlayRequireCaller(w, r, false)
	if !ok {
		return
	}
	var body IgnoreWaitRequestDto
	if !p4SyncPlayDecodeOrWrite(w, r, &body) {
		return
	}
	h.p4SyncPlayMutate(w, caller, func(_ *p4SyncPlayManager, room *p4SyncPlayRoom, now time.Time) ([]p4SyncPlayEvent, error) {
		participant := room.participants[caller.key]
		participant.ignoreWait = body.IgnoreWait
		p4SyncPlayRefreshState(room)
		p4SyncPlayTouch(room, now)
		return nil, nil
	})
}
