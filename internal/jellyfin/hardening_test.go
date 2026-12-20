package jellyfin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/store"
)

func newQuickConnectTestHandler(t *testing.T, tweak func(*config.Config)) *Handler {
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
	serverID, _ := st.GetOrCreateServerID()
	return NewHandler(cfg, st, nil, metadata.NewFetcher(t.TempDir(), nil), nil, serverID)
}

func TestQuickConnectDisabled(t *testing.T) {
	h := newQuickConnectTestHandler(t, func(c *config.Config) {
		c.DisableQuickConnect = true
	})

	// /QuickConnect/Enabled returns false
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/QuickConnect/Enabled", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Enabled = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if body != "false\n" && body != "false" {
		t.Fatalf("Enabled body = %q, want false", body)
	}

	// /QuickConnect/Initiate returns 401
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/QuickConnect/Initiate", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("Initiate = %d, want 401", rec.Code)
	}

	// /QuickConnect/Connect returns 401
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/QuickConnect/Connect?secret=abc", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("Connect = %d, want 401", rec.Code)
	}

	// /Users/AuthenticateWithQuickConnect returns 401
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/Users/AuthenticateWithQuickConnect", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("AuthenticateWithQuickConnect = %d, want 401", rec.Code)
	}
}

func TestHealthEndpoint(t *testing.T) {
	h := newQuickConnectTestHandler(t, nil)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/health = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/plain; charset=utf-8", ct)
	}
	if body := rec.Body.String(); body != "Healthy" {
		t.Fatalf("body = %q, want Healthy", body)
	}
}

func TestCacheControlNoStoreOnAuthEndpoints(t *testing.T) {
	h := newQuickConnectTestHandler(t, nil)

	// /Users/Public should have no-store
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/Users/Public", nil)
	h.ServeHTTP(rec, req)
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("/Users/Public Cache-Control = %q, want no-store", cc)
	}

	// /QuickConnect/Enabled should have no-store
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/QuickConnect/Enabled", nil)
	h.ServeHTTP(rec, req)
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("/QuickConnect/Enabled Cache-Control = %q, want no-store", cc)
	}
}

func TestWebSocketOriginProtection(t *testing.T) {
	h := newQuickConnectTestHandler(t, func(c *config.Config) {
		c.CORSAllowedOrigins = []string{"https://allowed.example"}
	})

	// Need to authenticate first - create a user and session
	st := h.store
	u, err := st.CreateUser("testuser", "password", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := st.CreateSession(u.ID, "Test", "TestDevice", "dev-1", "1.0", false, "")
	if err != nil {
		t.Fatal(err)
	}

	// Request with disallowed Origin should get 403
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/socket", nil)
	req.Header.Set("X-Emby-Token", sess.Token)
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Connection", "upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	req.Header.Set("Sec-WebSocket-Version", "13")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disallowed origin = %d, want 403", rec.Code)
	}

	// Request with allowed Origin should pass the origin check (may fail later
	// on hijack since httptest doesn't support it, but should NOT be 403)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/socket", nil)
	req.Header.Set("X-Emby-Token", sess.Token)
	req.Header.Set("Origin", "https://allowed.example")
	req.Header.Set("Connection", "upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	req.Header.Set("Sec-WebSocket-Version", "13")
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Fatal("allowed origin got 403, should pass origin check")
	}
}
