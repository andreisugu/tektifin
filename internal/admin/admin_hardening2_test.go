package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

func newAdminTestHandler(t *testing.T, tweak func(*config.Config)) *Handler {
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
	return NewHandler(cfg, st, nil, nil, nil, nil, "test-server")
}

func TestAdminIPAllowlist(t *testing.T) {
	h := newAdminTestHandler(t, func(c *config.Config) {
		c.AdminAllowedCIDRs = []string{"192.168.1.0/24"}
	})

	// Request from disallowed IP should get 403
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "203.0.113.5:9999"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disallowed IP = %d, want 403", rec.Code)
	}
	if body := rec.Body.String(); body != "admin access restricted\n" {
		t.Fatalf("body = %q, want 'admin access restricted'", body)
	}

	// Request from allowed IP should pass the IP check (may fail auth later)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "192.168.1.50:9999"
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Fatal("allowed IP got 403, should pass IP check")
	}
}

func TestAdminIPAllowlistViaTrustedProxy(t *testing.T) {
	h := newAdminTestHandler(t, func(c *config.Config) {
		c.AdminAllowedCIDRs = []string{"192.168.1.0/24"}
		c.TrustedProxies = []string{"127.0.0.1/32"}
	})

	// Request via trusted proxy with X-Real-IP from allowed range
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Real-IP", "192.168.1.50")
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Fatal("allowed IP via trusted proxy got 403")
	}

	// Request via trusted proxy with X-Real-IP from disallowed range
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Real-IP", "203.0.113.5")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disallowed IP via trusted proxy = %d, want 403", rec.Code)
	}
}

func TestInternalRescanRejectsForwardingHeaders(t *testing.T) {
	h := newAdminTestHandler(t, func(c *config.Config) {
		// No internal token set - loopback-only mode
		c.Secrets.InternalToken = ""
	})

	forwardingHeaders := []string{
		"X-Forwarded-For",
		"X-Real-IP",
		"CF-Connecting-IP",
		"Forwarded",
		"X-Forwarded-Host",
		"X-Forwarded-Proto",
	}

	for _, hdr := range forwardingHeaders {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/internal/rescan", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set(hdr, "203.0.113.5")
		h.HandleInternalRescan(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("header %s = %d, want 403", hdr, rec.Code)
		}
	}

	// Request without forwarding headers from loopback should pass the header check
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/internal/rescan", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	h.HandleInternalRescan(rec, req)
	if rec.Code == http.StatusForbidden {
		t.Fatal("loopback request without forwarding headers got 403")
	}
}

func TestAdminAPICacheControl(t *testing.T) {
	h := newAdminTestHandler(t, nil)

	// Create an admin user and session
	st := h.store
	u, err := st.CreateUser("admin", "password", true, "auto")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := st.CreateSession(u.ID, "Test", "TestDevice", "dev-1", "1.0", true, "")
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	req.Header.Set("X-Emby-Token", sess.Token)
	h.ServeHTTP(rec, req)
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("/admin/api/status Cache-Control = %q, want no-store", cc)
	}
}
