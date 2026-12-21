package jellyfin

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

type p4TestEnv struct {
	h       *Handler
	now     time.Time
	clients []*wsClient
}

func newP4TestEnv(t *testing.T) *p4TestEnv {
	t.Helper()
	env := &p4TestEnv{now: time.Date(2025, 5, 15, 12, 0, 0, 0, time.UTC)}
	env.h = &Handler{ws: NewWSHub()}
	env.h.now = func() time.Time { return env.now }
	t.Cleanup(func() {
		p4SyncPlayManagers.Delete(env.h)
		for _, client := range env.clients {
			close(client.done)
			env.h.ws.remove(client)
		}
	})
	return env
}

func p4TestUser(id, name string) *store.User {
	return &store.User{ID: id, Username: name, EnableRemoteAccess: true}
}

func p4TestRequest(method, target string, user *store.User, token, body string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	session := &store.Session{
		Token:      token,
		UserID:     user.ID,
		Username:   user.Username,
		DeviceID:   "device-" + token,
		CreatedAt:  1,
		LastSeenAt: 1,
	}
	return withAuth(req, user, session, ClientMeta{Token: token, DeviceID: session.DeviceID})
}

func p4TestDo(h *Handler, method, target string, user *store.User, token, body string) (*httptest.ResponseRecorder, bool) {
	req := p4TestRequest(method, target, user, token, body)
	trimmed := strings.TrimRight(req.URL.Path, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	lower := strings.ToLower(trimmed)
	recorder := httptest.NewRecorder()
	handled := h.routeP4SyncPlay(recorder, req, splitPath(trimmed), splitPath(lower), lower)
	return recorder, handled
}

func p4TestInvoke(t *testing.T, h *Handler, method, target string, user *store.User, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder, handled := p4TestDo(h, method, target, user, token, body)
	if !handled {
		t.Fatalf("route not handled: %s %s", method, target)
	}
	return recorder
}

func p4TestStatus(t *testing.T, recorder *httptest.ResponseRecorder, want int) {
	t.Helper()
	if recorder.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", recorder.Code, want, recorder.Body.String())
	}
}

func p4TestList(t *testing.T, env *p4TestEnv, user *store.User, token string) []GroupInfoDto {
	t.Helper()
	recorder := p4TestInvoke(t, env.h, http.MethodGet, "/SyncPlay/List", user, token, "")
	p4TestStatus(t, recorder, http.StatusOK)
	var groups []GroupInfoDto
	if err := json.Unmarshal(recorder.Body.Bytes(), &groups); err != nil {
		t.Fatalf("decode group list: %v; body=%s", err, recorder.Body.String())
	}
	return groups
}

func p4TestCreate(t *testing.T, env *p4TestEnv, user *store.User, token, name string) string {
	t.Helper()
	body := fmt.Sprintf(`{"GroupName":%q}`, name)
	recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/New", user, token, body)
	p4TestStatus(t, recorder, http.StatusNoContent)
	groups := p4TestList(t, env, user, token)
	for _, group := range groups {
		if group.GroupName == name {
			return group.GroupId
		}
	}
	t.Fatalf("created group %q not found in %+v", name, groups)
	return ""
}

type p4TestRoomSnapshot struct {
	state         string
	queue         []SyncPlayQueueItem
	playingIndex  int
	positionTicks int64
	repeatMode    string
	shuffleMode   string
	participants  map[string]p4SyncPlayParticipant
}

func p4TestPublicQueue(entries []p4SyncPlayQueueEntry) []SyncPlayQueueItem {
	queue := make([]SyncPlayQueueItem, len(entries))
	for i, entry := range entries {
		queue[i] = SyncPlayQueueItem{
			ItemId:         entry.itemID,
			PlaylistItemId: p4SyncPlayFormatPlaylistID(entry.playlistID),
		}
	}
	return queue
}

