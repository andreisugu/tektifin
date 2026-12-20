package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

func p14bSetupHandler(t *testing.T) (*Handler, *store.Store, *store.User) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()

	cfg := config.DefaultConfig()
	cfg.Secrets.StreamSecret = "0123456789abcdef0123456789abcdef"

	h := NewHandler(cfg, st, nil, nil, nil, serverID)

	admin, err := st.CreateUser("admin", "secret123", true, "auto")
	if err != nil {
		t.Fatal(err)
	}
	return h, st, admin
}

// p14bAuthRequest builds an authenticated request and injects user/session
// context directly (bypassing ServeHTTP routing, which the integrator wires).
func p14bAuthRequest(t *testing.T, h *Handler, method, path string, admin *store.User, body []byte) *http.Request {
	t.Helper()
	sess, err := h.store.CreateSession(admin.ID, "TestClient", "TestDevice", "dev-1", "1.0", false, "")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req = withAuth(req, admin, sess, ClientMeta{})
	return req
}

func TestP14bAuthProviders(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodGet, "/Auth/Providers", admin, nil)
	rec := httptest.NewRecorder()
	h.handleAuthProvidersP14b(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var pairs []NameIdPair
	if err := json.Unmarshal(rec.Body.Bytes(), &pairs); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(pairs) != 1 {
		t.Fatalf("expected 1 provider, got %d", len(pairs))
	}
	if pairs[0].Name != "Default" || pairs[0].Id == nil || *pairs[0].Id != defaultAuthProviderID {
		t.Fatalf("unexpected provider: %+v", pairs[0])
	}
}

func TestP14bPasswordResetProviders(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodGet, "/Auth/PasswordResetProviders", admin, nil)
	rec := httptest.NewRecorder()
	h.handlePasswordResetProvidersP14b(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var pairs []NameIdPair
	if err := json.Unmarshal(rec.Body.Bytes(), &pairs); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(pairs) != 1 {
		t.Fatalf("expected 1 provider, got %d", len(pairs))
	}
	if pairs[0].Name != "Default Password Reset Provider" || pairs[0].Id == nil || *pairs[0].Id != defaultResetProviderID {
		t.Fatalf("unexpected provider: %+v", pairs[0])
	}
}

func TestP14bScheduledTasksList(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodGet, "/ScheduledTasks", admin, nil)
	rec := httptest.NewRecorder()
	h.handleScheduledTasksListP14b(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var tasks []TaskInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &tasks); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected 1 task, got %d", len(tasks))
	}
	task := tasks[0]
	if task.Id != libraryScanTaskID() {
		t.Fatalf("unexpected task ID: %s", task.Id)
	}
	if task.State != "Idle" {
		t.Fatalf("expected Idle state, got %s", task.State)
	}
	if task.Key != "RefreshLibrary" {
		t.Fatalf("unexpected key: %s", task.Key)
	}
	if task.Id != "7738148ffcd07979c7ceb148e06b3aed" {
		t.Fatalf("task ID = %q, want official RefreshLibrary ID", task.Id)
	}
	if task.IsHidden {
		t.Fatalf("task should not be hidden")
	}
	if len(task.Triggers) != 1 || task.Triggers[0].Type != "IntervalTrigger" {
		t.Fatalf("expected 1 IntervalTrigger, got %+v", task.Triggers)
	}
}

func TestP14bScheduledTasksListFilters(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)

	// isHidden=true should filter out the (non-hidden) task.
	req := p14bAuthRequest(t, h, http.MethodGet, "/ScheduledTasks?isHidden=true", admin, nil)
	rec := httptest.NewRecorder()
	h.handleScheduledTasksListP14b(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var tasks []TaskInfo
	_ = json.Unmarshal(rec.Body.Bytes(), &tasks)
	if len(tasks) != 0 {
		t.Fatalf("expected 0 tasks with isHidden=true, got %d", len(tasks))
	}

	// isEnabled=false should filter out the (enabled) task.
	req = p14bAuthRequest(t, h, http.MethodGet, "/ScheduledTasks?isEnabled=false", admin, nil)
	rec = httptest.NewRecorder()
	h.handleScheduledTasksListP14b(rec, req)
	_ = json.Unmarshal(rec.Body.Bytes(), &tasks)
	if len(tasks) != 0 {
		t.Fatalf("expected 0 tasks with isEnabled=false, got %d", len(tasks))
	}

	// isHidden=false should include the task.
	req = p14bAuthRequest(t, h, http.MethodGet, "/ScheduledTasks?isHidden=false", admin, nil)
	rec = httptest.NewRecorder()
	h.handleScheduledTasksListP14b(rec, req)
	_ = json.Unmarshal(rec.Body.Bytes(), &tasks)
	if len(tasks) != 1 {
		t.Fatalf("expected 1 task with isHidden=false, got %d", len(tasks))
	}
}

func TestP14bScheduledTasksListNonAdmin(t *testing.T) {
	t.Parallel()
	h, st, _ := p14bSetupHandler(t)
	viewer, err := st.CreateUser("viewer", "secret456", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	req := p14bAuthRequest(t, h, http.MethodGet, "/ScheduledTasks", viewer, nil)
	rec := httptest.NewRecorder()
	h.handleScheduledTasksListP14b(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d", rec.Code)
	}
}

func TestP14bScheduledTaskGet(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodGet, "/ScheduledTasks/"+libraryScanTaskID(), admin, nil)
	rec := httptest.NewRecorder()
	h.handleScheduledTaskGetP14b(rec, req, libraryScanTaskID())
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var task TaskInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if task.Id != libraryScanTaskID() {
		t.Fatalf("unexpected task ID: %s", task.Id)
	}
}

