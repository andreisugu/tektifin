package jellyfin

import (
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// QuickConnectEntry holds a short-lived (5 min) TV sign-in challenge.
type QuickConnectEntry struct {
	Secret        string
	Code          string
	Authenticated bool
	UserID        string
	ClientMeta    ClientMeta
	DateAdded     time.Time
}

// QuickConnectStore manages ephemeral 6-digit Quick Connect codes (<4 KiB RAM).
type QuickConnectStore struct {
	mu      sync.Mutex
	entries map[string]*QuickConnectEntry // secret -> entry
}

func NewQuickConnectStore() *QuickConnectStore {
	return &QuickConnectStore{entries: make(map[string]*QuickConnectEntry)}
}

func (q *QuickConnectStore) pruneLocked(now time.Time) {
	for k, e := range q.entries {
		if now.Sub(e.DateAdded) > 5*time.Minute {
			delete(q.entries, k)
		}
	}
}

// Initiate creates a new 6-digit Quick Connect code + secret.
func (q *QuickConnectStore) Initiate(cm ClientMeta) QuickConnectEntry {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now().UTC()
	q.pruneLocked(now)
	// Hard cap to guarantee tiny memory footprint even under abuse
	if len(q.entries) >= 64 {
		var oldestKey string
		var oldestTime time.Time
		for k, e := range q.entries {
			if oldestKey == "" || e.DateAdded.Before(oldestTime) {
				oldestKey = k
				oldestTime = e.DateAdded
			}
		}
		if oldestKey != "" {
			delete(q.entries, oldestKey)
		}
	}
	secret := store.NewRandomID()
	code := random6Digits()
	entry := &QuickConnectEntry{
		Secret:     secret,
		Code:       code,
		ClientMeta: cm,
		DateAdded:  now,
	}
	q.entries[secret] = entry
	return *entry
}

// Connect checks the current status of a Quick Connect secret.
func (q *QuickConnectStore) Connect(secret string) (QuickConnectEntry, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(time.Now().UTC())
	e, ok := q.entries[strings.TrimSpace(secret)]
	if !ok {
		return QuickConnectEntry{}, false
	}
	return *e, true
}

// Authorize approves a pending 6-digit code for userID.
func (q *QuickConnectStore) Authorize(code, userID string) bool {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(time.Now().UTC())
	for _, e := range q.entries {
		if e.Code == code {
			e.Authenticated = true
			e.UserID = store.NormalizeID(userID)
			return true
		}
	}
	return false
}

// Consume pops an authenticated Quick Connect entry once a client exchanges Secret for a session.
func (q *QuickConnectStore) Consume(secret string) (QuickConnectEntry, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(time.Now().UTC())
	secret = strings.TrimSpace(secret)
	e, ok := q.entries[secret]
	if !ok || !e.Authenticated || e.UserID == "" {
		return QuickConnectEntry{}, false
	}
	copyEntry := *e
	delete(q.entries, secret)
	return copyEntry, true
}

func random6Digits() string {
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		// A CSPRNG failure must never produce a predictable code like "123456".
		// Panic, matching config.RandomHex's fail-fast behavior.
		panic("crypto/rand failed: " + err.Error())
	}
	return fmt.Sprintf("%06d", n.Int64()+100000)
}

// ActiveStream tracks a live playback session in memory for /Sessions and /admin.
type ActiveStream struct {
	SessionKey                 string      `json:"session_key"`
	UserID                     string      `json:"user_id"`
	Username                   string      `json:"username"`
	Client                     string      `json:"client"`
	Device                     string      `json:"device"`
	ItemID                     string      `json:"item_id"`
	ItemName                   string      `json:"item_name"`
	SeriesName                 string      `json:"series_name"`
	PositionTicks              *int64      `json:"position_ticks,omitempty"`
	RuntimeTicks               int64       `json:"runtime_ticks"`
	IsPaused                   bool        `json:"is_paused"`
	IsMuted                    bool        `json:"is_muted"`
	PlaySessionID              string      `json:"play_session_id,omitempty"`
	PlayMethod                 string      `json:"play_method,omitempty"`
	CanSeek                    *bool       `json:"can_seek,omitempty"`
	MediaSourceID              string      `json:"media_source_id,omitempty"`
	LiveStreamID               string      `json:"live_stream_id,omitempty"`
	VolumeLevel                *int        `json:"volume_level,omitempty"`
	RepeatMode                 string      `json:"repeat_mode,omitempty"`
	PlaybackOrder              string      `json:"playback_order,omitempty"`
	AudioStreamIndex           *int        `json:"audio_stream_index,omitempty"`
	SubtitleStreamIndex        *int        `json:"subtitle_stream_index,omitempty"`
	PlaylistItemID             string      `json:"playlist_item_id,omitempty"`
	LastPausedDate             *int64      `json:"last_paused_date,omitempty"`
	NowPlayingQueue            []QueueItem `json:"now_playing_queue,omitempty"`
	NowPlayingQueueFullItemIDs []string    `json:"now_playing_queue_full_item_ids,omitempty"`
	StartedAt                  int64       `json:"started_at"`
	UpdatedAt                  int64       `json:"updated_at"`
}