func p4TestRoom(t *testing.T, env *p4TestEnv, groupID string) p4TestRoomSnapshot {
	t.Helper()
	manager := p4SyncPlayManagerFor(env.h)
	manager.mu.Lock()
	defer manager.mu.Unlock()
	for _, room := range manager.rooms {
		if room.id != groupID {
			continue
		}
		snapshot := p4TestRoomSnapshot{
			state:         room.state,
			queue:         p4TestPublicQueue(room.queue),
			playingIndex:  room.playingIndex,
			positionTicks: room.positionTicks,
			repeatMode:    room.repeatMode,
			shuffleMode:   room.shuffleMode,
			participants:  make(map[string]p4SyncPlayParticipant, len(room.participants)),
		}
		for key, participant := range room.participants {
			snapshot.participants[key] = *participant
		}
		return snapshot
	}
	t.Fatalf("room %s not found", groupID)
	return p4TestRoomSnapshot{}
}

func p4TestClient(env *p4TestEnv, userID string) chan []byte {
	client := &wsClient{
		userID: userID,
		send:   make(chan []byte, 128),
		done:   make(chan struct{}),
	}
	env.h.ws.mu.Lock()
	env.h.ws.clients[client] = struct{}{}
	env.h.ws.mu.Unlock()
	env.clients = append(env.clients, client)
	return client.send
}

type p4TestEnvelope struct {
	MessageType string          `json:"MessageType"`
	MessageID   string          `json:"MessageId"`
	Data        json.RawMessage `json:"Data"`
}

func p4TestReadEnvelope(t *testing.T, frames <-chan []byte) p4TestEnvelope {
	t.Helper()
	select {
	case frame := <-frames:
		if len(frame) < 2 {
			t.Fatalf("short WebSocket frame: %x", frame)
		}
		length := int(frame[1] & 0x7f)
		offset := 2
		switch length {
		case 126:
			if len(frame) < 4 {
				t.Fatalf("short extended WebSocket frame: %x", frame)
			}
			length = int(binary.BigEndian.Uint16(frame[2:4]))
			offset = 4
		case 127:
			if len(frame) < 10 {
				t.Fatalf("short extended WebSocket frame: %x", frame)
			}
			length = int(binary.BigEndian.Uint64(frame[2:10]))
			offset = 10
		}
		if length < 0 || offset+length != len(frame) {
			t.Fatalf("invalid WebSocket frame length %d at %d/%d", length, offset, len(frame))
		}
		var envelope p4TestEnvelope
		if err := json.Unmarshal(frame[offset:], &envelope); err != nil {
			t.Fatalf("decode WebSocket envelope: %v; frame=%x", err, frame)
		}
		return envelope
	default:
		t.Fatal("expected a queued WebSocket frame")
	}
	return p4TestEnvelope{}
}

func p4TestGroupUpdate(t *testing.T, envelope p4TestEnvelope) GroupUpdate {
	t.Helper()
	if envelope.MessageType != "SyncPlayGroupUpdate" {
		t.Fatalf("message type = %q, want SyncPlayGroupUpdate", envelope.MessageType)
	}
	var raw struct {
		GroupId string          `json:"GroupId"`
		Type    string          `json:"Type"`
		Data    json.RawMessage `json:"Data"`
	}
	if err := json.Unmarshal(envelope.Data, &raw); err != nil {
		t.Fatalf("decode group update: %v", err)
	}
	return GroupUpdate{GroupId: raw.GroupId, Type: raw.Type, Data: raw.Data}
}

