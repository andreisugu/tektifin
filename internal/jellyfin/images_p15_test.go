package jellyfin

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

type p15Env struct {
	h         *Handler
	st        *store.Store
	fetcher   *metadata.Fetcher
	admin     *store.User
	viewer    *store.User
	adminTok  string
	viewerTo  string
	libID     string
	itemID    string
	imagesDir string
}

func newP15Env(t *testing.T) *p15Env {
	t.Helper()
	root := t.TempDir()
	media := filepath.Join(root, "media")
	data := filepath.Join(root, "data")
	imagesDir := filepath.Join(data, "images")
	for _, dir := range []string{media, imagesDir} {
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
	if err := st.MigrateImagesP15(); err != nil {
		t.Fatalf("migrate images_p15: %v", err)
	}
	serverID, _ := st.GetOrCreateServerID()
	cfg := config.DefaultConfig()
	cfg.ServerName = "Tektifin"
	cfg.DataDir = data
	cfg.MediaDir = media
	cfg.Libraries = nil
	fetcher := metadata.NewFetcher(imagesDir, nil)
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

	libID := store.DeterministicID("library:test")
	if err := st.SyncLibraries([]store.Library{
		{ID: libID, Name: "Test", CollectionType: "movies", Prefix: "Test"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	itemID := store.DeterministicID("movie:Test/m.mkv")
	it := &store.Item{
		ID: itemID, LibraryID: libID, ParentID: libID,
		Kind: "Movie", Name: "M", RelPath: "Test/m.mkv",
	}
	if err := st.UpsertItem(it); err != nil {
		t.Fatalf("upsert item: %v", err)
	}

	return &p15Env{
		h: h, st: st, fetcher: fetcher,
		admin: admin, viewer: viewer,
		adminTok: adminSession.Token, viewerTo: viewerSession.Token,
		libID: libID, itemID: itemID, imagesDir: imagesDir,
	}
}

func p15JPEG() []byte {
	b := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}
	b = append(b, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")...)
	for i := 0; i < 40; i++ {
		b = append(b, byte(i))
	}
	b = append(b, 0xFF, 0xD9)
	return b
}

// --- Direct handler tests (integrator wires routes) ---

func TestP15_HandleGetItemImageByIndex_NotFound(t *testing.T) {
	env := newP15Env(t)
	req := httptest.NewRequest("GET", "/Items/"+env.itemID+"/Images/Primary/5", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleGetItemImageByIndex(rec, req, env.itemID, "Primary", "5")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestP15_HandleGetItemImageByIndex_InvalidIndex(t *testing.T) {
	env := newP15Env(t)
	for _, idx := range []string{"abc", "-1", "1000"} {
		req := httptest.NewRequest("GET", "/", nil)
		req = withAuth(req, env.viewer, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleGetItemImageByIndex(rec, req, env.itemID, "Primary", idx)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("index %q: expected 404, got %d", idx, rec.Code)
		}
	}
	// Invalid image type.
	req := httptest.NewRequest("GET", "/", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleGetItemImageByIndex(rec, req, env.itemID, "BadType", "0")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bad type: expected 404, got %d", rec.Code)
	}
}

func TestP15_HandleSetItemImageByIndex_AdminOnly(t *testing.T) {
	env := newP15Env(t)
	body := p15JPEG()

	// Viewer (non-admin) must be denied.
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer: expected 403, got %d", rec.Code)
	}

	// Admin succeeds.
	req = httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin: expected 204, got %d (body=%s)", rec.Code, rec.Body.String())
	}

	recImg, err := env.st.GetIndexedImage(env.itemID, "Primary", 1)
	if err != nil {
		t.Fatalf("expected indexed image record: %v", err)
	}
	if recImg.ImageTag == "" || recImg.SizeBytes != int64(len(body)) {
		t.Fatalf("unexpected record: %+v", recImg)
	}

	p := env.fetcher.IndexedImageFilePath(env.itemID, "Primary", 1)
	if p == "" {
		t.Fatalf("expected file on disk")
	}
}

func TestP15_HandleSetItemImageByIndex_Base64(t *testing.T) {
	env := newP15Env(t)
	raw := p15JPEG()
	b64 := base64.StdEncoding.EncodeToString(raw)

	req := httptest.NewRequest("POST", "/", strings.NewReader(b64))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", "2")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for base64 upload, got %d (body=%s)", rec.Code, rec.Body.String())
	}

	recImg, err := env.st.GetIndexedImage(env.itemID, "Backdrop", 2)
	if err != nil {
		t.Fatalf("expected record: %v", err)
	}
	if recImg.SizeBytes != int64(len(raw)) {
		t.Fatalf("expected decoded size %d, got %d", len(raw), recImg.SizeBytes)
	}
}

func TestP15_HandleSetItemImageByIndex_TooLarge(t *testing.T) {
	env := newP15Env(t)
	big := make([]byte, maxImageUploadBytes+1)

	req := httptest.NewRequest("POST", "/", bytes.NewReader(big))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for oversized upload, got %d", rec.Code)
	}
}

func TestP15_HandleSetItemImageByIndex_IndexZeroUpdatesLegacy(t *testing.T) {
	env := newP15Env(t)
	body := p15JPEG()

	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Primary", "0")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rec.Code)
	}

	it, err := env.st.GetItem(env.itemID, "", false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	if it.PrimaryImageTag == "" {
		t.Fatalf("expected PrimaryImageTag to be set on index-0 upload")
	}
}

func TestP15_HandleDeleteItemImageByIndex_AdminOnly(t *testing.T) {
	env := newP15Env(t)
	body := p15JPEG()

	// Upload as admin first.
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("upload: expected 204, got %d", rec.Code)
	}

	// Viewer delete denied.
	req = httptest.NewRequest("DELETE", "/", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer delete: expected 403, got %d", rec.Code)
	}

	// Admin delete succeeds.
	req = httptest.NewRequest("DELETE", "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin delete: expected 204, got %d", rec.Code)
	}

	if _, err := env.st.GetIndexedImage(env.itemID, "Primary", 1); err == nil {
		t.Fatalf("expected record to be deleted")
	}
	if p := env.fetcher.IndexedImageFilePath(env.itemID, "Primary", 1); p != "" {
		t.Fatalf("expected file to be deleted")
	}
}

