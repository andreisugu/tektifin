package admin

// Admin-console hardening: a self-demotion trap, a nil storage backend and a
// username that used to be interpolated straight into a response header.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

// TestUpdateUserRejectsSelfDemotion pins that PATCHing your own is_admin to false
// is refused, matching the DELETE guard, while demoting someone else still works.
func TestUpdateUserRejectsSelfDemotion(t *testing.T) {
	h, st := newAdminEnv(t)
	tok := adminToken(t, st)
	me, err := st.GetUserByID(storeAdminID(t, st))
	if err != nil {
		t.Fatalf("load admin: %v", err)
	}

	rec := h.do(http.MethodPatch, "/admin/api/users/"+me.ID, tok, `{"is_admin":false}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("self-demotion = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "cannot remove your own administrator privileges") {
		t.Fatalf("unexpected self-demotion message: %s", rec.Body.String())
	}
	if reloaded, err := st.GetUserByID(me.ID); err != nil || !reloaded.IsAdmin {
		t.Fatalf("admin lost its privileges anyway: %+v err=%v", reloaded, err)
	}

	// The caller may still demote a different user.
	other, err := st.CreateUser("sibling", "secret456", true, "auto")
	if err != nil {
		t.Fatalf("create sibling: %v", err)
	}
	rec = h.do(http.MethodPatch, "/admin/api/users/"+other.ID, tok, `{"is_admin":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("demoting another admin = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if reloaded, err := st.GetUserByID(other.ID); err != nil || reloaded.IsAdmin {
		t.Fatalf("sibling was not demoted: %+v err=%v", reloaded, err)
	}

	// Re-promoting yourself is not a demotion and must still be accepted.
	rec = h.do(http.MethodPatch, "/admin/api/users/"+me.ID, tok, `{"is_admin":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("self re-promotion = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}

// storeAdminID returns the id of the single user adminToken created.
func storeAdminID(t *testing.T, st *store.Store) string {
	t.Helper()
	users, err := st.ListUsers()
	if err != nil {
		t.Fatalf("list users: %v", err)
	}
	for _, u := range users {
		if u.Username == "parent" {
			return u.ID
		}
	}
	t.Fatal("admin user not found")
	return ""
}

// TestBackupToNASWithoutStorage pins the 503 instead of a nil-pointer panic when no
// storage backend is configured.
func TestBackupToNASWithoutStorage(t *testing.T) {
	h, st := newAdminEnv(t)
	tok := adminToken(t, st)

	rec := h.do(http.MethodPost, "/admin/api/backup-nas", tok, "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("backup without storage = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(strings.ToLower(rec.Body.String()), "storage unavailable") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

// TestExportWatchSanitizesFilename pins that a hostile username cannot inject
// header syntax into the download filename.
func TestExportWatchSanitizesFilename(t *testing.T) {
	h, st := newAdminEnv(t)
	tok := adminToken(t, st)

	hostile, err := st.CreateUser(`kid"; filename="../../etc/cron.d/x.sh`, "secret789", false, "auto")
	if err != nil {
		t.Fatalf("create hostile user: %v", err)
	}

	rec := h.do(http.MethodGet, "/admin/api/export-watch/"+hostile.ID, tok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("export = %d (body=%s)", rec.Code, rec.Body.String())
	}
	disposition := rec.Header().Get("Content-Disposition")
	if disposition == "" {
		t.Fatal("missing Content-Disposition")
	}
	if strings.ContainsAny(disposition, "\r\n") {
		t.Fatalf("Content-Disposition contains a line break: %q", disposition)
	}
	if strings.Count(disposition, `"`) != 2 {
		t.Fatalf("Content-Disposition quoting was broken: %q", disposition)
	}
	if !strings.HasPrefix(disposition, `attachment; filename="tektifin-watch-`) ||
		!strings.HasSuffix(disposition, `.json"`) {
		t.Fatalf("unexpected Content-Disposition shape: %q", disposition)
	}
	for _, bad := range []string{"../", "/etc/", ";", " "} {
		if strings.Contains(strings.TrimSuffix(strings.TrimPrefix(disposition, `attachment; filename="tektifin-watch-`), `.json"`), bad) {
			t.Fatalf("unsafe character %q survived in %q", bad, disposition)
		}
	}

	// A username with nothing safe in it falls back to "user".
	if got := safeFilenamePart("•••"); got != "user" {
		t.Fatalf("safeFilenamePart(full-width) = %q, want \"user\"", got)
	}
	if got := safeFilenamePart(`a"b\c/d.e_f-g`); got != "abcd.e_f-g" {
		t.Fatalf("safeFilenamePart did not reduce to [a-zA-Z0-9._-]: %q", got)
	}
}

// TestInternalRescanTokenComparison pins the rescan webhook still accepts the
// configured token and rejects a near-miss (the comparison is now constant time).
func TestInternalRescanTokenComparison(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.DefaultConfig()
	cfg.Secrets.InternalToken = "0123456789abcdef0123456789abcdef"
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(cfg, st, nil, nil, nil, nil, serverID)

	for _, tok := range []string{"", "0123456789abcdef0123456789abcde", "0123456789abcdef0123456789abcdef0", "fedcba9876543210fedcba9876543210"} {
		req := httptest.NewRequest(http.MethodPost, "/internal/rescan", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("X-Tektifin-Token", tok)
		rec := httptest.NewRecorder()
		h.HandleInternalRescan(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("token %q = %d, want 401", tok, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/internal/rescan", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Tektifin-Token", "0123456789abcdef0123456789abcdef")
	rec := httptest.NewRecorder()
	h.HandleInternalRescan(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("valid token = %d, want 202 (body=%s)", rec.Code, rec.Body.String())
	}
}
