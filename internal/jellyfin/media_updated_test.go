package jellyfin

// POST /Library/Media/Updated is the Sonarr/Radarr webhook. It used to trigger a
// full library scan and a bare "library changed" event. These tests pin the
// targeted behaviour: only the reported folder is scanned, the ids that actually
// changed reach a real /socket client, and the trickplay memo drops exactly those
// items. A legacy or container-mapped path still degrades to the old behaviour.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// listRecorder wraps LocalFS so a test can assert exactly which folders a scan
// listed: a targeted rescan must never walk an unrelated sibling.
type listRecorder struct {
	*storage.LocalFS

	mu     sync.Mutex
	listed []string
}

func (b *listRecorder) ListDir(ctx context.Context, relDir string) ([]storage.Entry, error) {
	b.mu.Lock()
	b.listed = append(b.listed, relDir)
	b.mu.Unlock()
	return b.LocalFS.ListDir(ctx, relDir)
}

func (b *listRecorder) reset() {
	b.mu.Lock()
	b.listed = nil
	b.mu.Unlock()
}

func (b *listRecorder) listings() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.listed...)
}

// outsideTarget returns the listed folders that are neither the target itself nor
// below it: a targeted rescan must leave that list empty.
func (b *listRecorder) outsideTarget(target string) []string {
	target = strings.Trim(target, "/")
	var out []string
	for _, rel := range b.listings() {
		rel = strings.Trim(rel, "/")
		if rel == target || strings.HasPrefix(rel, target+"/") {
			continue
		}
		out = append(out, rel)
	}
	return out
}

// mediaUpdatedEnv is one scanned movie library plus the handler under test.
type mediaUpdatedEnv struct {
	h        *Handler
	st       *store.Store
	be       *listRecorder
	scanner  *metadata.Scanner
	adminTok string
	mediaDir string
}

