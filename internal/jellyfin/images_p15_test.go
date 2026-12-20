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

func p15PNG() []byte {
	b := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}
	for i := 0; i < 40; i++ {
		b = append(b, byte(i+1))
	}
	return b
}

// --- Direct handler tests (integrator wires routes) ---

func TestP15_HandleGetItemImageByIndex_NotFound(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	env := newP15Env(t)
	body := p15JPEG()

	// Viewer (non-admin) must be denied.
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer: expected 403, got %d", rec.Code)
	}

	// Admin succeeds.
	req = httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin: expected 204, got %d (body=%s)", rec.Code, rec.Body.String())
	}

	recImg, err := env.st.GetIndexedImage(env.itemID, "Backdrop", 1)
	if err != nil {
		t.Fatalf("expected indexed image record: %v", err)
	}
	if recImg.ImageTag == "" || recImg.SizeBytes != int64(len(body)) {
		t.Fatalf("unexpected record: %+v", recImg)
	}

	p := env.fetcher.IndexedImageFilePathForRecord(env.itemID, "Backdrop", 1, recImg.ImageTag, recImg.FileExt)
	if p == "" {
		t.Fatalf("expected file on disk")
	}
	if want := "Backdrop_" + recImg.ImageTag + recImg.FileExt; filepath.Base(p) != want {
		t.Fatalf("image path = %q, want content-addressed %q", filepath.Base(p), want)
	}
}

func TestP15_HandleSetItemImageByIndex_Base64(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestP15_IndexZeroLegacyRoundTripAndDelete(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	legacyURL := "/Items/" + env.itemID + "/Images/Primary"
	upload := func(data []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/", bytes.NewReader(data))
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Primary", "0")
		return rec
	}
	getLegacy := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", legacyURL, nil)
		rec := httptest.NewRecorder()
		env.h.ServeHTTP(rec, req)
		return rec
	}

	if rec := upload(p15JPEG()); rec.Code != http.StatusNoContent {
		t.Fatalf("JPEG upload: expected 204, got %d", rec.Code)
	}
	if p := env.fetcher.ImageFilePath(env.itemID, "Primary"); filepath.Base(p) != "Primary.jpg" {
		t.Fatalf("legacy path = %q, want Primary.jpg", p)
	}
	if _, err := os.Stat(filepath.Join(env.imagesDir, env.itemID, "Primary_0.jpg")); !os.IsNotExist(err) {
		t.Fatalf("index-zero suffix file was written: %v", err)
	}
	rec := getLegacy()
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), p15JPEG()) {
		t.Fatalf("legacy JPEG read: status=%d bytes match=%v", rec.Code, bytes.Equal(rec.Body.Bytes(), p15JPEG()))
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("legacy JPEG Content-Type = %q", ct)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("legacy image has no ETag")
	}

	req := httptest.NewRequest("GET", legacyURL, nil)
	req.Header.Set("If-None-Match", etag)
	notModified := httptest.NewRecorder()
	env.h.ServeHTTP(notModified, req)
	if notModified.Code != http.StatusNotModified {
		t.Fatalf("ETag revalidation: expected 304, got %d", notModified.Code)
	}
	req = httptest.NewRequest("GET", legacyURL, nil)
	req.Header.Set("Range", "bytes=0-3")
	ranged := httptest.NewRecorder()
	env.h.ServeHTTP(ranged, req)
	if ranged.Code != http.StatusPartialContent || !bytes.Equal(ranged.Body.Bytes(), p15JPEG()[:4]) {
		t.Fatalf("Range read: status=%d body=%v", ranged.Code, ranged.Body.Bytes())
	}

	if rec := upload(p15PNG()); rec.Code != http.StatusNoContent {
		t.Fatalf("PNG upload: expected 204, got %d", rec.Code)
	}
	if p := env.fetcher.ImageFilePath(env.itemID, "Primary"); filepath.Ext(p) != ".png" {
		t.Fatalf("PNG legacy path = %q", p)
	}
	if _, err := os.Stat(filepath.Join(env.imagesDir, env.itemID, "Primary.jpg")); !os.IsNotExist(err) {
		t.Fatalf("stale legacy JPEG remains: %v", err)
	}
	rec = getLegacy()
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), p15PNG()) {
		t.Fatalf("legacy PNG read: status=%d bytes match=%v", rec.Code, bytes.Equal(rec.Body.Bytes(), p15PNG()))
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("legacy PNG Content-Type = %q", ct)
	}

	req = httptest.NewRequest("DELETE", "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	deleted := httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(deleted, req, env.itemID, "Primary", "0")
	if deleted.Code != http.StatusNoContent {
		t.Fatalf("delete index zero: expected 204, got %d", deleted.Code)
	}
	if rec := getLegacy(); rec.Code != http.StatusNotFound {
		t.Fatalf("legacy GET after delete: expected 404, got %d", rec.Code)
	}
}