func TestP15_HandleDeleteItemImageByIndex_IndexZeroSweepsHigher(t *testing.T) {
	env := newP15Env(t)
	body := p15JPEG()

	// Upload index 0 and index 1.
	for _, idx := range []string{"0", "1"} {
		req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Primary", idx)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload %s: expected 204, got %d", idx, rec.Code)
		}
	}

	// Delete index 0: should clear legacy tag and sweep index 1.
	req := httptest.NewRequest("DELETE", "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Primary", "0")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete 0: expected 204, got %d", rec.Code)
	}

	it, _ := env.st.GetItem(env.itemID, "", false)
	if it.PrimaryImageTag != "" {
		t.Fatalf("expected PrimaryImageTag cleared")
	}
	if _, err := env.st.GetIndexedImage(env.itemID, "Primary", 1); err == nil {
		t.Fatalf("expected index 1 record swept")
	}
}

func TestP15_HandleUpdateItemImageIndex(t *testing.T) {
	env := newP15Env(t)

	// Upload indexes 0, 1, 2 with distinct content.
	for i, idx := range []string{"0", "1", "2"} {
		data := append([]byte{}, p15JPEG()...)
		data = append(data, byte('0'+i)) // distinct trailing byte
		req := httptest.NewRequest("POST", "/", bytes.NewReader(data))
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Primary", idx)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload %s: expected 204, got %d", idx, rec.Code)
		}
	}

	// Viewer cannot reorder.
	req := httptest.NewRequest("POST", "/?newIndex=2", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer reorder: expected 403, got %d", rec.Code)
	}

	// Admin reorders 1 -> 2.
	req = httptest.NewRequest("POST", "/?newIndex=2", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin reorder: expected 204, got %d (body=%s)", rec.Code, rec.Body.String())
	}

	// Verify contiguity: indexes 0,1,2 all exist.
	for idx := 0; idx <= 2; idx++ {
		if _, err := env.st.GetIndexedImage(env.itemID, "Primary", idx); err != nil {
			t.Fatalf("index %d should exist after reorder: %v", idx, err)
		}
	}
}

func TestP15_HandleUpdateItemImageIndex_MissingNewIndex(t *testing.T) {
	env := newP15Env(t)
	req := httptest.NewRequest("POST", "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing newIndex, got %d", rec.Code)
	}
}

func TestP15_HandleUpdateItemImageIndex_SourceNotFound(t *testing.T) {
	env := newP15Env(t)
	req := httptest.NewRequest("POST", "/?newIndex=0", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Primary", "99")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing source, got %d", rec.Code)
	}
}