func TestP4_RouteValidationAuthenticationAndContract(t *testing.T) {
	env := newP4TestEnv(t)
	alice := p4TestUser("alice-id", "alice")

	req := httptest.NewRequest(http.MethodGet, "/SyncPlay/List", nil)
	recorder := httptest.NewRecorder()
	if !env.h.routeP4SyncPlay(recorder, req, splitPath(req.URL.Path), splitPath(strings.ToLower(req.URL.Path)), strings.ToLower(req.URL.Path)) {
		t.Fatal("List route was not handled")
	}
	p4TestStatus(t, recorder, http.StatusUnauthorized)

	recorder, handled := p4TestDo(env.h, http.MethodPost, "/SyncPlay/List", alice, "alice-token", "")
	if !handled {
		t.Fatal("wrong-method List route was not handled")
	}
	p4TestStatus(t, recorder, http.StatusMethodNotAllowed)

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/New", alice, "alice-token", `{"GroupName":`)
	p4TestStatus(t, recorder, http.StatusBadRequest)
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/New", alice, "alice-token", `{"GroupName":"`+strings.Repeat("x", p4SyncPlayMaxBodyBytes)+`"}`)
	p4TestStatus(t, recorder, http.StatusBadRequest)
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Join", alice, "alice-token", `{"GroupId":""}`)
	p4TestStatus(t, recorder, http.StatusBadRequest)
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Join", alice, "alice-token", `{"GroupId":"missing-group"}`)
	p4TestStatus(t, recorder, http.StatusNotFound)

	groupID := p4TestCreate(t, env, alice, "alice-token", "contract")
	groups := p4TestList(t, env, alice, "alice-token")
	if len(groups) != 1 || groups[0].GroupId != groupID || groups[0].State != p4StateIdle {
		t.Fatalf("unexpected group list: %+v", groups)
	}
	if len(groups[0].Participants) != 1 || groups[0].Participants[0] != "alice" || groups[0].LastUpdatedAt == "" {
		t.Fatalf("unexpected group DTO: %+v", groups[0])
	}

	blocked := p4TestUser("blocked-id", "blocked")
	blocked.Policy.SyncPlayAccess = "None"
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/New", blocked, "blocked-token", `{"GroupName":"blocked"}`)
	p4TestStatus(t, recorder, http.StatusForbidden)

	recorder, handled = p4TestDo(env.h, http.MethodGet, "/not-syncplay", alice, "alice-token", "")
	if handled || recorder.Code != http.StatusOK {
		t.Fatalf("non-SyncPlay route handled=%v status=%d", handled, recorder.Code)
	}
}

