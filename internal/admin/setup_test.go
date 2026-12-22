package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

// newSetupEnv wires a Handler over an in-memory store with an optional config
// tweak, returning both so tests can inspect the user table directly.
func newSetupEnv(t *testing.T, tweak func(*config.Config)) (*Handler, *store.Store) {
	t.Helper()
	cfg := config.DefaultConfig()
	if tweak != nil {
		tweak(cfg)
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := NewHandler(cfg, st, nil, nil, nil, nil, "test-server")
	return h, st
}

func setupPost(t *testing.T, h *Handler, body, remoteAddr string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/setup/admin", strings.NewReader(body))
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.HandleSetupAdmin(rec, req)
	return rec
}

func setupStatusRec(t *testing.T, h *Handler, method string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/api/setup/status", nil)
	rec := httptest.NewRecorder()
	h.HandleSetupStatus(rec, req)
	return rec
}

// setupNeedsSetup decodes the status response and asserts it carries exactly
// the needs_setup boolean and nothing else.
func setupNeedsSetup(t *testing.T, rec *httptest.ResponseRecorder) bool {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode status: %v (body=%s)", err, rec.Body.String())
	}
	if len(raw) != 1 {
		t.Fatalf("status leaked extra keys: %s", rec.Body.String())
	}
	v, ok := raw["needs_setup"].(bool)
	if !ok {
		t.Fatalf("needs_setup missing or not a bool: %s", rec.Body.String())
	}
	return v
}

func TestSetupStatusReflectsUserCount(t *testing.T) {
	h, st := newSetupEnv(t, nil)

	if !setupNeedsSetup(t, setupStatusRec(t, h, http.MethodGet)) {
		t.Fatal("fresh install: needs_setup = false, want true")
	}

	if _, err := st.CreateUser("someone", "password123", false, "auto"); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if setupNeedsSetup(t, setupStatusRec(t, h, http.MethodGet)) {
		t.Fatal("after creating a user: needs_setup = true, want false")
	}
}

func TestSetupStatusMethodNotAllowed(t *testing.T) {
	h, _ := newSetupEnv(t, nil)
	if rec := setupStatusRec(t, h, http.MethodPost); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /api/setup/status = %d, want 405", rec.Code)
	}
}

func TestSetupAdminCreatesFirstAdmin(t *testing.T) {
	h, st := newSetupEnv(t, nil)

	rec := setupPost(t, h, `{"username":"owner","password":"correct-horse","server_name":"My Fin"}`, "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
	var created struct {
		OK       bool   `json:"ok"`
		UserID   string `json:"user_id"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if !created.OK || created.Username != "owner" || created.UserID == "" {
		t.Fatalf("unexpected create response: %s", rec.Body.String())
	}

	u, err := st.GetUserByUsername("owner")
	if err != nil {
		t.Fatalf("load created user: %v", err)
	}
	if !u.IsAdmin {
		t.Error("created user is not admin")
	}
	if u.ID != created.UserID {
		t.Errorf("user_id = %q, store has %q", created.UserID, u.ID)
	}
	if u.StreamMode != "auto" {
		t.Errorf("stream mode = %q, want store default auto", u.StreamMode)
	}
	// The password must be bcrypt-hashed and usable for sign-in immediately.
	if _, err := st.AuthenticateUser("owner", "correct-horse"); err != nil {
		t.Errorf("authenticate with created password: %v", err)
	}
	if _, err := st.AuthenticateUser("owner", "wrong-password"); err == nil {
		t.Error("authenticate with wrong password succeeded")
	}
	if h.cfg.ServerName != "My Fin" {
		t.Errorf("server_name not applied: %q", h.cfg.ServerName)
	}

	if setupNeedsSetup(t, setupStatusRec(t, h, http.MethodGet)) {
		t.Error("status still needs_setup after admin creation")
	}
}

func TestSetupAdminSecondPostForbidden(t *testing.T) {
	h, st := newSetupEnv(t, nil)

	if rec := setupPost(t, h, `{"username":"owner","password":"correct-horse"}`, ""); rec.Code != http.StatusCreated {
		t.Fatalf("first create = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
	rec := setupPost(t, h, `{"username":"second","password":"correct-horse"}`, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("second create = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 403 body: %v", err)
	}
	if body["error"] != "setup already completed" {
		t.Fatalf("403 body = %s, want setup already completed", rec.Body.String())
	}
	users, err := st.ListUsers()
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("user count = %d, want exactly 1", len(users))
	}
}

func TestSetupAdminValidation(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int
	}{
		{"empty username", `{"username":"","password":"correct-horse"}`, http.StatusBadRequest},
		{"whitespace username", `{"username":"   ","password":"correct-horse"}`, http.StatusBadRequest},
		{"interior space", `{"username":"ad min","password":"correct-horse"}`, http.StatusBadRequest},
		{"tab in username", "{\"username\":\"ad\tmin\",\"password\":\"correct-horse\"}", http.StatusBadRequest},
		{"newline in username", "{\"username\":\"ad\nmin\",\"password\":\"correct-horse\"}", http.StatusBadRequest},
		{"username too long", `{"username":"` + strings.Repeat("a", 65) + `","password":"correct-horse"}`, http.StatusBadRequest},
		{"missing password", `{"username":"owner"}`, http.StatusBadRequest},
		{"short password", `{"username":"owner","password":"1234567"}`, http.StatusBadRequest},
		{"password too long for bcrypt", `{"username":"owner","password":"` + strings.Repeat("a", 73) + `"}`, http.StatusBadRequest},
		{"malformed json", `{"username":`, http.StatusBadRequest},
		{"wrong json type", `{"username":42,"password":"correct-horse"}`, http.StatusBadRequest},
		{"control char server name", "{\"username\":\"owner\",\"password\":\"correct-horse\",\"server_name\":\"a\tb\"}", http.StatusBadRequest},
		{"server name too long", `{"username":"owner","password":"correct-horse","server_name":"` + strings.Repeat("a", 65) + `"}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, st := newSetupEnv(t, nil)
			rec := setupPost(t, h, tc.body, "")
			if rec.Code != tc.want {
				t.Fatalf("POST %s = %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
			}
			users, err := st.ListUsers()
			if err != nil {
				t.Fatalf("list users: %v", err)
			}
			if len(users) != 0 {
				t.Fatalf("rejected request still created %d users", len(users))
			}
		})
	}
}

func TestSetupAdminBoundaryUsernameAndPassword(t *testing.T) {
	h, _ := newSetupEnv(t, nil)
	// Exactly 64 chars username and exactly 8 chars password are accepted.
	body := `{"username":"` + strings.Repeat("a", 64) + `","password":"12345678"}`
	if rec := setupPost(t, h, body, ""); rec.Code != http.StatusCreated {
		t.Fatalf("boundary create = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestSetupAdminBodyTooLarge(t *testing.T) {
	h, st := newSetupEnv(t, nil)
	body := `{"username":"owner","password":"` + strings.Repeat("a", 9000) + `"}`
	rec := setupPost(t, h, body, "")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413 (body=%s)", rec.Code, rec.Body.String())
	}
	users, _ := st.ListUsers()
	if len(users) != 0 {
		t.Fatalf("oversized request created %d users", len(users))
	}
}

func TestSetupAdminMethodNotAllowed(t *testing.T) {
	h, _ := newSetupEnv(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/setup/admin", nil)
	rec := httptest.NewRecorder()
	h.HandleSetupAdmin(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /api/setup/admin = %d, want 405", rec.Code)
	}
}

// TestSetupAdminConcurrentRace pins that N parallel first-run submissions
// produce exactly one admin: the losers must observe the completed setup and
// answer 403 instead of creating a second account.
func TestSetupAdminConcurrentRace(t *testing.T) {
	h, st := newSetupEnv(t, nil)

	const n = 16
	start := make(chan struct{})
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			body := `{"username":"user` + string(rune('a'+i)) + `","password":"correct-horse"}`
			req := httptest.NewRequest(http.MethodPost, "/api/setup/admin", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.HandleSetupAdmin(rec, req)
			codes[i] = rec.Code
		}(i)
	}
	close(start)
	wg.Wait()

	created, forbidden := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			created++
		case http.StatusForbidden:
			forbidden++
		default:
			t.Errorf("unexpected status %d in concurrent run", c)
		}
	}
	if created != 1 || forbidden != n-1 {
		t.Fatalf("concurrent run: created=%d forbidden=%d, want 1 and %d", created, forbidden, n-1)
	}
	users, err := st.ListUsers()
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("user count = %d, want exactly 1 after race", len(users))
	}
	if !users[0].IsAdmin {
		t.Error("the single raced user is not admin")
	}
}