func TestP15_IndexedGetUsesRecordedExtension(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	png := p15PNG()
	req := httptest.NewRequest("POST", "/", bytes.NewReader(png))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PNG upload: expected 204, got %d", rec.Code)
	}

	// Simulate a stale alternate left by an older writer. The DB record says
	// PNG, so the JPEG must not win the path lookup or content type.
	stale := filepath.Join(env.imagesDir, env.itemID, "Backdrop_1.jpg")
	if err := os.WriteFile(stale, p15JPEG(), 0o640); err != nil {
		t.Fatalf("write stale alternate: %v", err)
	}
	req = httptest.NewRequest("GET", "/", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleGetItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), png) {
		t.Fatalf("recorded-extension read: status=%d bytes match=%v", rec.Code, bytes.Equal(rec.Body.Bytes(), png))
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("recorded-extension Content-Type = %q", ct)
	}
}

func TestP15_HandleDeleteItemImageByIndex_AdminOnly(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	body := p15JPEG()

	// Upload as admin first.
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("upload: expected 204, got %d", rec.Code)
	}
	recImg, err := env.st.GetIndexedImage(env.itemID, "Backdrop", 1)
	if err != nil {
		t.Fatalf("get uploaded record: %v", err)
	}
	imagePath := env.fetcher.IndexedImageFilePathForRecord(env.itemID, "Backdrop", 1, recImg.ImageTag, recImg.FileExt)
	if imagePath == "" {
		t.Fatal("uploaded content file is missing")
	}

	// Viewer delete denied.
	req = httptest.NewRequest("DELETE", "/", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer delete: expected 403, got %d", rec.Code)
	}

	// Admin delete succeeds.
	req = httptest.NewRequest("DELETE", "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin delete: expected 204, got %d", rec.Code)
	}

	if _, err := env.st.GetIndexedImage(env.itemID, "Backdrop", 1); err == nil {
		t.Fatalf("expected record to be deleted")
	}
	if _, err := os.Stat(imagePath); !os.IsNotExist(err) {
		t.Fatalf("expected content file to be deleted, err=%v", err)
	}
}

func TestP15_HandleDeleteItemImageByIndex_IndexZeroClearsSingleSlot(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	body := p15JPEG()
	req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Primary", "0")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("upload: expected 204, got %d", rec.Code)
	}

	req = httptest.NewRequest("DELETE", "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Primary", "0")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete 0: expected 204, got %d", rec.Code)
	}

	it, _ := env.st.GetItem(env.itemID, "", false)
	if it.PrimaryImageTag != "" {
		t.Fatalf("expected PrimaryImageTag cleared")
	}
	if _, err := env.st.GetIndexedImage(env.itemID, "Primary", 0); err == nil {
		t.Fatalf("expected index 0 record deleted")
	}
}

func TestP15_HandleUpdateItemImageIndex(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	images := make([][]byte, 0, 3)

	// Upload indexes 0, 1, 2 with distinct content.
	for i, idx := range []string{"0", "1", "2"} {
		data := append([]byte{}, p15JPEG()...)
		data = append(data, byte('0'+i)) // distinct trailing byte
		images = append(images, data)
		req := httptest.NewRequest("POST", "/", bytes.NewReader(data))
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", idx)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload %s: expected 204, got %d", idx, rec.Code)
		}
	}

	directoryNames := func() string {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(env.imagesDir, env.itemID))
		if err != nil {
			t.Fatalf("read image directory: %v", err)
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return strings.Join(names, "\n")
	}
	beforeReorderNames := directoryNames()

	assertBytes := func(want [][]byte) {
		t.Helper()
		for idx, expected := range want {
			req := httptest.NewRequest("GET", "/", nil)
			req = withAuth(req, env.viewer, nil, ClientMeta{})
			rec := httptest.NewRecorder()
			env.h.handleGetItemImageByIndex(rec, req, env.itemID, "Backdrop", []string{"0", "1", "2"}[idx])
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), expected) {
				t.Fatalf("index %d: status=%d bytes match=%v", idx, rec.Code, bytes.Equal(rec.Body.Bytes(), expected))
			}
		}
	}

	// Viewer cannot reorder.
	req := httptest.NewRequest("POST", "/?newIndex=2", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer reorder: expected 403, got %d", rec.Code)
	}

	// Admin reorders 1 -> 2. Each index must serve the moved bytes, not just
	// have a row with the expected index.
	req = httptest.NewRequest("POST", "/?newIndex=2", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin reorder: expected 204, got %d (body=%s)", rec.Code, rec.Body.String())
	}
	assertBytes([][]byte{images[0], images[2], images[1]})
	if after := directoryNames(); after != beforeReorderNames {
		t.Fatalf("reorder renamed files:\nbefore:\n%s\nafter:\n%s", beforeReorderNames, after)
	}

	// Moving the same image backward restores the original byte order.
	req = httptest.NewRequest("POST", "/?newIndex=1", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Backdrop", "2")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("backward reorder: expected 204, got %d", rec.Code)
	}
	assertBytes(images)
	if after := directoryNames(); after != beforeReorderNames {
		t.Fatalf("backward reorder renamed files:\nbefore:\n%s\nafter:\n%s", beforeReorderNames, after)
	}
}

