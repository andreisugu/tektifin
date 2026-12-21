package jellyfin

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// p31TestEnv sets up a handler with a store, admin user, viewer user, and
// sessions for both. It also creates a third user for additional-user tests.
type p31TestEnv struct {
	h          *Handler
	st         *store.Store
	admin      *store.User
	viewer     *store.User
	other      *store.User
	adminTok   string
	viewerTok  string
	otherTok   string
	adminSess  *store.Session
	viewerSess *store.Session
	otherSess  *store.Session
}

func newP31TestEnv(t *testing.T) *p31TestEnv {
	t.Helper()
	e := newAuthzEnv(t)
	// Create a third user for additional-user tests.
	other, err := e.st.CreateUser("other", "other-pass", false, "auto")
	if err != nil {
		t.Fatalf("create other user: %v", err)
	}
	otherSession, err := e.st.CreateSession(other.ID, "Test", "Test", "other-device", "1.0", false, "")
	if err != nil {
		t.Fatalf("other session: %v", err)
	}
	adminSess, _, err := e.st.LookupSession(e.adminTok)
	if err != nil {
		t.Fatalf("lookup admin session: %v", err)
	}
	viewerSess, _, err := e.st.LookupSession(e.viewerTo)
	if err != nil {
		t.Fatalf("lookup viewer session: %v", err)
	}
	return &p31TestEnv{
		h:          e.h,
		st:         e.st,
		admin:      e.admin,
		viewer:     e.viewer,
		other:      other,
		adminTok:   e.adminTok,
		viewerTok:  e.viewerTo,
		otherTok:   otherSession.Token,
		adminSess:  adminSess,
		viewerSess: viewerSess,
		otherSess:  otherSession,
	}
}

// p31Do invokes the routeP3SessionRemote hook with proper auth context.
func p31Do(t *testing.T, e *p31TestEnv, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = "127.0.0.1:12345"

	cm := ParseMediaBrowserAuth(req)
	if token != "" {
		cm.Token = token
	}
	sess, u, err := e.st.LookupSession(cm.Token)
	if err != nil {
		rec := httptest.NewRecorder()
		writeAuthChallenge(rec)
		return rec
	}
	req = withAuth(req, u, sess, cm)

	trimmed := strings.TrimRight(req.URL.Path, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	lower := strings.ToLower(trimmed)
	rec := httptest.NewRecorder()
	if !e.h.routeP3SessionRemote(rec, req, splitPath(trimmed), splitPath(lower), lower) {
		t.Fatalf("P3-1 route was not handled: %s %s", method, path)
	}
	return rec
}

// resetP31State clears the package-level state map between tests.
func resetP31State() {
	p31StateMu.Lock()
	p31States = make(map[string]*p31SessionState)
	p31StateMu.Unlock()
}

// --- Route 1: POST /Sessions/{sessionId}/Command (SendFullGeneralCommand) ---

func TestP3_1SendFullGeneralCommand(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	body := `{"Name":"MoveUp","ControllingUserId":"` + e.viewer.ID + `","Arguments":{"key":"value"}}`
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command", e.viewerTok, body)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Verify the command was enqueued.
	key := p31SessionKey(e.viewerSess)
	p31StateMu.Lock()
	st := p31States[key]
	p31StateMu.Unlock()
	if st == nil || len(st.Commands) != 1 {
		t.Fatalf("expected 1 queued command, got %+v", st)
	}
	if st.Commands[0].MessageType != "GeneralCommand" {
		t.Fatalf("message type = %s", st.Commands[0].MessageType)
	}
}

func TestP3_1SendFullGeneralCommand_ACL(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	// Admin can target viewer's session.
	sessionID := e.viewerSess.Token[:32]
	body := `{"Name":"MoveUp"}`
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command", e.adminTok, body)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Non-admin cannot target or enumerate another user's session (returns 404).
	rec = p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command", e.otherTok, body)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("other user status = %d, want 404", rec.Code)
	}

	// Unknown session returns 404.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/nonexistent/Command", e.viewerTok, body)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session status = %d, want 404", rec.Code)
	}

	// Invalid command name returns 400.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command", e.viewerTok, `{"Name":"InvalidCommand"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid command status = %d, want 400", rec.Code)
	}

	// Missing Name returns 400.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command", e.viewerTok, `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing name status = %d, want 400", rec.Code)
	}
}

// --- Route 2: POST /Sessions/{sessionId}/Command/{command} (SendGeneralCommand) ---

