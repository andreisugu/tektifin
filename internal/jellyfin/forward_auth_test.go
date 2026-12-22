package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/auth"
	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/store"
)

// forwardAuthEnv bundles a handler, store, and users for forward-auth and
// TOTP tests. Routes under test are not yet wired into serve(), so handlers
// are invoked directly with an explicitly constructed auth context.
type forwardAuthEnv struct {
	h       *Handler
	st      *store.Store
	admin   *store.User
	viewer  *store.User
	adminOp *store.Session
	viewOp  *store.Session
}

func newForwardAuthEnv(t *testing.T, trustedProxies []string) *forwardAuthEnv {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.EnsureTOTPSchema(); err != nil {
		t.Fatalf("totp schema: %v", err)
	}
	serverID, _ := st.GetOrCreateServerID()
	cfg := config.DefaultConfig()
	cfg.ServerName = "Tektifin"
	cfg.TrustedProxies = trustedProxies
	fetcher := metadata.NewFetcher(t.TempDir(), nil)
	h := NewHandler(cfg, st, nil, fetcher, nil, serverID)
	t.Cleanup(h.Close)

	admin, err := st.CreateUser("admin", "admin-pass", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	viewer, err := st.CreateUser("viewer", "viewer-pass", false, "auto")
	if err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	adminSess, err := st.CreateSession(admin.ID, "Test", "Test", "admin-dev", "1.0", false, "")
	if err != nil {
		t.Fatalf("admin session: %v", err)
	}
	viewSess, err := st.CreateSession(viewer.ID, "Test", "Test", "viewer-dev", "1.0", false, "")
	if err != nil {
		t.Fatalf("viewer session: %v", err)
	}
	return &forwardAuthEnv{
		h: h, st: st,
		admin: admin, viewer: viewer,
		adminOp: adminSess, viewOp: viewSess,
	}
}

// authedRequest builds a request carrying the given user's auth context,
// equivalent to what the serve() middleware produces after token resolution.
func (e *forwardAuthEnv) authedRequest(method, path string, u *store.User, sess *store.Session, body string) *http.Request {
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	r := httptest.NewRequest(method, path, reader)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	r.RemoteAddr = "127.0.0.1:12345"
	return withAuth(r, u, sess, ClientMeta{Client: "Test", Device: "Test"})
}

func TestForwardAuthDisabled(t *testing.T) {
	env := newForwardAuthEnv(t, nil)
	r := httptest.NewRequest(http.MethodGet, "/api/auth/forward", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("X-Remote-User", "admin")
	rec := httptest.NewRecorder()
	env.h.HandleForwardAuth(rec, r, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestForwardAuthUntrustedPeerRejected(t *testing.T) {
	env := newForwardAuthEnv(t, []string{"127.0.0.1/32", "::1/128"})
	// Attacker connects directly from an untrusted IP and forges the header.
	r := httptest.NewRequest(http.MethodGet, "/api/auth/forward", nil)
	r.RemoteAddr = "203.0.113.99:54321"
	r.Header.Set("X-Remote-User", "admin")
	rec := httptest.NewRecorder()
	env.h.HandleForwardAuth(rec, r, "X-Remote-User")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestForwardAuthTrustedPeerMintsSession(t *testing.T) {
	env := newForwardAuthEnv(t, []string{"127.0.0.1/32", "::1/128"})
	r := httptest.NewRequest(http.MethodGet, "/api/auth/forward", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("X-Remote-User", "viewer")
	rec := httptest.NewRecorder()
	env.h.HandleForwardAuth(rec, r, "X-Remote-User")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var result AuthenticationResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if result.AccessToken == "" {
		t.Fatal("empty access token")
	}
	if result.User.Name != "viewer" {
		t.Fatalf("user = %q, want viewer", result.User.Name)
	}
	if result.ServerId == "" {
		t.Fatal("empty server id")
	}
	// The minted token must resolve to a real session for the right user.
	sess, u, err := env.st.LookupSession(result.AccessToken)
	if err != nil {
		t.Fatalf("lookup minted token: %v", err)
	}
	if u.ID != env.viewer.ID {
		t.Fatalf("session user = %q, want %q", u.ID, env.viewer.ID)
	}
	if sess.Device != "ForwardAuth" {
		t.Fatalf("session device = %q, want ForwardAuth", sess.Device)
	}
	if sess.Client != "Tektifin Web" {
		t.Fatalf("session client = %q, want Tektifin Web", sess.Client)
	}
}

func TestForwardAuthCaseInsensitiveUsername(t *testing.T) {
	env := newForwardAuthEnv(t, []string{"127.0.0.1/32"})
	r := httptest.NewRequest(http.MethodGet, "/api/auth/forward", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("X-Remote-User", "VIEWER")
	rec := httptest.NewRecorder()
	env.h.HandleForwardAuth(rec, r, "X-Remote-User")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (case-insensitive match)", rec.Code)
	}
}

func TestForwardAuthUnknownUser(t *testing.T) {
	env := newForwardAuthEnv(t, []string{"127.0.0.1/32"})
	r := httptest.NewRequest(http.MethodGet, "/api/auth/forward", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("X-Remote-User", "ghost")
	rec := httptest.NewRecorder()
	env.h.HandleForwardAuth(rec, r, "X-Remote-User")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestForwardAuthEmptyHeader(t *testing.T) {
	env := newForwardAuthEnv(t, []string{"127.0.0.1/32"})
	r := httptest.NewRequest(http.MethodGet, "/api/auth/forward", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	// Trusted peer but no username header set.
	rec := httptest.NewRecorder()
	env.h.HandleForwardAuth(rec, r, "X-Remote-User")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestForwardAuthDisabledUser(t *testing.T) {
	env := newForwardAuthEnv(t, []string{"127.0.0.1/32"})
	// Disable the viewer account via the public policy API.
	vu, err := env.st.GetUserByID(env.viewer.ID)
	if err != nil {
		t.Fatalf("get viewer: %v", err)
	}
	if err := env.st.UpdateUserPolicyValues(env.viewer.ID, store.UserPolicyValues{
		IsAdministrator:    vu.IsAdmin,
		IsHidden:           vu.IsHidden,
		IsDisabled:         true,
		EnableRemoteAccess: vu.EnableRemoteAccess,
		EnabledLibraries:   vu.EnabledLibraries,
		MaxParentalRating:  vu.MaxParentalRating,
		AccessSchedules:    vu.AccessSchedules,
		Extras:             vu.Policy,
	}); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/auth/forward", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("X-Remote-User", "viewer")
	rec := httptest.NewRecorder()
	env.h.HandleForwardAuth(rec, r, "X-Remote-User")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestForwardAuthIPv6TrustedPeer(t *testing.T) {
	env := newForwardAuthEnv(t, []string{"::1/128"})
	r := httptest.NewRequest(http.MethodGet, "/api/auth/forward", nil)
	r.RemoteAddr = "[::1]:12345"
	r.Header.Set("X-Remote-User", "admin")
	rec := httptest.NewRecorder()
	env.h.HandleForwardAuth(rec, r, "X-Remote-User")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for IPv6 loopback", rec.Code)
	}
}

func TestTOTPStatusUnauthenticated(t *testing.T) {
	env := newForwardAuthEnv(t, nil)
	r := httptest.NewRequest(http.MethodGet, "/api/totp/status", nil)
	rec := httptest.NewRecorder()
	env.h.HandleTOTPStatus(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestTOTPFullLifecycle(t *testing.T) {
	env := newForwardAuthEnv(t, nil)
	u := env.viewer
	sess := env.viewOp

	// 1. Status: not yet enabled.
	r := env.authedRequest(http.MethodGet, "/api/totp/status", u, sess, "")
	rec := httptest.NewRecorder()
	env.h.HandleTOTPStatus(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", rec.Code)
	}
	var status totpStatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.Enabled {
		t.Fatal("TOTP should not be enabled initially")
	}

	// 2. Setup: get a pending secret.
	r = env.authedRequest(http.MethodPost, "/api/totp/setup", u, sess, "")
	rec = httptest.NewRecorder()
	env.h.HandleTOTPSetup(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var setup totpSetupResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &setup); err != nil {
		t.Fatalf("decode setup: %v", err)
	}
	if len(setup.Secret) != 32 {
		t.Fatalf("secret length = %d, want 32", len(setup.Secret))
	}
	if !strings.HasPrefix(setup.OTPAuthURI, "otpauth://totp/") {
		t.Fatalf("bad otpauth URI: %q", setup.OTPAuthURI)
	}

	// Status still reports disabled (pending, not yet verified).
	r = env.authedRequest(http.MethodGet, "/api/totp/status", u, sess, "")
	rec = httptest.NewRecorder()
	env.h.HandleTOTPStatus(rec, r)
	json.Unmarshal(rec.Body.Bytes(), &status)
	if status.Enabled {
		t.Fatal("TOTP should still be disabled before verify")
	}

	// 3. Verify with a wrong code: rejected.
	r = env.authedRequest(http.MethodPost, "/api/totp/verify", u, sess, `{"code":"000000"}`)
	rec = httptest.NewRecorder()
	env.h.HandleTOTPVerify(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("verify wrong code = %d, want 401", rec.Code)
	}

	// 4. Verify with the correct code: enables TOTP.
	now := time.Now()
	code, err := auth.GenerateTOTPCode(setup.Secret, now)
	if err != nil {
		t.Fatalf("generate code: %v", err)
	}
	body, _ := json.Marshal(map[string]string{"code": code})
	r = env.authedRequest(http.MethodPost, "/api/totp/verify", u, sess, string(body))
	rec = httptest.NewRecorder()
	env.h.HandleTOTPVerify(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("verify code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var verifyResp totpVerifyResponse
	json.Unmarshal(rec.Body.Bytes(), &verifyResp)
	if !verifyResp.Enabled {
		t.Fatal("verify should report enabled=true")
	}

	// 5. Status now reports enabled.
	r = env.authedRequest(http.MethodGet, "/api/totp/status", u, sess, "")
	rec = httptest.NewRecorder()
	env.h.HandleTOTPStatus(rec, r)
	json.Unmarshal(rec.Body.Bytes(), &status)
	if !status.Enabled {
		t.Fatal("TOTP should be enabled after verify")
	}

	// 6. VerifyUserTOTP accepts a fresh code from the NEXT time step.
	//    (The setup code's step was already consumed by the verify call.)
	nextStepTime := now.Add(30 * time.Second)
	freshCode, err := auth.GenerateTOTPCode(setup.Secret, nextStepTime)
	if err != nil {
		t.Fatalf("generate fresh code: %v", err)
	}
	ok, err := env.h.VerifyUserTOTP(u.ID, freshCode)
	if err != nil {
		t.Fatalf("VerifyUserTOTP: %v", err)
	}
	if !ok {
		t.Fatal("VerifyUserTOTP should accept a fresh code")
	}

	// 7. Replay the same fresh code: rejected (step already consumed).
	ok, err = env.h.VerifyUserTOTP(u.ID, freshCode)
	if err != nil {
		t.Fatalf("VerifyUserTOTP replay: %v", err)
	}
	if ok {
		t.Fatal("VerifyUserTOTP should reject a replayed code")
	}

	// 8. Replay the original setup code: also rejected.
	ok, err = env.h.VerifyUserTOTP(u.ID, code)
	if err != nil {
		t.Fatalf("VerifyUserTOTP setup replay: %v", err)
	}
	if ok {
		t.Fatal("VerifyUserTOTP should reject the consumed setup code")
	}

	// 9. VerifyUserTOTP rejects a garbage code.
	ok, err = env.h.VerifyUserTOTP(u.ID, "123456")
	if err != nil {
		t.Fatalf("VerifyUserTOTP garbage: %v", err)
	}
	if ok {
		t.Fatal("VerifyUserTOTP should reject a wrong code")
	}

	// 10. Disable with wrong password: rejected.
	r = env.authedRequest(http.MethodPost, "/api/totp/disable", u, sess, `{"password":"wrong"}`)
	rec = httptest.NewRecorder()
	env.h.HandleTOTPDisable(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("disable wrong password = %d, want 401", rec.Code)
	}

	// 11. Disable with correct password: succeeds.
	r = env.authedRequest(http.MethodPost, "/api/totp/disable", u, sess, `{"password":"viewer-pass"}`)
	rec = httptest.NewRecorder()
	env.h.HandleTOTPDisable(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	// 12. Status reports disabled again.
	r = env.authedRequest(http.MethodGet, "/api/totp/status", u, sess, "")
	rec = httptest.NewRecorder()
	env.h.HandleTOTPStatus(rec, r)
	json.Unmarshal(rec.Body.Bytes(), &status)
	if status.Enabled {
		t.Fatal("TOTP should be disabled after disable")
	}

	// 13. VerifyUserTOTP now passes through (no TOTP configured).
	ok, err = env.h.VerifyUserTOTP(u.ID, "")
	if err != nil {
		t.Fatalf("VerifyUserTOTP after disable: %v", err)
	}
	if !ok {
		t.Fatal("VerifyUserTOTP should pass through when TOTP is disabled")
	}
}

func TestTOTPAdminDisableOtherUser(t *testing.T) {
	env := newForwardAuthEnv(t, nil)

	// Enable TOTP for the viewer first.
	if err := env.st.SetUserTOTPPending(env.viewer.ID, "ADMIN DISABLE TEST SECRET"); err != nil {
		t.Fatalf("set pending: %v", err)
	}
	if err := env.st.EnableUserTOTP(env.viewer.ID, 1); err != nil {
		t.Fatalf("enable: %v", err)
	}

	// Non-admin cannot target another user.
	r := env.authedRequest(http.MethodPost, "/api/totp/disable?userId="+env.viewer.ID, env.viewer, env.viewOp, "")
	rec := httptest.NewRecorder()
	env.h.HandleTOTPDisable(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin override = %d, want 403", rec.Code)
	}

	// Admin can disable the viewer's TOTP without knowing their password.
	r = env.authedRequest(http.MethodPost, "/api/totp/disable?userId="+env.viewer.ID, env.admin, env.adminOp, "")
	rec = httptest.NewRecorder()
	env.h.HandleTOTPDisable(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin disable = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	_, enabled, _, err := env.st.GetUserTOTP(env.viewer.ID)
	if err != nil {
		t.Fatalf("get totp: %v", err)
	}
	if enabled {
		t.Fatal("viewer TOTP should be disabled by admin")
	}
}

func TestTOTPVerifyNoPendingSetup(t *testing.T) {
	env := newForwardAuthEnv(t, nil)
	r := env.authedRequest(http.MethodPost, "/api/totp/verify", env.viewer, env.viewOp, `{"code":"123456"}`)
	rec := httptest.NewRecorder()
	env.h.HandleTOTPVerify(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("verify without setup = %d, want 400", rec.Code)
	}
}

func TestUserTOTPPassThroughWhenDisabled(t *testing.T) {
	env := newForwardAuthEnv(t, nil)
	// User with no TOTP at all: any code passes through.
	ok, err := env.h.VerifyUserTOTP(env.viewer.ID, "999999")
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !ok {
		t.Fatal("should pass through when TOTP is not enabled")
	}
}

func TestUserTOTPUnknownUser(t *testing.T) {
	env := newForwardAuthEnv(t, nil)
	_, err := env.h.VerifyUserTOTP(store.NewRandomID(), "123456")
	if err == nil {
		t.Fatal("expected error for unknown user")
	}
}