func TestP4_WatchPartyLifecycleAllOperations(t *testing.T) {
	env := newP4TestEnv(t)
	alice := p4TestUser("alice-id", "alice")
	bob := p4TestUser("bob-id", "bob")
	groupID := p4TestCreate(t, env, alice, "alice-token", "watch-party")

	recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Join", bob, "bob-token", fmt.Sprintf(`{"GroupId":%q}`, groupID))
	p4TestStatus(t, recorder, http.StatusNoContent)
	groups := p4TestList(t, env, alice, "alice-token")
	if len(groups) != 1 || len(groups[0].Participants) != 2 || groups[0].Participants[0] != "alice" || groups[0].Participants[1] != "bob" {
		t.Fatalf("join participants = %+v", groups)
	}

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetNewQueue", alice, "alice-token", `{"PlayingQueue":["item-1","item-2","item-3"],"PlayingItemPosition":0,"StartPositionTicks":100}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	room := p4TestRoom(t, env, groupID)
	if room.state != p4StateWaiting || len(room.queue) != 3 || room.playingIndex != 0 || room.positionTicks != 100 {
		t.Fatalf("new queue state = %+v", room)
	}
	playlistIDs := make([]string, len(room.queue))
	for i := range room.queue {
		playlistIDs[i] = room.queue[i].PlaylistItemId
	}

	readyBody := fmt.Sprintf(`{"When":%q,"PositionTicks":100,"IsPlaying":true,"PlaylistItemId":%q}`, p4SyncPlayFormatTime(env.now), playlistIDs[0])
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Ready", alice, "alice-token", readyBody)
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).state; got != p4StateWaiting {
		t.Fatalf("state after one ready = %s, want Waiting", got)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Ready", bob, "bob-token", readyBody)
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).state; got != p4StatePlaying {
		t.Fatalf("state after all ready = %s, want Playing", got)
	}

	bufferBody := fmt.Sprintf(`{"When":%q,"PositionTicks":120,"IsPlaying":true,"PlaylistItemId":%q}`, p4SyncPlayFormatTime(env.now), playlistIDs[0])
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Buffering", alice, "alice-token", bufferBody)
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).state; got != p4StateWaiting {
		t.Fatalf("state after buffering = %s, want Waiting", got)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Ready", alice, "alice-token", readyBody)
	p4TestStatus(t, recorder, http.StatusNoContent)

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Unpause", alice, "alice-token", "")
	p4TestStatus(t, recorder, http.StatusNoContent)
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Seek", alice, "alice-token", `{"PositionTicks":500}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).positionTicks; got != 500 {
		t.Fatalf("seek position = %d, want 500", got)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Pause", alice, "alice-token", "")
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).state; got != p4StatePaused {
		t.Fatalf("state after pause = %s, want Paused", got)
	}

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/NextItem", alice, "alice-token", fmt.Sprintf(`{"PlaylistItemId":%q}`, playlistIDs[0]))
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).playingIndex; got != 1 {
		t.Fatalf("next index = %d, want 1", got)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/PreviousItem", alice, "alice-token", fmt.Sprintf(`{"PlaylistItemId":%q}`, playlistIDs[1]))
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).playingIndex; got != 0 {
		t.Fatalf("previous index = %d, want 0", got)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetPlaylistItem", alice, "alice-token", fmt.Sprintf(`{"PlaylistItemId":%q}`, playlistIDs[2]))
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).playingIndex; got != 2 {
		t.Fatalf("set playlist index = %d, want 2", got)
	}

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Queue", alice, "alice-token", `{"ItemIds":["item-4"],"Mode":"QueueNext"}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	room = p4TestRoom(t, env, groupID)
	if len(room.queue) != 4 || room.queue[3].ItemId != "item-4" {
		t.Fatalf("queue next = %+v", room.queue)
	}
	moveID := room.queue[0].PlaylistItemId
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/MovePlaylistItem", alice, "alice-token", fmt.Sprintf(`{"PlaylistItemId":%q,"NewIndex":3}`, moveID))
	p4TestStatus(t, recorder, http.StatusNoContent)
	room = p4TestRoom(t, env, groupID)
	if len(room.queue) != 4 || room.queue[3].PlaylistItemId != moveID {
		t.Fatalf("moved queue = %+v", room.queue)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/RemoveFromPlaylist", alice, "alice-token", fmt.Sprintf(`{"PlaylistItemIds":[%q],"ClearPlaylist":false,"ClearPlayingItem":false}`, moveID))
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := len(p4TestRoom(t, env, groupID).queue); got != 3 {
		t.Fatalf("queue length after remove = %d, want 3", got)
	}

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetRepeatMode", alice, "alice-token", `{"Mode":"RepeatAll"}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetShuffleMode", alice, "alice-token", `{"Mode":"Shuffle"}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	room = p4TestRoom(t, env, groupID)
	if room.repeatMode != p4RepeatAll || room.shuffleMode != p4ShuffleShuffle {
		t.Fatalf("modes = %s/%s", room.repeatMode, room.shuffleMode)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetIgnoreWait", alice, "alice-token", `{"IgnoreWait":true}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Ping", alice, "alice-token", `{"Ping":42}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	room = p4TestRoom(t, env, groupID)
	for _, participant := range room.participants {
		if participant.username == "alice" && (!participant.ignoreWait || participant.ping != 42) {
			t.Fatalf("alice participant state = %+v", participant)
		}
	}

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Stop", alice, "alice-token", "")
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).state; got != p4StateIdle {
		t.Fatalf("state after stop = %s, want Idle", got)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Leave", bob, "bob-token", "")
	p4TestStatus(t, recorder, http.StatusNoContent)
	groups = p4TestList(t, env, alice, "alice-token")
	if len(groups) != 1 || len(groups[0].Participants) != 1 || groups[0].Participants[0] != "alice" {
		t.Fatalf("groups after bob leave = %+v", groups)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Leave", alice, "alice-token", "")
	p4TestStatus(t, recorder, http.StatusNoContent)
	if groups = p4TestList(t, env, alice, "alice-token"); len(groups) != 0 {
		t.Fatalf("groups after last leave = %+v", groups)
	}
}

func TestP4_RoomParticipantAndQueueCaps(t *testing.T) {
	t.Run("rooms", func(t *testing.T) {
		env := newP4TestEnv(t)
		for i := 0; i < p4SyncPlayMaxRooms; i++ {
			user := p4TestUser(fmt.Sprintf("room-user-%d", i), fmt.Sprintf("room-%d", i))
			token := fmt.Sprintf("room-token-%d", i)
			recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/New", user, token, fmt.Sprintf(`{"GroupName":%q}`, fmt.Sprintf("room-%d", i)))
			p4TestStatus(t, recorder, http.StatusNoContent)
		}
		extra := p4TestUser("room-user-extra", "room-extra")
		recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/New", extra, "room-token-extra", `{"GroupName":"room-extra"}`)
		p4TestStatus(t, recorder, http.StatusBadRequest)
		if groups := p4TestList(t, env, extra, "room-token-extra"); len(groups) != p4SyncPlayMaxRooms {
			t.Fatalf("room count = %d, want %d", len(groups), p4SyncPlayMaxRooms)
		}
	})

	t.Run("participants and queue", func(t *testing.T) {
		env := newP4TestEnv(t)
		owner := p4TestUser("owner-id", "owner")
		groupID := p4TestCreate(t, env, owner, "owner-token", "caps")
		for i := 1; i < p4SyncPlayMaxParticipants; i++ {
			user := p4TestUser(fmt.Sprintf("member-%d", i), fmt.Sprintf("member-%d", i))
			token := fmt.Sprintf("member-token-%d", i)
			recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Join", user, token, fmt.Sprintf(`{"GroupId":%q}`, groupID))
			p4TestStatus(t, recorder, http.StatusNoContent)
		}
		extra := p4TestUser("member-extra", "member-extra")
		recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Join", extra, "member-token-extra", fmt.Sprintf(`{"GroupId":%q}`, groupID))
		p4TestStatus(t, recorder, http.StatusBadRequest)
		if got := len(p4TestRoom(t, env, groupID).participants); got != p4SyncPlayMaxParticipants {
			t.Fatalf("participant count = %d, want %d", got, p4SyncPlayMaxParticipants)
		}

		ids := make([]string, p4SyncPlayMaxQueueItems+44)
		for i := range ids {
			ids[i] = fmt.Sprintf("item-%d", i)
		}
		body, err := json.Marshal(PlayRequestDto{PlayingQueue: ids, PlayingItemPosition: 0, StartPositionTicks: 10})
		if err != nil {
			t.Fatal(err)
		}
		recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetNewQueue", owner, "owner-token", string(body))
		p4TestStatus(t, recorder, http.StatusNoContent)
		if got := len(p4TestRoom(t, env, groupID).queue); got != p4SyncPlayMaxQueueItems {
			t.Fatalf("queue count after set = %d, want %d", got, p4SyncPlayMaxQueueItems)
		}
		recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Queue", owner, "owner-token", `{"ItemIds":["overflow"],"Mode":"Queue"}`)
		p4TestStatus(t, recorder, http.StatusNoContent)
		if got := len(p4TestRoom(t, env, groupID).queue); got != p4SyncPlayMaxQueueItems {
			t.Fatalf("queue count after overflow = %d, want %d", got, p4SyncPlayMaxQueueItems)
		}
	})
}

func TestP4_IdleRoomEvictionIsLazy(t *testing.T) {
	env := newP4TestEnv(t)
	alice := p4TestUser("alice-id", "alice")
	groupID := p4TestCreate(t, env, alice, "alice-token", "idle")
	env.now = env.now.Add(29 * time.Minute)
	if groups := p4TestList(t, env, alice, "alice-token"); len(groups) != 1 {
		t.Fatalf("room evicted before TTL: %+v", groups)
	}
	env.now = env.now.Add(2 * time.Minute)
	if groups := p4TestList(t, env, alice, "alice-token"); len(groups) != 0 {
		t.Fatalf("idle room was not evicted: %+v", groups)
	}
	recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Join", alice, "alice-token", fmt.Sprintf(`{"GroupId":%q}`, groupID))
	p4TestStatus(t, recorder, http.StatusNotFound)
}

func TestP4_WebSocketBroadcasts(t *testing.T) {
	env := newP4TestEnv(t)
	alice := p4TestUser("alice-id", "alice")
	bob := p4TestUser("bob-id", "bob")
	aliceFrames := p4TestClient(env, alice.ID)
	bobFrames := p4TestClient(env, bob.ID)
	groupID := p4TestCreate(t, env, alice, "alice-token", "socket")

	joined := p4TestGroupUpdate(t, p4TestReadEnvelope(t, aliceFrames))
	if joined.Type != "GroupJoined" {
		t.Fatalf("new update type = %q", joined.Type)
	}
	select {
	case frame := <-bobFrames:
		t.Fatalf("new group leaked to non-member: %x", frame)
	default:
	}

	recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Join", bob, "bob-token", fmt.Sprintf(`{"GroupId":%q}`, groupID))
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestGroupUpdate(t, p4TestReadEnvelope(t, bobFrames)).Type; got != "GroupJoined" {
		t.Fatalf("join update type = %q", got)
	}
	if got := p4TestGroupUpdate(t, p4TestReadEnvelope(t, aliceFrames)).Type; got != "UserJoined" {
		t.Fatalf("existing member update type = %q", got)
	}

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetNewQueue", alice, "alice-token", `{"PlayingQueue":["one","two"],"PlayingItemPosition":0,"StartPositionTicks":0}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	for name, frames := range map[string]<-chan []byte{"alice": aliceFrames, "bob": bobFrames} {
		update := p4TestGroupUpdate(t, p4TestReadEnvelope(t, frames))
		if update.Type != "PlayQueue" || update.GroupId != groupID {
			t.Fatalf("%s queue update = %+v", name, update)
		}
		data, ok := update.Data.(json.RawMessage)
		if !ok {
			t.Fatalf("%s queue data type = %T", name, update.Data)
		}
		var queue PlayQueueUpdate
		if err := json.Unmarshal(data, &queue); err != nil {
			t.Fatalf("decode %s queue data: %v", name, err)
		}
		if queue.Reason != "NewPlaylist" || len(queue.Playlist) != 2 || queue.PlayingItemIndex != 0 {
			t.Fatalf("%s queue payload = %+v", name, queue)
		}
	}

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Pause", alice, "alice-token", "")
	p4TestStatus(t, recorder, http.StatusNoContent)
	for _, frames := range []<-chan []byte{aliceFrames, bobFrames} {
		envelope := p4TestReadEnvelope(t, frames)
		if envelope.MessageType != "SyncPlayCommand" {
			t.Fatalf("command message type = %q", envelope.MessageType)
		}
		var command SendCommand
		if err := json.Unmarshal(envelope.Data, &command); err != nil {
			t.Fatal(err)
		}
		if command.Command != "Pause" || command.GroupId != groupID || command.PositionTicks == nil {
			t.Fatalf("command payload = %+v", command)
		}
	}

	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/Leave", bob, "bob-token", "")
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestGroupUpdate(t, p4TestReadEnvelope(t, bobFrames)).Type; got != "GroupLeft" {
		t.Fatalf("leave update type = %q", got)
	}
	if got := p4TestGroupUpdate(t, p4TestReadEnvelope(t, aliceFrames)).Type; got != "UserLeft" {
		t.Fatalf("remaining member update type = %q", got)
	}
}