func TestP15_HandleGetUserImageOfficial(t *testing.T) {
	env := newP15Env(t)
	body := p15JPEG()

	// Upload avatar for self (viewer) via direct handler.
	req := httptest.NewRequest("POST", "/UserImage", bytes.NewReader(body))
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handlePostUserImageOfficial(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("self upload: expected 204, got %d (body=%s)", rec.Code, rec.Body.String())
	}

	// Get it back.
	req = httptest.NewRequest("GET", "/UserImage", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleGetUserImageOfficial(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("self get: expected 200, got %d", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, "image/") {
		t.Fatalf("expected image content-type, got %q", ct)
	}

	// Admin can upload for viewer via userId query.
	req = httptest.NewRequest("POST", "/UserImage?userId="+env.viewer.ID, bytes.NewReader(body))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handlePostUserImageOfficial(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin upload for viewer: expected 204, got %d", rec.Code)
	}

	// Viewer cannot upload for admin.
	req = httptest.NewRequest("POST", "/UserImage?userId="+env.admin.ID, bytes.NewReader(body))
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handlePostUserImageOfficial(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer upload for admin: expected 403, got %d", rec.Code)
	}

	// Delete own avatar.
	req = httptest.NewRequest("DELETE", "/UserImage", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleDeleteUserImageOfficial(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("self delete: expected 204, got %d", rec.Code)
	}

	// Get after delete: 404.
	req = httptest.NewRequest("GET", "/UserImage", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleGetUserImageOfficial(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get after delete: expected 404, got %d", rec.Code)
	}
}

func TestP15_HandlePostUserImageOfficial_Base64(t *testing.T) {
	env := newP15Env(t)
	raw := p15JPEG()
	b64 := base64.StdEncoding.EncodeToString(raw)

	req := httptest.NewRequest("POST", "/UserImage", strings.NewReader(b64))
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handlePostUserImageOfficial(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("base64 upload: expected 204, got %d (body=%s)", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest("GET", "/UserImage", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleGetUserImageOfficial(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get after base64 upload: expected 200, got %d", rec.Code)
	}
}

func TestP15_HandlePostUserImageOfficial_TooLarge(t *testing.T) {
	env := newP15Env(t)
	big := make([]byte, maxImageUploadBytes+1)

	req := httptest.NewRequest("POST", "/UserImage", bytes.NewReader(big))
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handlePostUserImageOfficial(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for oversized avatar, got %d", rec.Code)
	}
}

func TestP15_HandlePostUserImageOfficial_UnknownUser(t *testing.T) {
	env := newP15Env(t)
	body := p15JPEG()

	req := httptest.NewRequest("POST", "/UserImage?userId=00000000000000000000000000000099", bytes.NewReader(body))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handlePostUserImageOfficial(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown user, got %d", rec.Code)
	}
}

func TestP15_ParseImageIndex(t *testing.T) {
	cases := []struct {
		in  string
		out int
		ok  bool
	}{
		{"0", 0, true},
		{"5", 5, true},
		{"999", 999, true},
		{"1000", 0, false},
		{"-1", 0, false},
		{"abc", 0, false},
		{"", 0, false},
		{" 3 ", 3, true},
	}
	for _, c := range cases {
		got, ok := parseImageIndex(c.in)
		if got != c.out || ok != c.ok {
			t.Fatalf("parseImageIndex(%q): expected (%d,%v), got (%d,%v)", c.in, c.out, c.ok, got, ok)
		}
	}
}

func TestP15_DecodeBase64Bounded(t *testing.T) {
	raw := p15JPEG()
	b64 := base64.StdEncoding.EncodeToString(raw)
	decoded, err := decodeBase64Bounded(b64, maxImageUploadBytes)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(decoded, raw) {
		t.Fatalf("decoded bytes mismatch")
	}

	huge := strings.Repeat("A", maxImageUploadBytes*2)
	if _, err := decodeBase64Bounded(huge, maxImageUploadBytes); err == nil {
		t.Fatalf("expected error for oversized base64")
	}

	if _, err := decodeBase64Bounded("!!!!", maxImageUploadBytes); err == nil {
		t.Fatalf("expected error for invalid base64 chars")
	}
}

func TestP15_ReplaceIndexInPath(t *testing.T) {
	cases := []struct {
		path           string
		kind           string
		oldIdx, newIdx int
		want           string
	}{
		{"/img/abc/Primary_1.jpg", "Primary", 1, 2, "/img/abc/Primary_2.jpg"},
		{"/img/abc/Logo_0.png", "Logo", 0, 5, "/img/abc/Logo_5.png"},
		{"/img/abc/Primary_10.jpg", "Primary", 10, 3, "/img/abc/Primary_3.jpg"},
		{"/img/abc/noindex.jpg", "Primary", 1, 2, "/img/abc/noindex.jpg"},
	}
	for _, c := range cases {
		got := replaceIndexInPath(c.path, c.kind, c.oldIdx, c.newIdx)
		if got != c.want {
			t.Fatalf("replaceIndexInPath(%q, %d, %d): expected %q, got %q", c.path, c.oldIdx, c.newIdx, c.want, got)
		}
	}
}