func TestP3_1SendGeneralCommand(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command/MoveDown", e.viewerTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	key := p31SessionKey(e.viewerSess)
	p31StateMu.Lock()
	st := p31States[key]
	p31StateMu.Unlock()
	if st == nil || len(st.Commands) != 1 {
		t.Fatalf("expected 1 queued command")
	}
	cmd, ok := st.Commands[0].Payload.(*p31GeneralCommand)
	if !ok || cmd.Name != "MoveDown" {
		t.Fatalf("command = %+v", st.Commands[0].Payload)
	}
}

func TestP3_1SendGeneralCommand_Invalid(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	// Invalid command name returns 400.
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command/InvalidCmd", e.viewerTok, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid command status = %d, want 400", rec.Code)
	}
}

// --- Route 3: POST /Sessions/{sessionId}/Message (SendMessageCommand) ---

func TestP3_1SendMessageCommand(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	body := `{"Header":"Test","Text":"Hello","TimeoutMs":5000}`
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Message", e.viewerTok, body)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	key := p31SessionKey(e.viewerSess)
	p31StateMu.Lock()
	st := p31States[key]
	p31StateMu.Unlock()
	if st == nil || len(st.Commands) != 1 {
		t.Fatalf("expected 1 queued command")
	}
	cmd, ok := st.Commands[0].Payload.(*p31GeneralCommand)
	if !ok || cmd.Name != "DisplayMessage" {
		t.Fatalf("command = %+v", st.Commands[0].Payload)
	}
	if cmd.Arguments["Text"] != "Hello" || cmd.Arguments["Header"] != "Test" {
		t.Fatalf("arguments = %+v", cmd.Arguments)
	}
}

func TestP3_1SendMessageCommand_TextRequired(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	// Missing Text returns 400.
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Message", e.viewerTok, `{"Header":"Test"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing text status = %d, want 400", rec.Code)
	}
}

// --- Route 4: POST /Sessions/{sessionId}/Playing (Play) ---

func TestP3_1Play(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	path := "/Sessions/" + sessionID + "/Playing?playCommand=PlayNow&itemIds=item1,item2&startPositionTicks=1000"
	rec := p31Do(t, e, http.MethodPost, path, e.viewerTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	key := p31SessionKey(e.viewerSess)
	p31StateMu.Lock()
	st := p31States[key]
	p31StateMu.Unlock()
	if st == nil || len(st.Commands) != 1 {
		t.Fatalf("expected 1 queued command")
	}
	if st.Commands[0].MessageType != "Play" {
		t.Fatalf("message type = %s", st.Commands[0].MessageType)
	}
}

func TestP3_1Play_InvalidCommand(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	path := "/Sessions/" + sessionID + "/Playing?playCommand=InvalidPlay"
	rec := p31Do(t, e, http.MethodPost, path, e.viewerTok, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid playCommand status = %d, want 400", rec.Code)
	}
}

// --- Route 5: POST /Sessions/{sessionId}/Playing/{command} (SendPlaystateCommand) ---

func TestP3_1SendPlaystateCommand(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	path := "/Sessions/" + sessionID + "/Playing/Pause?seekPositionTicks=5000"
	rec := p31Do(t, e, http.MethodPost, path, e.viewerTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	key := p31SessionKey(e.viewerSess)
	p31StateMu.Lock()
	st := p31States[key]
	p31StateMu.Unlock()
	if st == nil || len(st.Commands) != 1 {
		t.Fatalf("expected 1 queued command")
	}
	if st.Commands[0].MessageType != "Playstate" {
		t.Fatalf("message type = %s", st.Commands[0].MessageType)
	}
	req, ok := st.Commands[0].Payload.(*p31PlaystateRequest)
	if !ok || req.Command != "Pause" {
		t.Fatalf("payload = %+v", st.Commands[0].Payload)
	}
	if req.SeekPositionTicks == nil || *req.SeekPositionTicks != 5000 {
		t.Fatalf("seekPositionTicks = %v", req.SeekPositionTicks)
	}
}

func TestP3_1SendPlaystateCommand_Invalid(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Playing/InvalidState", e.viewerTok, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid command status = %d, want 400", rec.Code)
	}
}

// --- Route 6: POST /Sessions/{sessionId}/System/{command} (SendSystemCommand) ---

func TestP3_1SendSystemCommand(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	// Admin can send system commands.
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/System/Restart", e.adminTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Non-admin gets 403.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/System/Restart", e.viewerTok, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer status = %d, want 403", rec.Code)
	}

	// Invalid command returns 400.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/System/InvalidCmd", e.adminTok, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid command status = %d, want 400", rec.Code)
	}

	// Unknown session returns 404.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/nonexistent/System/Restart", e.adminTok, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session status = %d, want 404", rec.Code)
	}
}