func TestP15_DuplicateContentDeleteKeepsLastReference(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	body := p15JPEG()
	for _, idx := range []string{"1", "2"} {
		req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", idx)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload %s: expected 204, got %d", idx, rec.Code)
		}
	}
	first, _ := env.st.GetIndexedImage(env.itemID, "Backdrop", 1)
	second, _ := env.st.GetIndexedImage(env.itemID, "Backdrop", 2)
	if first.ImageTag != second.ImageTag {
		t.Fatalf("duplicate content tags differ: %q and %q", first.ImageTag, second.ImageTag)
	}
	sharedPath := env.fetcher.IndexedImageFilePathForRecord(env.itemID, "Backdrop", 1, first.ImageTag, first.FileExt)
	if sharedPath == "" {
		t.Fatal("shared content file is missing")
	}

	req := httptest.NewRequest("DELETE", "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete first reference: expected 204, got %d", rec.Code)
	}
	if _, err := os.Stat(sharedPath); err != nil {
		t.Fatalf("first delete removed bytes still referenced by compacted index 1: %v", err)
	}
	req = httptest.NewRequest("GET", "/", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleGetItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatalf("compacted index 1 after first delete: status=%d bytes match=%v", rec.Code, bytes.Equal(rec.Body.Bytes(), body))
	}
	rec = httptest.NewRecorder()
	env.h.handleGetItemImageByIndex(rec, req, env.itemID, "Backdrop", "2")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("index 2 after compaction: status=%d, want 404", rec.Code)
	}

	req = httptest.NewRequest("DELETE", "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete last reference: expected 204, got %d", rec.Code)
	}
	if _, err := os.Stat(sharedPath); !os.IsNotExist(err) {
		t.Fatalf("last delete left content file behind: %v", err)
	}
}

func TestP15_OverwriteRemovesUnreferencedOldContent(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	upload := func(body []byte) {
		t.Helper()
		req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload: expected 204, got %d body=%s", rec.Code, rec.Body.String())
		}
	}
	upload(p15JPEG())
	oldRec, _ := env.st.GetIndexedImage(env.itemID, "Backdrop", 1)
	oldPath := env.fetcher.IndexedImageFilePathForRecord(env.itemID, "Backdrop", 1, oldRec.ImageTag, oldRec.FileExt)
	upload(p15PNG())
	newRec, _ := env.st.GetIndexedImage(env.itemID, "Backdrop", 1)
	newPath := env.fetcher.IndexedImageFilePathForRecord(env.itemID, "Backdrop", 1, newRec.ImageTag, newRec.FileExt)
	if oldPath == newPath {
		t.Fatal("different content kept the same path")
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("overwrite left unreferenced old content: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleGetItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), p15PNG()) {
		t.Fatalf("GET after overwrite: status=%d bytes match=%v", rec.Code, bytes.Equal(rec.Body.Bytes(), p15PNG()))
	}
}