// TestSetupAdminCIDRAllowlist pins that admin_allowed_cidrs gates the setup
// endpoint exactly like it gates /admin: callers outside the allowlist get 403
// and cannot create the first admin.
func TestSetupAdminCIDRAllowlist(t *testing.T) {
	h, st := newSetupEnv(t, func(c *config.Config) {
		c.AdminAllowedCIDRs = []string{"192.0.2.0/24"}
	})

	// Outside the allowlist: refused, and no user is created.
	rec := setupPost(t, h, `{"username":"owner","password":"correct-horse"}`, "203.0.113.5:9999")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disallowed IP = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode 403 body: %v", err)
	}
	if body["error"] != "admin access restricted" {
		t.Fatalf("403 body = %s, want admin access restricted", rec.Body.String())
	}
	if users, _ := st.ListUsers(); len(users) != 0 {
		t.Fatalf("blocked request created %d users", len(users))
	}
	if !setupNeedsSetup(t, setupStatusRec(t, h, http.MethodGet)) {
		t.Fatal("blocked request flipped needs_setup")
	}

	// Inside the allowlist: the same payload succeeds.
	rec = setupPost(t, h, `{"username":"owner","password":"correct-horse"}`, "192.0.2.10:9999")
	if rec.Code != http.StatusCreated {
		t.Fatalf("allowed IP = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
}

// TestSetupAdminCIDRAllowlistViaTrustedProxy pins that the client IP is
// resolved through the trusted-proxy chain before the allowlist is applied.
func TestSetupAdminCIDRAllowlistViaTrustedProxy(t *testing.T) {
	h, _ := newSetupEnv(t, func(c *config.Config) {
		c.AdminAllowedCIDRs = []string{"192.0.2.0/24"}
		c.TrustedProxies = []string{"127.0.0.1/32"}
	})

	post := func(realIP string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/setup/admin",
			strings.NewReader(`{"username":"owner","password":"correct-horse"}`))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("X-Real-IP", realIP)
		rec := httptest.NewRecorder()
		h.HandleSetupAdmin(rec, req)
		return rec
	}

	if rec := post("203.0.113.5"); rec.Code != http.StatusForbidden {
		t.Fatalf("disallowed IP via proxy = %d, want 403", rec.Code)
	}
	if rec := post("192.0.2.10"); rec.Code != http.StatusCreated {
		t.Fatalf("allowed IP via proxy = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
	}
}