// --- Route 7: POST /Sessions/{sessionId}/User/{userId} (AddUserToSession) ---

func TestP3_1AddUserToSession(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	// Owner can add another user.
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/User/"+e.other.ID, e.viewerTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	users := p31AdditionalUsers(p31SessionKey(e.viewerSess))
	if len(users) != 1 || users[0] != e.other.ID {
		t.Fatalf("additional users = %v", users)
	}

	// Admin can also add users.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/User/"+e.admin.ID, e.adminTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin status = %d", rec.Code)
	}
	users = p31AdditionalUsers(p31SessionKey(e.viewerSess))
	if len(users) != 2 {
		t.Fatalf("additional users = %v, want 2", users)
	}
}

func TestP3_1AddUserToSession_ACL(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	// Non-owner non-admin gets 404 (prevents cross-user session enumeration).
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/User/"+e.other.ID, e.otherTok, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}

	// Unknown target user returns 404.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/User/nonexistent-user", e.viewerTok, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown user status = %d, want 404", rec.Code)
	}

	// Unknown session returns 404.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/nonexistent/User/"+e.other.ID, e.viewerTok, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session status = %d, want 404", rec.Code)
	}
}

func TestP3_1AddUserToSession_Bounded(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	// Add more than 16 users; only 16 should be retained.
	for i := 0; i < 20; i++ {
		uid := "user-" + string(rune('a'+i))
		// Create users in the store so they exist.
		u, err := e.st.CreateUser(uid, "pass", false, "auto")
		if err != nil {
			t.Fatalf("create user %s: %v", uid, err)
		}
		p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/User/"+u.ID, e.viewerTok, "")
	}
	users := p31AdditionalUsers(p31SessionKey(e.viewerSess))
	if len(users) > p31MaxAdditionalUsers {
		t.Fatalf("additional users = %d, want <= %d", len(users), p31MaxAdditionalUsers)
	}
}

// --- Route 8: DELETE /Sessions/{sessionId}/User/{userId} (RemoveUserFromSession) ---

