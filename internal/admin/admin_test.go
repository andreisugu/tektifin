package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

// newAdminEnv wires an admin console handler over an in-memory store.
func newAdminEnv(t *testing.T) (*Handler, *store.Store) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(config.DefaultConfig(), st, nil, nil, nil, nil, serverID)
	return h, st
}

func (h *Handler) do(method, path, token, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, bytes.NewBufferString(body))
	}
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func adminToken(t *testing.T, st *store.Store) string {
	t.Helper()
	u, err := st.CreateUser("parent", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sess, err := st.CreateSession(u.ID, "Test", "TestDevice", "dev-admin", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return sess.Token
}

// TestAPIKeyListingMasksTokensAndRevokesByID pins P4-4: a created key is shown
// once, later listings expose only a preview plus the non-secret TokenID, and
// revocation by that ID kills the key.
func TestAPIKeyListingMasksTokensAndRevokesByID(t *testing.T) {
	h, st := newAdminEnv(t)
	tok := adminToken(t, st)

	createRec := h.do(http.MethodPost, "/admin/api/apikeys", tok, `{"label":"Seerr"}`)
	if createRec.Code != http.StatusOK {
		t.Fatalf("create = %d %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Token string `json:"token"`
		Label string `json:"label"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if len(created.Token) != 64 {
		t.Fatalf("created token = %q, want 64 hex chars", created.Token)
	}

	listRec := h.do(http.MethodGet, "/admin/api/apikeys", tok, "")
	if listRec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", listRec.Code, listRec.Body.String())
	}
	listBody := listRec.Body.String()
	if strings.Contains(listBody, created.Token) {
		t.Fatalf("raw token leaked into the listing: %s", listBody)
	}
	var listed []struct {
		ID        string `json:"id"`
		Preview   string `json:"preview"`
		Label     string `json:"label"`
		CreatedAt int64  `json:"created_at"`
		LastSeen  int64  `json:"last_seen_at"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("listed %d keys, want 1", len(listed))
	}
	key := listed[0]
	if want := store.TokenID(created.Token); key.ID != want {
		t.Fatalf("listed id = %q, want TokenID %q", key.ID, want)
	}
	if key.Label != "Seerr" || key.CreatedAt == 0 {
		t.Fatalf("listing row = %+v", key)
	}
	if key.Preview != created.Token[:6]+"…"+created.Token[len(created.Token)-4:] {
		t.Fatalf("preview = %q", key.Preview)
	}

	// The key works before revocation.
	if _, _, err := st.LookupSession(created.Token); err != nil {
		t.Fatalf("new key does not authenticate: %v", err)
	}

	delRec := h.do(http.MethodDelete, "/admin/api/apikeys/"+key.ID, tok, "")
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete = %d %s", delRec.Code, delRec.Body.String())
	}
	if _, _, err := st.LookupSession(created.Token); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("revoked key still authenticates: %v", err)
	}

	// Deleting an unknown ID is a clean 404, not a silent success.
	if rec := h.do(http.MethodDelete, "/admin/api/apikeys/deadbeefdeadbeef", tok, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown key delete = %d, want 404", rec.Code)
	}
}

// TestAPIKeyEndpointsRequireAdmin pins the auth gate on the key endpoints.
func TestAPIKeyEndpointsRequireAdmin(t *testing.T) {
	h, st := newAdminEnv(t)
	admin := adminToken(t, st)

	plain, err := st.CreateUser("kid", "secret456", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	sess, err := st.CreateSession(plain.ID, "Test", "TestDevice", "dev-kid", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/admin/api/apikeys", ""},
		{http.MethodPost, "/admin/api/apikeys", `{"label":"nope"}`},
		{http.MethodDelete, "/admin/api/apikeys/deadbeefdeadbeef", ""},
	} {
		if rec := h.do(tc.method, tc.path, sess.Token, tc.body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("non-admin %s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
		if rec := h.do(tc.method, tc.path, "", tc.body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// The admin path still works, so the 401s above are the gate and not a bug.
	if rec := h.do(http.MethodGet, "/admin/api/apikeys", admin, ""); rec.Code != http.StatusOK {
		t.Fatalf("admin list = %d, want 200", rec.Code)
	}
}