func TestP4_ConcurrentRequestsRace(t *testing.T) {
	env := newP4TestEnv(t)
	alice := p4TestUser("alice-id", "alice")
	groupID := p4TestCreate(t, env, alice, "alice-token", "race")
	recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetNewQueue", alice, "alice-token", `{"PlayingQueue":["one","two","three"],"PlayingItemPosition":0,"StartPositionTicks":0}`)
	p4TestStatus(t, recorder, http.StatusNoContent)

	const workers = 8
	const iterations = 25
	var wg sync.WaitGroup
	errorsCh := make(chan error, workers)
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				var method, path, body string
				want := http.StatusNoContent
				switch (worker + i) % 9 {
				case 0:
					method, path, body = http.MethodPost, "/SyncPlay/Ping", `{"Ping":10}`
				case 1:
					method, path, body = http.MethodPost, "/SyncPlay/Ready", `{"PositionTicks":10,"IsPlaying":true}`
				case 2:
					method, path, body = http.MethodPost, "/SyncPlay/Buffering", `{"PositionTicks":10,"IsPlaying":true}`
				case 3:
					method, path = http.MethodPost, "/SyncPlay/Pause"
				case 4:
					method, path = http.MethodPost, "/SyncPlay/Unpause"
				case 5:
					method, path, body = http.MethodPost, "/SyncPlay/Seek", `{"PositionTicks":20}`
				case 6:
					method, path, want = http.MethodGet, "/SyncPlay/List", http.StatusOK
				case 7:
					method, path, body = http.MethodPost, "/SyncPlay/SetRepeatMode", `{"Mode":"RepeatNone"}`
				case 8:
					method, path, body = http.MethodPost, "/SyncPlay/SetIgnoreWait", `{"IgnoreWait":false}`
				}
				recorder, handled := p4TestDo(env.h, method, path, alice, "alice-token", body)
				if !handled || recorder.Code != want {
					errorsCh <- fmt.Errorf("worker %d iteration %d: handled=%v status=%d want=%d body=%s", worker, i, handled, recorder.Code, want, recorder.Body.String())
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Error(err)
	}
	if got := len(p4TestRoom(t, env, groupID).queue); got != 3 {
		t.Fatalf("queue changed during race test: %d", got)
	}
}

