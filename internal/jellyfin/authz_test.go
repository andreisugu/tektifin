package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

type authzEnv struct {
	h        *Handler
	st       *store.Store
	admin    *store.User
	viewer   *store.User
	adminTok string
	viewerTo string
}

func newAuthzEnv(t *testing.T) *authzEnv {
	t.Helper()
	root := t.TempDir()
	media := filepath.Join(root, "media")
	data := filepath.Join(root, "data")
	for _, dir := range []string{media, filepath.Join(data, "images")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	local, err := storage.NewLocalFS(media)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()
	cfg := config.DefaultConfig()
	cfg.ServerName = "Tektifin"
	cfg.DataDir = data
	cfg.MediaDir = media
	cfg.Libraries = nil
	fetcher := metadata.NewFetcher(filepath.Join(data, "images"), nil)
	h := NewHandler(cfg, st, local, fetcher, nil, serverID)
	t.Cleanup(h.Close)
	admin, err := st.CreateUser("admin", "admin-pass", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	viewer, err := st.CreateUser("viewer", "viewer-pass", false, "auto")
	if err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	adminSession, err := st.CreateSession(admin.ID, "Test", "Test", "admin-device", "1.0", false, "")
	if err != nil {
		t.Fatalf("admin session: %v", err)
	}
	viewerSession, err := st.CreateSession(viewer.ID, "Test", "Test", "viewer-device", "1.0", false, "")
	if err != nil {
		t.Fatalf("viewer session: %v", err)
	}
	return &authzEnv{
		h: h, st: st,
		admin: admin, viewer: viewer,
		adminTok: adminSession.Token, viewerTo: viewerSession.Token,
	}
}

func (e *authzEnv) request(method, path, token, body, remoteAddr string) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if remoteAddr == "" {
		remoteAddr = "127.0.0.1:12345"
	}
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func assertEmpty(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Body.Len() != 0 {
		t.Fatalf("body = %q, want empty", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "" {
		t.Fatalf("Content-Type = %q, want empty", ct)
	}
}

func assertProductionError(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d, want %d", rec.Code, status)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain" {
		t.Fatalf("Content-Type = %q, want text/plain", ct)
	}
	if rec.Body.String() != "Error processing request." {
		t.Fatalf("body = %q, want production error body", rec.Body.String())
	}
}

func TestWireErrorPolicyMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		class  wireExceptionClass
		status int
	}{
		{wireExceptionArgument, http.StatusBadRequest},
		{wireExceptionAuthentication, http.StatusUnauthorized},
		{wireExceptionSecurity, http.StatusForbidden},
		{wireExceptionResourceNotFound, http.StatusNotFound},
		{wireExceptionMethodNotAllowed, http.StatusMethodNotAllowed},
		{wireExceptionInternal, http.StatusInternalServerError},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		writeWireException(rec, tc.class)
		assertProductionError(t, rec, tc.status)
	}
	rec := httptest.NewRecorder()
	writeAuthChallenge(rec)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("challenge status = %d", rec.Code)
	}
	assertEmpty(t, rec)
	rec = httptest.NewRecorder()
	writeAuthorizationDenied(rec)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("policy denied status = %d", rec.Code)
	}
	assertEmpty(t, rec)
	rec = httptest.NewRecorder()
	writeRouteNotFound(rec)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("route not found status = %d", rec.Code)
	}
	assertEmpty(t, rec)

	rec = httptest.NewRecorder()
	writeWireValidationProblem(rec, "secret", "The secret field is required.")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("validation problem status/content-type = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var problem map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode validation problem: %v", err)
	}
	for _, key := range []string{"type", "title", "status", "errors", "traceId"} {
		if _, found := problem[key]; !found {
			t.Fatalf("validation problem missing %q: %v", key, problem)
		}
	}
}