func TestP14bScheduledTaskGetNotFound(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodGet, "/ScheduledTasks/nonexistent", admin, nil)
	rec := httptest.NewRecorder()
	h.handleScheduledTaskGetP14b(rec, req, "nonexistent")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestP14bScheduledTaskStart(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodPost, "/ScheduledTasks/Running/"+libraryScanTaskID(), admin, nil)
	rec := httptest.NewRecorder()
	h.handleScheduledTaskStartP14b(rec, req, libraryScanTaskID())
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestP14bScheduledTaskStartNotFound(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodPost, "/ScheduledTasks/Running/nonexistent", admin, nil)
	rec := httptest.NewRecorder()
	h.handleScheduledTaskStartP14b(rec, req, "nonexistent")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestP14bScheduledTaskStop(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodDelete, "/ScheduledTasks/Running/"+libraryScanTaskID(), admin, nil)
	rec := httptest.NewRecorder()
	h.handleScheduledTaskStopP14b(rec, req, libraryScanTaskID())
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestP14bScheduledTaskStopNotFound(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodDelete, "/ScheduledTasks/Running/nonexistent", admin, nil)
	rec := httptest.NewRecorder()
	h.handleScheduledTaskStopP14b(rec, req, "nonexistent")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestP14bScheduledTaskTriggers(t *testing.T) {
	t.Parallel()
	h, st, admin := p14bSetupHandler(t)
	if err := st.MigrateTaskTriggersP14b(); err != nil {
		t.Fatal(err)
	}

	body := `[{"Type":"IntervalTrigger","IntervalTicks":3600000000}]`
	req := p14bAuthRequest(t, h, http.MethodPost, "/ScheduledTasks/"+libraryScanTaskID()+"/Triggers", admin, []byte(body))
	rec := httptest.NewRecorder()
	h.handleScheduledTaskTriggersP14b(rec, req, libraryScanTaskID())
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d: %s", rec.Code, rec.Body.String())
	}

	got, err := st.GetTaskTriggersP14b(libraryScanTaskID())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Type != "IntervalTrigger" {
		t.Fatalf("expected 1 IntervalTrigger persisted, got %+v", got)
	}
	if got[0].IntervalTicks == nil || *got[0].IntervalTicks != 3600000000 {
		t.Fatalf("unexpected interval ticks: %+v", got[0])
	}
}

func TestP14bScheduledTaskTriggersInvalidBody(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodPost, "/ScheduledTasks/"+libraryScanTaskID()+"/Triggers", admin, []byte(`not json`))
	rec := httptest.NewRecorder()
	h.handleScheduledTaskTriggersP14b(rec, req, libraryScanTaskID())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestP14bScheduledTaskTriggersInvalidType(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	body := `[{"Type":"UnknownTrigger"}]`
	req := p14bAuthRequest(t, h, http.MethodPost, "/ScheduledTasks/"+libraryScanTaskID()+"/Triggers", admin, []byte(body))
	rec := httptest.NewRecorder()
	h.handleScheduledTaskTriggersP14b(rec, req, libraryScanTaskID())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestP14bScheduledTaskTriggersEmptyType(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	body := `[{"IntervalTicks":1000}]`
	req := p14bAuthRequest(t, h, http.MethodPost, "/ScheduledTasks/"+libraryScanTaskID()+"/Triggers", admin, []byte(body))
	rec := httptest.NewRecorder()
	h.handleScheduledTaskTriggersP14b(rec, req, libraryScanTaskID())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestP14bScheduledTaskTriggersNotFound(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	body := `[{"Type":"IntervalTrigger"}]`
	req := p14bAuthRequest(t, h, http.MethodPost, "/ScheduledTasks/nonexistent/Triggers", admin, []byte(body))
	rec := httptest.NewRecorder()
	h.handleScheduledTaskTriggersP14b(rec, req, "nonexistent")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestP14bSystemEndpoint(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodGet, "/System/Endpoint", admin, nil)
	// Set RemoteAddr to loopback to simulate a local request.
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	h.handleSystemEndpointP14b(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var ep EndPointInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &ep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !ep.IsLocal {
		t.Fatalf("expected IsLocal=true for loopback, got %+v", ep)
	}
}

func TestP14bSystemEndpointRemote(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodGet, "/System/Endpoint", admin, nil)
	// Set RemoteAddr to a public IP (not loopback, not private).
	req.RemoteAddr = "203.0.113.1:12345"
	rec := httptest.NewRecorder()
	h.handleSystemEndpointP14b(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var ep EndPointInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &ep); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if ep.IsLocal {
		t.Fatalf("expected IsLocal=false for public IP, got %+v", ep)
	}
}

func TestP14bGetUtcTime(t *testing.T) {
	t.Parallel()
	h, _, admin := p14bSetupHandler(t)
	req := p14bAuthRequest(t, h, http.MethodGet, "/GetUtcTime", admin, nil)
	rec := httptest.NewRecorder()
	h.handleGetUtcTimeP14b(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var utc UtcTimeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &utc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if utc.RequestReceptionTime == "" || utc.ResponseTransmissionTime == "" {
		t.Fatalf("expected non-empty time fields, got %+v", utc)
	}
	if !strings.HasSuffix(utc.RequestReceptionTime, "Z") {
		t.Fatalf("expected Z-suffixed time, got %s", utc.RequestReceptionTime)
	}
	_, err := time.Parse("2006-01-02T15:04:05.0000000Z", utc.RequestReceptionTime)
	if err != nil {
		t.Fatalf("invalid time format %q: %v", utc.RequestReceptionTime, err)
	}
}
