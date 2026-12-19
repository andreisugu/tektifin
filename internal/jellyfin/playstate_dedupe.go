package jellyfin

import (
	"sync"
	"time"
)

const maxPlaystateStopSessions = 256

type playstateStopSession struct {
	mu        sync.Mutex
	lastStop  string
	updatedAt int64
}

type playstateStopTracker struct {
	mu       sync.Mutex
	sessions map[string]*playstateStopSession
}

func newPlaystateStopTracker() *playstateStopTracker {
	return &playstateStopTracker{sessions: make(map[string]*playstateStopSession)}
}

func (t *playstateStopTracker) session(token string) *playstateStopSession {
	t.mu.Lock()
	defer t.mu.Unlock()
	if state, ok := t.sessions[token]; ok {
		state.updatedAt = time.Now().Unix()
		return state
	}
	if len(t.sessions) >= maxPlaystateStopSessions {
		oldestToken := ""
		var oldest int64
		for candidate, state := range t.sessions {
			if oldestToken == "" || state.updatedAt < oldest {
				oldestToken, oldest = candidate, state.updatedAt
			}
		}
		delete(t.sessions, oldestToken)
	}
	state := &playstateStopSession{updatedAt: time.Now().Unix()}
	t.sessions[token] = state
	return state
}

func (h *Handler) resetPlaystateStop(token string) {
	if h.playstateStops == nil || token == "" {
		return
	}
	state := h.playstateStops.session(token)
	state.mu.Lock()
	state.lastStop = ""
	state.mu.Unlock()
}

// beginPlaystateStop serializes stops for one session and reports an exact
// retry. The returned function releases the per-session lock.
func (h *Handler) beginPlaystateStop(token, signature string) (done func(), duplicate bool) {
	if h.playstateStops == nil || token == "" {
		return func() {}, false
	}
	state := h.playstateStops.session(token)
	state.mu.Lock()
	if state.lastStop == signature {
		state.mu.Unlock()
		return func() {}, true
	}
	state.lastStop = signature
	return state.mu.Unlock, false
}