func TestPublicAuthMatrix(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	cases := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
	}{
		{"healthz", http.MethodGet, "/healthz", "", http.StatusOK},
		{"public info", http.MethodGet, "/System/Info/Public", "", http.StatusOK},
		{"ping get", http.MethodGet, "/System/Ping", "", http.StatusOK},
		{"ping post", http.MethodPost, "/System/Ping", "", http.StatusOK},
		{"branding config", http.MethodGet, "/Branding/Configuration", "", http.StatusOK},
		{"branding css", http.MethodGet, "/Branding/Css", "", http.StatusOK},
		{"branding css.css", http.MethodGet, "/Branding/Css.css", "", http.StatusOK},
		{"quickconnect enabled", http.MethodGet, "/QuickConnect/Enabled", "", http.StatusOK},
		{"quickconnect initiate post", http.MethodPost, "/QuickConnect/Initiate", "", http.StatusOK},
		{"quickconnect initiate get", http.MethodGet, "/QuickConnect/Initiate", "", http.StatusOK},
		{"quickconnect connect unknown", http.MethodGet, "/QuickConnect/Connect?secret=unknown", "", http.StatusNotFound},
		{"quickconnect connect missing secret", http.MethodGet, "/QuickConnect/Connect", "", http.StatusBadRequest},
		{"public users", http.MethodGet, "/Users/Public", "", http.StatusOK},
		{"authenticate valid", http.MethodPost, "/Users/AuthenticateByName", `{"Username":"admin","Pw":"admin-pass"}`, http.StatusOK},
		{"authenticate wrong password", http.MethodPost, "/Users/AuthenticateByName", `{"Username":"admin","Pw":"nope"}`, http.StatusUnauthorized},
		{"quickconnect authenticate invalid", http.MethodPost, "/Users/AuthenticateWithQuickConnect", `{"Secret":"nope"}`, http.StatusUnauthorized},
		{"public item image missing", http.MethodGet, "/Items/00000000000000000000000000000000/Images/Primary", "", http.StatusNotFound},
		{"public user image missing", http.MethodGet, "/Users/00000000000000000000000000000000/Images/Primary", "", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := e.request(tc.method, tc.path, "", tc.body, "")
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s %s = %d (body=%q), want %d", tc.method, tc.path, rec.Code, rec.Body.String(), tc.wantStatus)
			}
			if rec.Code == http.StatusUnauthorized && tc.name != "authenticate wrong password" && tc.name != "quickconnect authenticate invalid" {
				t.Fatalf("public route %s was rejected by auth challenge", tc.path)
			}
			if tc.name == "authenticate wrong password" || tc.name == "quickconnect authenticate invalid" {
				assertProductionError(t, rec, http.StatusUnauthorized)
			}
		})
	}
}

func TestProtectedRoutesRequireToken(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	protected := []struct{ method, path string }{
		{http.MethodGet, "/Users/Me"},
		{http.MethodGet, "/Users"},
		{http.MethodGet, "/System/Info"},
		{http.MethodGet, "/System/Endpoint"},
		{http.MethodGet, "/Items"},
		{http.MethodGet, "/Sessions"},
		{http.MethodGet, "/Localization/Cultures"},
		{http.MethodGet, "/Library/VirtualFolders"},
		{http.MethodGet, "/UserViews"},
		{http.MethodGet, "/socket"},
	}
	for _, tc := range protected {
		for _, token := range []string{"", "invalid-token"} {
			rec := e.request(tc.method, tc.path, token, "", "")
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s %s token=%q = %d, want 401", tc.method, tc.path, token, rec.Code)
			}
			assertEmpty(t, rec)
		}
	}
}