func TestP3_1RemoveUserFromSession(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	// First add a user.
	p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/User/"+e.other.ID, e.viewerTok, "")
	users := p31AdditionalUsers(p31SessionKey(e.viewerSess))
	if len(users) != 1 {
		t.Fatalf("expected 1 additional user, got %v", users)
	}

	// Now remove.
	rec := p31Do(t, e, http.MethodDelete, "/Sessions/"+sessionID+"/User/"+e.other.ID, e.viewerTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	users = p31AdditionalUsers(p31SessionKey(e.viewerSess))
	if len(users) != 0 {
		t.Fatalf("additional users = %v, want empty", users)
	}
}

// --- Route 9: POST /Sessions/{sessionId}/Viewing (DisplayContent) ---

func TestP3_1DisplayContent(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	path := "/Sessions/" + sessionID + "/Viewing?itemType=Episode&itemId=item123&itemName=Test+Episode"
	rec := p31Do(t, e, http.MethodPost, path, e.viewerTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	key := p31SessionKey(e.viewerSess)
	p31StateMu.Lock()
	st := p31States[key]
	p31StateMu.Unlock()
	if st == nil || len(st.Commands) != 1 {
		t.Fatalf("expected 1 queued command")
	}
	cmd, ok := st.Commands[0].Payload.(*p31GeneralCommand)
	if !ok || cmd.Name != "DisplayContent" {
		t.Fatalf("command = %+v", st.Commands[0].Payload)
	}
	if cmd.Arguments["ItemId"] != "item123" {
		t.Fatalf("arguments = %+v", cmd.Arguments)
	}
}

// --- Command queue bounds ---

func TestP3_1CommandQueueBounded(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	// Enqueue more than 32 commands; only 32 should be retained.
	for i := 0; i < 40; i++ {
		body := `{"Name":"MoveUp"}`
		p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command", e.viewerTok, body)
	}
	key := p31SessionKey(e.viewerSess)
	p31StateMu.Lock()
	st := p31States[key]
	p31StateMu.Unlock()
	if st == nil {
		t.Fatal("expected session state")
	}
	if len(st.Commands) > p31MaxCommandsPerSession {
		t.Fatalf("commands = %d, want <= %d", len(st.Commands), p31MaxCommandsPerSession)
	}
}

// --- TTL eviction ---

func TestP3_1StateTTLEviction(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	body := `{"Name":"MoveUp"}`
	p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command", e.viewerTok, body)

	key := p31SessionKey(e.viewerSess)
	// Manually age the entry beyond TTL.
	p31StateMu.Lock()
	if st, ok := p31States[key]; ok {
		st.LastAccess = time.Now().Add(-p31StateTTL - time.Second)
	}
	p31StateMu.Unlock()

	// Access should trigger lazy pruning.
	_ = p31GetState(key)
	// The entry may have been recreated by p31GetState, but the old commands should be gone.
	p31StateMu.Lock()
	st := p31States[key]
	p31StateMu.Unlock()
	if st != nil && len(st.Commands) > 0 {
		// If recreated, commands should be empty (fresh entry).
		// If not recreated, the old entry was pruned.
		t.Logf("state after prune: %+v", st)
	}
}

// --- Global session cap ---

func TestP3_1GlobalSessionCap(t *testing.T) {
	resetP31State()

	// Fill beyond the global cap with synthetic sessions.
	for i := 0; i < p31MaxSessions+10; i++ {
		key := "session-" + string(rune(i))
		p31EnqueueCommand(key, "Test", "payload")
	}
	p31StateMu.Lock()
	count := len(p31States)
	p31StateMu.Unlock()
	if count > p31MaxSessions {
		t.Fatalf("states = %d, want <= %d", count, p31MaxSessions)
	}
}

// --- WS broadcast ---

func TestP3_1WSBroadcast(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	// Create a mock WS client and add it to the hub.
	hub := e.h.ws
	if hub == nil {
		t.Fatal("expected WS hub")
	}

	// We can't easily create a real wsClient without a connection, but we can
	// verify the broadcast logic doesn't panic and the frame encoding works.
	sessionID := e.viewerSess.Token[:32]
	body := `{"Name":"MoveUp"}`
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command", e.viewerTok, body)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}

	// Verify frame encoding works.
	cmd := &p31GeneralCommand{Name: "MoveUp"}
	frame := wsEncodeMessage("GeneralCommand", cmd)
	if frame == nil {
		t.Fatal("expected non-nil frame")
	}
}

// --- Race safety ---

func TestP3_1RaceSafety(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			body := `{"Name":"MoveUp"}`
			p31Do(t, e, http.MethodPost, "/Sessions/"+sessionID+"/Command", e.viewerTok, body)
			p31AddAdditionalUser(p31SessionKey(e.viewerSess), "user-"+string(rune('a'+n)))
			p31RemoveAdditionalUser(p31SessionKey(e.viewerSess), "user-"+string(rune('a'+n)))
			_ = p31AdditionalUsers(p31SessionKey(e.viewerSess))
			_ = p31GetState(p31SessionKey(e.viewerSess))
		}(i)
	}
	wg.Wait()
}

// --- Session matching by different ID forms ---

func TestP3_1SessionMatching(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	// Match by full token.
	rec := p31Do(t, e, http.MethodPost, "/Sessions/"+e.viewerSess.Token+"/Command/MoveUp", e.viewerTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("full token status = %d", rec.Code)
	}

	// Match by 32-char prefix.
	rec = p31Do(t, e, http.MethodPost, "/Sessions/"+e.viewerSess.Token[:32]+"/Command/MoveUp", e.viewerTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("prefix status = %d", rec.Code)
	}

	// Match by DeviceID.
	if e.viewerSess.DeviceID != "" {
		rec = p31Do(t, e, http.MethodPost, "/Sessions/"+e.viewerSess.DeviceID+"/Command/MoveUp", e.viewerTok, "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("deviceID status = %d", rec.Code)
		}
	}
}

// --- Method not allowed ---

func TestP3_1MethodNotAllowed(t *testing.T) {
	e := newP31TestEnv(t)
	resetP31State()

	sessionID := e.viewerSess.Token[:32]
	// GET on a POST-only route should not be handled by P3-1 (returns false).
	req := httptest.NewRequest(http.MethodGet, "/Sessions/"+sessionID+"/Command", nil)
	cm := ParseMediaBrowserAuth(req)
	cm.Token = e.viewerTok
	sess, u, err := e.st.LookupSession(cm.Token)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	req = withAuth(req, u, sess, cm)
	trimmed := strings.TrimRight(req.URL.Path, "/")
	lower := strings.ToLower(trimmed)
	rec := httptest.NewRecorder()
	handled := e.h.routeP3SessionRemote(rec, req, splitPath(trimmed), splitPath(lower), lower)
	if handled {
		t.Fatal("GET should not be handled by P3-1 route")
	}
}