// newMediaUpdatedEnv builds a movie library holding one existing folder and scans
// it, so a later webhook has an unrelated sibling it must not touch.
func newMediaUpdatedEnv(t *testing.T) *mediaUpdatedEnv {
	t.Helper()
	root := t.TempDir()
	media := filepath.Join(root, "media")
	data := filepath.Join(root, "data")
	if err := writeMovieTree(t, media, "Known Film (2020)"); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(data, "images"), 0o750); err != nil {
		t.Fatalf("mkdir images: %v", err)
	}

	local, err := storage.NewLocalFS(media)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	be := &listRecorder{LocalFS: local}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SyncLibraries([]store.Library{
		{ID: store.DeterministicID("library:Movies"), Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	// Every upstream metadata API is repointed at a local 404 server: this test is
	// about scan scope and events, so nothing may depend on the outside world.
	upstream := httptest.NewServer(http.HandlerFunc(http.NotFound))
	t.Cleanup(upstream.Close)
	fetcher := metadata.NewFetcher(filepath.Join(data, "images"), nil)
	fetcher.SetLocalTestServer(upstream.URL)

	scanner := metadata.NewScanner(st, be, fetcher)
	// A scan started by a webhook must finish before the store is closed.
	t.Cleanup(func() { waitMediaScanIdle(t, scanner) })
	if err := scanner.ScanSync(context.Background(), false); err != nil {
		t.Fatalf("seed scan: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = data
	cfg.Libraries = []config.LibraryConfig{{Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(cfg, st, be, fetcher, scanner, serverID)
	t.Cleanup(h.Close)

	u, err := st.CreateUser("parent", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sess, err := st.CreateSession(u.ID, "Test", "TestDevice", "dev-media-updated", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := st.UpdateUserPermissions(u.ID, nil, 0); err != nil {
		t.Fatalf("user permissions: %v", err)
	}
	be.reset()
	return &mediaUpdatedEnv{h: h, st: st, be: be, scanner: scanner, adminTok: sess.Token, mediaDir: media}
}

// writeMovieTree creates one movie folder with a single playable file.
func writeMovieTree(t *testing.T, media, folder string) error {
	t.Helper()
	full := filepath.Join(media, "Movies", folder, folder+".mp4")
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return err
	}
	return os.WriteFile(full, []byte("MP4_"+folder), 0o640)
}

func movieID(folder string) string {
	return store.DeterministicID("movie:Movies/" + folder + "/" + folder + ".mp4")
}

// postMediaUpdated drives the real webhook route with the admin session.
func (e *mediaUpdatedEnv) postMediaUpdated(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(http.MethodPost, "/Library/Media/Updated", nil)
	} else {
		req = httptest.NewRequest(http.MethodPost, "/Library/Media/Updated", bytes.NewBufferString(body))
	}
	req.Header.Set("X-Emby-Token", e.adminTok)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// newMediaUpdatedServer serves the handler over real TCP so /socket can be dialled.
func (e *mediaUpdatedEnv) newServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	return srv
}

// awaitLibraryChanged reads frames until a LibraryChanged event arrives, skipping
// the keep-alive traffic the hub interleaves.
func awaitLibraryChanged(t *testing.T, c *wsTestConn) wsLibraryChanged {
	t.Helper()
	deadline := time.Now().Add(wsTestTimeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatal("no LibraryChanged message arrived")
		}
		msg, err := c.readTextMessage(remaining)
		if err != nil {
			t.Fatalf("waiting for LibraryChanged: %v", err)
		}
		if msg.MessageType != "LibraryChanged" {
			continue
		}
		var data wsLibraryChanged
		if err := json.Unmarshal(msg.Data, &data); err != nil {
			t.Fatalf("decode LibraryChanged %s: %v", string(msg.Data), err)
		}
		return data
	}
}

// waitMediaScanIdle blocks until no scan holds the scanner.
func waitMediaScanIdle(t *testing.T, sc *metadata.Scanner) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if !sc.Status().Running {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("scanner still running after 30s: %+v", sc.Status())
}

// awaitTrickplayMiss waits for the memo entry to be dropped, which only the scan's
// change hook can do.
func awaitTrickplayMiss(t *testing.T, h *Handler, id, why string) {
	t.Helper()
	deadline := time.Now().Add(wsTestTimeout)
	for time.Now().Before(deadline) {
		if _, ok := h.trickplayCacheGet(id); !ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s: trickplay cache for %s was not invalidated", why, id)
}

// TestMediaUpdatedTargetedScan pins the headline case: a webhook naming a new movie
// file scans only that movie and pushes its concrete id to the sockets.
func TestMediaUpdatedTargetedScan(t *testing.T) {
	t.Parallel()
	e := newMediaUpdatedEnv(t)
	srv := e.newServer(t)

	conn := dialWSSocket(t, srv, e.adminTok, nil)
	conn.greet(t)
	awaitClientCount(t, e.h.WSHub(), 1)

	if err := writeMovieTree(t, e.mediaDir, "New Film (2024)"); err != nil {
		t.Fatalf("write new movie: %v", err)
	}
	wantID := movieID("New Film (2024)")
	e.be.reset()

	body := `{"Updates":[{"Path":"/Movies/New Film (2024)/New Film (2024).mp4","UpdateType":"Created"}]}`
	if rec := e.postMediaUpdated(t, body); rec.Code != http.StatusNoContent {
		t.Fatalf("Media/Updated = %d %s, want 204", rec.Code, rec.Body.String())
	}

	changed := awaitLibraryChanged(t, conn)
	if len(changed.ItemsAdded) != 1 || changed.ItemsAdded[0] != wantID {
		t.Fatalf("ItemsAdded = %v, want [%s] (frame had %+v)", changed.ItemsAdded, wantID, changed)
	}
	if changed.ItemsUpdated == nil || changed.ItemsRemoved == nil {
		t.Fatalf("id lists must be empty arrays, not null: %+v", changed)
	}
	if len(changed.ItemsUpdated) != 0 || len(changed.ItemsRemoved) != 0 {
		t.Fatalf("unexpected updated/removed ids: %+v", changed)
	}
	if _, err := e.st.GetItem(wantID, "", false); err != nil {
		t.Fatalf("targeted scan did not add %s: %v", wantID, err)
	}

	// The existing sibling was never even listed.
	if outside := e.be.outsideTarget("Movies/New Film (2024)"); len(outside) != 0 {
		t.Fatalf("targeted scan listed unrelated folders: %v", outside)
	}
	if _, err := e.st.GetItem(movieID("Known Film (2020)"), "", false); err != nil {
		t.Fatalf("unrelated movie was pruned: %v", err)
	}
	waitMediaScanIdle(t, e.scanner)
}

// TestMediaUpdatedUnmappedPath pins that a container-mapped or legacy path still
// answers 204 and still wakes the clients with a bare event.
func TestMediaUpdatedUnmappedPath(t *testing.T) {
	t.Parallel()
	e := newMediaUpdatedEnv(t)
	srv := e.newServer(t)

	conn := dialWSSocket(t, srv, e.adminTok, nil)
	conn.greet(t)
	awaitClientCount(t, e.h.WSHub(), 1)

	body := `{"Updates":[{"Path":"/unmapped/x","UpdateType":"Created"}]}`
	if rec := e.postMediaUpdated(t, body); rec.Code != http.StatusNoContent {
		t.Fatalf("unmapped path = %d %s, want 204", rec.Code, rec.Body.String())
	}
	changed := awaitLibraryChanged(t, conn)
	if len(changed.ItemsAdded) != 0 || len(changed.ItemsUpdated) != 0 || len(changed.ItemsRemoved) != 0 {
		t.Fatalf("fallback event must carry no ids: %+v", changed)
	}
	waitMediaScanIdle(t, e.scanner)

	// Malformed and absent bodies are just as tolerant: a webhook must never fail.
	if rec := e.postMediaUpdated(t, `{"Updates":[`); rec.Code != http.StatusNoContent {
		t.Fatalf("malformed body = %d %s, want 204", rec.Code, rec.Body.String())
	}
	if rec := e.postMediaUpdated(t, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("empty body = %d %s, want 204", rec.Code, rec.Body.String())
	}
	waitMediaScanIdle(t, e.scanner)
}

// TestMediaUpdatedRejectsNonAdmin keeps the existing authorization gate.
func TestMediaUpdatedRejectsNonAdmin(t *testing.T) {
	t.Parallel()
	e := newMediaUpdatedEnv(t)
	u, err := e.st.CreateUser("kid", "secret456", false, "auto")
	if err != nil {
		t.Fatalf("create plain user: %v", err)
	}
	sess, err := e.st.CreateSession(u.ID, "Test", "KidBox", "dev-kid-mu", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/Library/Media/Updated", bytes.NewBufferString(`{"Updates":[]}`))
	req.Header.Set("X-Emby-Token", sess.Token)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin webhook = %d, want 403", rec.Code)
	}
}

// TestMediaUpdatedTrickplayInvalidation pins the change hook itself: an item the
// scan refreshed or pruned loses its trickplay memo entry.
func TestMediaUpdatedTrickplayInvalidation(t *testing.T) {
	t.Parallel()
	e := newMediaUpdatedEnv(t)
	target := "Movies/Known Film (2020)"
	id := movieID("Known Film (2020)")

	// Updated: the file grows, so the targeted scan reports an updated id.
	e.h.trickplayCacheSet(id, nil)
	if _, ok := e.h.trickplayCacheGet(id); !ok {
		t.Fatal("trickplay cache did not accept the seed entry")
	}
	full := filepath.Join(e.mediaDir, "Movies", "Known Film (2020)", "Known Film (2020).mp4")
	if err := os.WriteFile(full, []byte("MP4_KNOWN_FILM_REPLACED_WITH_A_LONGER_BODY"), 0o640); err != nil {
		t.Fatalf("rewrite movie: %v", err)
	}
	if started, err := e.scanner.TriggerPathsAsync([]string{target}, false, false); err != nil || !started {
		t.Fatalf("targeted rescan = (%v, %v), want started", started, err)
	}
	awaitTrickplayMiss(t, e.h, id, "updated")
	if _, err := e.st.GetItem(id, "", false); err != nil {
		t.Fatalf("updated movie disappeared: %v", err)
	}

	// Removed: with another movie still present at the library root (proving the
	// share is mounted), removing Known Film prunes only that movie and drops its
	// cached trickplay entry.
	keepDir := filepath.Join(e.mediaDir, "Movies", "Keep Film (2021)")
	if err := os.MkdirAll(keepDir, 0o755); err != nil {
		t.Fatalf("mkdir keep movie: %v", err)
	}
	if err := os.WriteFile(filepath.Join(keepDir, "Keep Film (2021).mp4"), []byte("MP4_KEEP_FILM"), 0o640); err != nil {
		t.Fatalf("write keep movie: %v", err)
	}
	e.h.trickplayCacheSet(id, nil)
	if _, ok := e.h.trickplayCacheGet(id); !ok {
		t.Fatal("trickplay cache did not accept the second seed entry")
	}
	if err := os.RemoveAll(filepath.Join(e.mediaDir, "Movies", "Known Film (2020)")); err != nil {
		t.Fatalf("remove movie folder: %v", err)
	}
	if started, err := e.scanner.TriggerPathsAsync([]string{target}, false, false); err != nil || !started {
		t.Fatalf("targeted rescan = (%v, %v), want started", started, err)
	}
	awaitTrickplayMiss(t, e.h, id, "removed")
	waitMediaScanIdle(t, e.scanner)
	if _, err := e.st.GetItem(id, "", false); err == nil {
		t.Fatalf("removed movie %s was not pruned", id)
	}
}