func TestTokenExtractionSources(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	variants := []struct {
		name  string
		apply func(*http.Request)
	}{
		{"x-emby-token", func(r *http.Request) { r.Header.Set("X-Emby-Token", e.adminTok) }},
		{"x-mediabrowser-token", func(r *http.Request) { r.Header.Set("X-MediaBrowser-Token", e.adminTok) }},
		{"authorization", func(r *http.Request) {
			r.Header.Set("Authorization", `MediaBrowser Client="Test", Device="Box", DeviceId="dev-1", Version="1.0", Token="`+e.adminTok+`"`)
		}},
		{"x-emby-authorization", func(r *http.Request) {
			r.Header.Set("X-Emby-Authorization", `MediaBrowser Client="Test", Device="Box", DeviceId="dev-1", Version="1.0", Token="`+e.adminTok+`"`)
		}},
		{"query api key", func(r *http.Request) { r.URL.RawQuery = "ApiKey=" + e.adminTok }},
		{"query api_key", func(r *http.Request) { r.URL.RawQuery = "api_key=" + e.adminTok }},
		{"query Token", func(r *http.Request) { r.URL.RawQuery = "Token=" + e.adminTok }},
		{"query token", func(r *http.Request) { r.URL.RawQuery = "token=" + e.adminTok }},
	}
	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/Users/Me", nil)
			req.RemoteAddr = "127.0.0.1:12345"
			tc.apply(req)
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /Users/Me = %d body=%q", rec.Code, rec.Body.String())
			}
			var user UserDto
			if err := json.Unmarshal(rec.Body.Bytes(), &user); err != nil || user.Name != "admin" {
				t.Fatalf("decoded user = %+v err=%v", user, err)
			}
		})
	}
}

func TestAPIKeyAdminRoleAndBypass(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	disabled := false
	schedules := []store.AccessSchedule{{DayOfWeek: "Everyday", StartHour: 0, EndHour: 0}}
	if err := e.st.UpdateUserAccessPolicy(e.viewer.ID, &disabled, &schedules); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	keySession, err := e.st.CreateSession(e.viewer.ID, "Seerr", "Server", "apikey-test", "1.0", true, "test-key")
	if err != nil {
		t.Fatalf("create API key: %v", err)
	}
	e.h.now = func() time.Time { return time.Date(2026, 12, 19, 21, 0, 0, 0, time.Local) }
	req := httptest.NewRequest(http.MethodPost, "/Users/New", strings.NewReader(`{"Name":"key-created","Password":"secret789"}`))
	req.RemoteAddr = "203.0.113.5:5555"
	req.Header.Set("X-Emby-Token", keySession.Token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("API key admin create user = %d body=%q", rec.Code, rec.Body.String())
	}
	var created UserDto
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Name != "key-created" {
		t.Fatalf("created user = %+v err=%v", created, err)
	}
	// The store-level user identity stays non-admin; only the API-key request gets
	// the Administrator role, matching CustomAuthenticationHandler.
	_, storedUser, err := e.st.LookupSession(keySession.Token)
	if err != nil {
		t.Fatalf("lookup key session: %v", err)
	}
	if storedUser.IsAdmin {
		t.Fatal("API key promoted the stored viewer account to admin")
	}
}

func TestRemoteAccessPermission(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	disabled := false
	if err := e.st.UpdateUserAccessPolicy(e.viewer.ID, &disabled, nil); err != nil {
		t.Fatalf("disable remote access: %v", err)
	}
	for _, tc := range []struct {
		name       string
		addr       string
		wantStatus int
	}{
		{"loopback is local", "127.0.0.1:12345", http.StatusOK},
		{"private LAN is local", "192.168.1.25:12345", http.StatusOK},
		{"public IPv4 is remote", "203.0.113.9:12345", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := e.request(http.MethodGet, "/Users/Me", e.viewerTo, "", tc.addr)
			if rec.Code != tc.wantStatus {
				t.Fatalf("GET /Users/Me = %d body=%q, want %d", rec.Code, rec.Body.String(), tc.wantStatus)
			}
			if tc.wantStatus == http.StatusForbidden {
				assertEmpty(t, rec)
			}
		})
	}
	// Login from a remote IP with EnableRemoteAccess=false is SecurityException:
	// 403 with the production text/plain body.
	rec := e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":"viewer-pass"}`, "203.0.113.9:12345")
	assertProductionError(t, rec, http.StatusForbidden)
	rec = e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":"viewer-pass"}`, "127.0.0.1:12345")
	if rec.Code != http.StatusOK {
		t.Fatalf("local login = %d body=%q", rec.Code, rec.Body.String())
	}
	// The remote-access check runs before the admin role bypass.
	if err := e.st.UpdateUserAccessPolicy(e.admin.ID, &disabled, nil); err != nil {
		t.Fatalf("disable admin remote access: %v", err)
	}
	rec = e.request(http.MethodGet, "/Users/Me", e.adminTok, "", "203.0.113.9:12345")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote admin with remote access disabled = %d, want 403", rec.Code)
	}
	assertEmpty(t, rec)
}