// The tracker is bounded and self-pruning: a client controls its session key, so
// an uncapped map would let one caller grow the process without limit.
const (
	// maxActiveSessions caps how many distinct streams are tracked at once.
	maxActiveSessions = 256
	// activeSessionTTL is how long a stream may go without a progress report
	// before Update drops it.
	activeSessionTTL = 180
)

// ActiveSessionTracker tracks who is currently watching what (zero DB writes, auto-expires after 3 min).
type ActiveSessionTracker struct {
	mu       sync.Mutex
	sessions map[string]*ActiveStream
}

func NewActiveSessionTracker() *ActiveSessionTracker {
	return &ActiveSessionTracker{sessions: make(map[string]*ActiveStream)}
}

func (t *ActiveSessionTracker) Update(s ActiveStream) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now().UTC().Unix()
	t.pruneLocked(now)
	if prev, ok := t.sessions[s.SessionKey]; ok && prev.ItemID == s.ItemID {
		s.StartedAt = prev.StartedAt
	} else {
		s.StartedAt = now
	}
	s.UpdatedAt = now
	if _, live := t.sessions[s.SessionKey]; !live && len(t.sessions) >= maxActiveSessions {
		t.evictOldestLocked()
	}
	t.sessions[s.SessionKey] = &s
}

// pruneLocked drops streams that have not reported within activeSessionTTL.
func (t *ActiveSessionTracker) pruneLocked(now int64) {
	for key, s := range t.sessions {
		if now-s.UpdatedAt > activeSessionTTL {
			delete(t.sessions, key)
		}
	}
}

// evictOldestLocked makes room for a new session key by dropping the one that
// reported least recently.
func (t *ActiveSessionTracker) evictOldestLocked() {
	oldestKey := ""
	var oldest int64
	for key, s := range t.sessions {
		if oldestKey == "" || s.UpdatedAt < oldest {
			oldestKey, oldest = key, s.UpdatedAt
		}
	}
	if oldestKey != "" {
		delete(t.sessions, oldestKey)
	}
}

func (t *ActiveSessionTracker) Stop(sessionKey string) (ActiveStream, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	prev, ok := t.sessions[sessionKey]
	if !ok {
		return ActiveStream{}, false
	}
	delete(t.sessions, sessionKey)
	return *prev, true
}

// Get returns the live stream for one session key.
func (t *ActiveSessionTracker) Get(sessionKey string) (ActiveStream, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.sessions[sessionKey]
	if !ok {
		return ActiveStream{}, false
	}
	return *s, true
}

// Touch refreshes the activity timestamp of a session already reporting progress
// (Jellyfin's /Sessions/Playing/Ping keep-alive).
func (t *ActiveSessionTracker) Touch(sessionKey string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s, ok := t.sessions[sessionKey]; ok {
		s.UpdatedAt = time.Now().UTC().Unix()
	}
}

func (t *ActiveSessionTracker) list(liveOnly bool) []ActiveStream {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked(time.Now().UTC().Unix())
	out := make([]ActiveStream, 0, len(t.sessions))
	for _, s := range t.sessions {
		if liveOnly && s.ItemID == "" {
			continue
		}
		out = append(out, *s)
	}
	return out
}

func (t *ActiveSessionTracker) List() []ActiveStream {
	return t.list(false)
}

// ListLive excludes stopped/idle projection state retained for /Sessions.
func (t *ActiveSessionTracker) ListLive() []ActiveStream {
	return t.list(true)
}