func TestP4_ClientMetaSessionIdentity(t *testing.T) {
	env := newP4TestEnv(t)
	user := p4TestUser("meta-user", "meta-user")
	do := func(deviceID, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req = withAuth(req, user, nil, ClientMeta{DeviceID: deviceID})
		trimmed := strings.TrimRight(req.URL.Path, "/")
		lower := strings.ToLower(trimmed)
		recorder := httptest.NewRecorder()
		if !env.h.routeP4SyncPlay(recorder, req, splitPath(trimmed), splitPath(lower), lower) {
			t.Fatalf("route not handled: %s", path)
		}
		return recorder
	}
	p4TestStatus(t, do("device-a", "/SyncPlay/New", `{"GroupName":"meta"}`), http.StatusNoContent)
	groups := p4TestList(t, env, user, "list-token")
	if len(groups) != 1 {
		t.Fatalf("groups = %+v", groups)
	}
	p4TestStatus(t, do("device-b", "/SyncPlay/Join", fmt.Sprintf(`{"GroupId":%q}`, groups[0].GroupId)), http.StatusNoContent)
	if got := len(p4TestRoom(t, env, groups[0].GroupId).participants); got != 2 {
		t.Fatalf("context-client sessions collapsed: participants=%d, want 2", got)
	}
}

func TestP4_RepeatOneKeepsCurrentItem(t *testing.T) {
	env := newP4TestEnv(t)
	user := p4TestUser("repeat-user", "repeat-user")
	groupID := p4TestCreate(t, env, user, "repeat-token", "repeat")
	recorder := p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetNewQueue", user, "repeat-token", `{"PlayingQueue":["one","two","three"],"PlayingItemPosition":1,"StartPositionTicks":0}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/SetRepeatMode", user, "repeat-token", `{"Mode":"RepeatOne"}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/NextItem", user, "repeat-token", `{}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).playingIndex; got != 1 {
		t.Fatalf("RepeatOne next index = %d, want 1", got)
	}
	recorder = p4TestInvoke(t, env.h, http.MethodPost, "/SyncPlay/PreviousItem", user, "repeat-token", `{}`)
	p4TestStatus(t, recorder, http.StatusNoContent)
	if got := p4TestRoom(t, env, groupID).playingIndex; got != 1 {
		t.Fatalf("RepeatOne previous index = %d, want 1", got)
	}
}