func TestParentalScheduleEnforcement(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	schedules := []store.AccessSchedule{{DayOfWeek: "Everyday", StartHour: 8, EndHour: 20}}
	if err := e.st.UpdateUserAccessPolicy(e.viewer.ID, nil, &schedules); err != nil {
		t.Fatalf("set viewer schedule: %v", err)
	}
	allowedTime := time.Date(2026, 12, 19, 10, 0, 0, 0, time.Local)
	deniedTime := time.Date(2026, 12, 19, 21, 0, 0, 0, time.Local)
	e.h.now = func() time.Time { return allowedTime }
	if rec := e.request(http.MethodGet, "/Users/Me", e.viewerTo, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("inside schedule = %d body=%q", rec.Code, rec.Body.String())
	}
	e.h.now = func() time.Time { return deniedTime }
	rec := e.request(http.MethodGet, "/Users/Me", e.viewerTo, "", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("outside schedule = %d body=%q, want 403", rec.Code, rec.Body.String())
	}
	assertEmpty(t, rec)
	// IgnoreParentalControl routes remain available outside the schedule.
	if rec := e.request(http.MethodGet, "/System/Info", e.viewerTo, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /System/Info outside schedule = %d", rec.Code)
	}
	if rec := e.request(http.MethodGet, "/Users/"+e.viewer.ID, e.viewerTo, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("GET /Users/{id} outside schedule = %d", rec.Code)
	}
	// Administrators bypass the schedule after authentication.
	adminSchedules := []store.AccessSchedule{{DayOfWeek: "Everyday", StartHour: 0, EndHour: 0}}
	if err := e.st.UpdateUserAccessPolicy(e.admin.ID, nil, &adminSchedules); err != nil {
		t.Fatalf("set admin schedule: %v", err)
	}
	if rec := e.request(http.MethodGet, "/Users/Me", e.adminTok, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("admin outside schedule = %d", rec.Code)
	}
	// Login itself validates the schedule and returns SecurityException 403.
	rec = e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":"viewer-pass"}`, "")
	assertProductionError(t, rec, http.StatusForbidden)
	e.h.now = func() time.Time { return allowedTime }
	rec = e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":"viewer-pass"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login inside schedule = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestUserPolicyRemoteAndScheduleAPI(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	body := `{"EnableRemoteAccess":false,"AccessSchedules":[{"DayOfWeek":"Weekday","StartHour":8,"EndHour":20}]}`
	rec := e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, body, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST policy = %d body=%q", rec.Code, rec.Body.String())
	}
	updated, err := e.st.GetUserByID(e.viewer.ID)
	if err != nil {
		t.Fatalf("reload viewer: %v", err)
	}
	if updated.EnableRemoteAccess || len(updated.AccessSchedules) != 1 ||
		updated.AccessSchedules[0].DayOfWeek != "Weekday" || updated.AccessSchedules[0].StartHour != 8 {
		t.Fatalf("policy not persisted: remote=%v schedules=%+v", updated.EnableRemoteAccess, updated.AccessSchedules)
	}
	badDay := `{"AccessSchedules":[{"DayOfWeek":"Funday","StartHour":8,"EndHour":20}]}`
	rec = e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, badDay, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("invalid schedule = %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	badHour := `{"AccessSchedules":[{"DayOfWeek":"Everyday","StartHour":8,"EndHour":25}]}`
	rec = e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, badHour, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid schedule hour = %d body=%q", rec.Code, rec.Body.String())
	}
}