func TestP15_LegacyIndexedReorderRejectedWithoutMutation(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	if err := os.MkdirAll(filepath.Join(env.imagesDir, env.itemID), 0o750); err != nil {
		t.Fatalf("mkdir item images: %v", err)
	}
	bodies := map[int][]byte{1: p15JPEG(), 2: p15PNG()}
	for idx, body := range bodies {
		ext := ".jpg"
		if idx == 2 {
			ext = ".png"
		}
		rec := &store.IndexedImage{ItemID: env.itemID, ImageType: "Backdrop", ImageIndex: idx, ImageTag: "legacy" + string(rune('0'+idx)), FileExt: ext, SizeBytes: int64(len(body))}
		if err := env.st.UpsertIndexedImage(rec); err != nil {
			t.Fatalf("seed legacy record %d: %v", idx, err)
		}
		name := "Backdrop_" + string(rune('0'+idx)) + ext
		if err := os.WriteFile(filepath.Join(env.imagesDir, env.itemID, name), body, 0o640); err != nil {
			t.Fatalf("seed legacy file %d: %v", idx, err)
		}
	}

	req := httptest.NewRequest("POST", "/?newIndex=2", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("legacy reorder: expected 400, got %d body=%s", rec.Code, rec.Body.String())
	}
	for idx, want := range bodies {
		req = httptest.NewRequest("GET", "/", nil)
		req = withAuth(req, env.viewer, nil, ClientMeta{})
		rec = httptest.NewRecorder()
		env.h.handleGetItemImageByIndex(rec, req, env.itemID, "Backdrop", string(rune('0'+idx)))
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
			t.Fatalf("legacy index %d changed: status=%d bytes match=%v", idx, rec.Code, bytes.Equal(rec.Body.Bytes(), want))
		}
	}
}

func TestP15_HandleUpdateItemImageIndex_MissingNewIndex(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	req := httptest.NewRequest("POST", "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing newIndex, got %d", rec.Code)
	}
}

func TestP15_HandleUpdateItemImageIndex_SourceNotFound(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	req := httptest.NewRequest("POST", "/?newIndex=0", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Backdrop", "99")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing source, got %d", rec.Code)
	}
}

func TestP15_HandleUpdateItemImageIndex_OutOfRange(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	for _, idx := range []string{"1", "2"} {
		req := httptest.NewRequest("POST", "/", bytes.NewReader(p15JPEG()))
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", idx)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload %s: expected 204, got %d", idx, rec.Code)
		}
	}
	before, err := env.st.GetIndexedImage(env.itemID, "Backdrop", 1)
	if err != nil {
		t.Fatalf("get source before reorder: %v", err)
	}

	req := httptest.NewRequest("POST", "/?newIndex=99", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("out-of-range reorder: expected 400, got %d", rec.Code)
	}
	after, err := env.st.GetIndexedImage(env.itemID, "Backdrop", 1)
	if err != nil {
		t.Fatalf("get source after reorder: %v", err)
	}
	if after.ImageTag != before.ImageTag {
		t.Fatalf("out-of-range reorder mutated source: before=%+v after=%+v", before, after)
	}
}

func TestP15_HandleUpdateItemImageIndex_IndexZeroRejectedWithoutMutation(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	for _, idx := range []string{"0", "1"} {
		req := httptest.NewRequest("POST", "/", bytes.NewReader(p15JPEG()))
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleSetItemImageByIndex(rec, req, env.itemID, "Backdrop", idx)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload %s: expected 204, got %d", idx, rec.Code)
		}
	}
	beforeItem, err := env.st.GetItem(env.itemID, "", false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	beforePath := env.fetcher.ImageFilePath(env.itemID, "Backdrop")
	beforeBytes, err := os.ReadFile(beforePath)
	if err != nil {
		t.Fatalf("read legacy image: %v", err)
	}

	req := httptest.NewRequest("POST", "/?newIndex=1", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Backdrop", "0")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("index-zero reorder: expected 400, got %d", rec.Code)
	}
	afterItem, err := env.st.GetItem(env.itemID, "", false)
	if err != nil {
		t.Fatalf("get item after reorder: %v", err)
	}
	if afterItem.BackdropImageTag != beforeItem.BackdropImageTag {
		t.Fatalf("index-zero reorder changed legacy tag: before=%q after=%q", beforeItem.BackdropImageTag, afterItem.BackdropImageTag)
	}
	afterBytes, err := os.ReadFile(env.fetcher.ImageFilePath(env.itemID, "Backdrop"))
	if err != nil || !bytes.Equal(afterBytes, beforeBytes) {
		t.Fatalf("index-zero reorder changed legacy bytes: err=%v", err)
	}
}

func TestP15_HandleGetUserImageOfficial(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

	decoded, err = decodeBase64Bounded("QQ==", 1)
	if err != nil || string(decoded) != "A" {
		t.Fatalf("padded decode at cap: decoded=%q err=%v", decoded, err)
	}
	if _, err := decodeBase64Bounded("QUJD", 2); err == nil {
		t.Fatalf("expected error when decoded output exceeds small cap")
	}
	if _, err := decodeBase64Bounded("QQ==", 0); err == nil {
		t.Fatalf("expected error for zero output cap")
	}
}
