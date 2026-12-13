package admin

// Targeted rescans must be surgical. These tests drive the real webhook and the
// real console route over httptest with a real SQLite store, a real LocalFS media
// tree and a recording storage.Backend, so "the unrelated sibling was never read"
// is observed at the storage boundary instead of inferred from the store.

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
// listed, and can hold listing open to keep a scan running on purpose.
type listRecorder struct {
	*storage.LocalFS

	mu     sync.Mutex
	listed []string
	gate   chan struct{}
}

func (b *listRecorder) ListDir(ctx context.Context, relDir string) ([]storage.Entry, error) {
	b.mu.Lock()
	b.listed = append(b.listed, relDir)
	gate := b.gate
	b.mu.Unlock()
	if gate != nil {
		<-gate
	}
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

// hold blocks every listing until release, which keeps one scan in the running
// state for the conflict cases without sleeping.
func (b *listRecorder) hold() {
	b.mu.Lock()
	if b.gate == nil {
		b.gate = make(chan struct{})
	}
	b.mu.Unlock()
}

func (b *listRecorder) release() {
	b.mu.Lock()
	gate := b.gate
	b.gate = nil
	b.mu.Unlock()
	if gate != nil {
		close(gate)
	}
}

// targetedEnv is one scanned movie library plus the handlers under test.
type targetedEnv struct {
	h        *Handler
	st       *store.Store
	be       *listRecorder
	scanner  *metadata.Scanner
	mediaDir string
	adminTok string
}

// newTargetedEnv builds a movie library with two sibling folders and scans it, so
// a later targeted rescan has something it must not touch.
func newTargetedEnv(t *testing.T) *targetedEnv {
	t.Helper()
	root := t.TempDir()
	media := filepath.Join(root, "media")
	data := filepath.Join(root, "data")
	for _, rel := range []string{
		"Movies/Known Film (2020)/Known Film (2020).mp4",
		"Movies/Other Film (2019)/Other Film (2019).mp4",
	} {
		full := filepath.Join(media, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte("MP4_"+rel), 0o640); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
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
	// about scan scope, so no assertion may depend on the outside world.
	upstream := httptest.NewServer(http.HandlerFunc(http.NotFound))
	t.Cleanup(upstream.Close)
	fetcher := metadata.NewFetcher(filepath.Join(data, "images"), nil)
	fetcher.SetLocalTestServer(upstream.URL)

	scanner := metadata.NewScanner(st, be, fetcher)
	// A scan started by an async case must finish before the store is closed.
	t.Cleanup(func() { waitScanIdle(t, scanner) })
	if err := scanner.ScanSync(context.Background(), false); err != nil {
		t.Fatalf("seed scan: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = data
	cfg.SecretsPath = filepath.Join(data, "secrets.yml")
	cfg.Libraries = []config.LibraryConfig{{Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(cfg, st, be, scanner, nil, nil, serverID)

	u, err := st.CreateUser("parent", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sess, err := st.CreateSession(u.ID, "Test", "TestDevice", "dev-targeted", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	be.reset()
	return &targetedEnv{h: h, st: st, be: be, scanner: scanner, mediaDir: media, adminTok: sess.Token}
}

// writeMovie adds one movie folder holding a single playable file.
func (e *targetedEnv) writeMovie(t *testing.T, folder string) string {
	t.Helper()
	rel := "Movies/" + folder + "/" + folder + ".mp4"
	full := filepath.Join(e.mediaDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", folder, err)
	}
	if err := os.WriteFile(full, []byte("MP4_"+folder), 0o640); err != nil {
		t.Fatalf("write %s: %v", folder, err)
	}
	return store.DeterministicID("movie:" + rel)
}

// rescan drives the real webhook from loopback, the way a host-side hook would.
func (e *targetedEnv) rescan(t *testing.T, query, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(http.MethodPost, "/internal/rescan"+query, nil)
	} else {
		req = httptest.NewRequest(http.MethodPost, "/internal/rescan"+query, bytes.NewBufferString(body))
	}
	req.RemoteAddr = "127.0.0.1:5555"
	rec := httptest.NewRecorder()
	e.h.HandleInternalRescan(rec, req)
	return rec
}

// adminScan drives the console route with the admin session cookie/header.
func (e *targetedEnv) adminScan(t *testing.T, query, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(http.MethodPost, "/admin/api/scan"+query, nil)
	} else {
		req = httptest.NewRequest(http.MethodPost, "/admin/api/scan"+query, bytes.NewBufferString(body))
	}
	req.Header.Set("X-Emby-Token", e.adminTok)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// scanAnswer mirrors the JSON both scan endpoints answer with.
type scanAnswer struct {
	OK      bool     `json:"ok"`
	Error   string   `json:"error"`
	Started bool     `json:"started"`
	Paths   []string `json:"paths"`
	Result  *struct {
		Paths        []string `json:"paths"`
		ScannedFiles int      `json:"scanned_files"`
		AddedIDs     []string `json:"added_ids"`
		UpdatedIDs   []string `json:"updated_ids"`
		RemovedIDs   []string `json:"removed_ids"`
	} `json:"result"`
	Scan *metadata.ScanStatus `json:"scan"`
}

func decodeScanAnswer(t *testing.T, rec *httptest.ResponseRecorder) scanAnswer {
	t.Helper()
	var out scanAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode answer %q: %v", rec.Body.String(), err)
	}
	return out
}

// waitScanIdle blocks until no scan holds the scanner, so a test never reads or
// closes state a background scan is still writing.
func waitScanIdle(t *testing.T, sc *metadata.Scanner) {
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

// TestTargetedRescanSyncByQueryPath pins the ?path=&wait=1 form: one folder is
// scanned, the new movie is reported as added, and no sibling is ever listed.
func TestTargetedRescanSyncByQueryPath(t *testing.T) {
	e := newTargetedEnv(t)
	wantID := e.writeMovie(t, "New Film (2024)")
	e.be.reset()

	rec := e.rescan(t, "?path=Movies/New%20Film%20(2024)&wait=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sync targeted rescan = %d %s, want 200", rec.Code, rec.Body.String())
	}
	out := decodeScanAnswer(t, rec)
	if !out.OK || out.Result == nil {
		t.Fatalf("answer = %s, want ok with a result", rec.Body.String())
	}
	if len(out.Result.AddedIDs) != 1 || out.Result.AddedIDs[0] != wantID {
		t.Fatalf("added_ids = %v, want [%s]", out.Result.AddedIDs, wantID)
	}
	if _, err := e.st.GetItem(wantID, "", false); err != nil {
		t.Fatalf("new movie %s not stored: %v", wantID, err)
	}
	if outside := e.be.outsideTarget("Movies/New Film (2024)"); len(outside) != 0 {
		t.Fatalf("targeted rescan listed unrelated folders: %v", outside)
	}

	// The pre-existing movies are untouched: no prune, no update, no extra row.
	for _, folder := range []string{"Known Film (2020)", "Other Film (2019)"} {
		id := store.DeterministicID("movie:Movies/" + folder + "/" + folder + ".mp4")
		if _, err := e.st.GetItem(id, "", false); err != nil {
			t.Fatalf("%s was pruned by a targeted rescan: %v", folder, err)
		}
	}
}

// TestTargetedRescanSyncByJSONBody pins the JSON form, including the wait flag.
func TestTargetedRescanSyncByJSONBody(t *testing.T) {
	e := newTargetedEnv(t)
	wantID := e.writeMovie(t, "Body Film (2022)")
	e.be.reset()

	body := `{"paths":["Movies/Body Film (2022)"],"wait":true}`
	rec := e.rescan(t, "", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("json targeted rescan = %d %s, want 200", rec.Code, rec.Body.String())
	}
	out := decodeScanAnswer(t, rec)
	if !out.OK || out.Result == nil || len(out.Result.AddedIDs) != 1 || out.Result.AddedIDs[0] != wantID {
		t.Fatalf("answer = %s, want added_ids [%s]", rec.Body.String(), wantID)
	}
	if outside := e.be.outsideTarget("Movies/Body Film (2022)"); len(outside) != 0 {
		t.Fatalf("targeted rescan listed unrelated folders: %v", outside)
	}

	// The singular "path" field is accepted too, and the two spellings are merged.
	second := e.writeMovie(t, "Second Film (2021)")
	e.be.reset()
	rec = e.rescan(t, "", `{"path":"Movies/Second Film (2021)"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("async json rescan = %d %s, want 202", rec.Code, rec.Body.String())
	}
	out = decodeScanAnswer(t, rec)
	if !out.OK || !out.Started || len(out.Paths) != 1 || out.Paths[0] != "Movies/Second Film (2021)" {
		t.Fatalf("answer = %s, want started with the given paths", rec.Body.String())
	}
	waitScanIdle(t, e.scanner)
	if _, err := e.st.GetItem(second, "", false); err != nil {
		t.Fatalf("async targeted rescan did not add %s: %v", second, err)
	}
}

// TestTargetedRescanAsyncTargeted pins the fire-and-forget form a hook uses.
func TestTargetedRescanAsyncTargeted(t *testing.T) {
	e := newTargetedEnv(t)
	wantID := e.writeMovie(t, "Async Film (2023)")
	e.be.reset()

	rec := e.rescan(t, "?path=Movies/Async%20Film%20(2023)", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("async targeted rescan = %d %s, want 202", rec.Code, rec.Body.String())
	}
	out := decodeScanAnswer(t, rec)
	if !out.OK || !out.Started {
		t.Fatalf("answer = %s, want started true", rec.Body.String())
	}
	if len(out.Paths) != 1 || out.Paths[0] != "Movies/Async Film (2023)" {
		t.Fatalf("paths = %v, want the scanned path back", out.Paths)
	}
	waitScanIdle(t, e.scanner)
	if _, err := e.st.GetItem(wantID, "", false); err != nil {
		t.Fatalf("async targeted rescan did not add %s: %v", wantID, err)
	}
	if outside := e.be.outsideTarget("Movies/Async Film (2023)"); len(outside) != 0 {
		t.Fatalf("async targeted rescan listed unrelated folders: %v", outside)
	}
}

// TestTargetedRescanRejectsInvalidPath pins the 400 for a traversal, an unmapped
// path and a path inside a library that does not exist.
func TestTargetedRescanRejectsInvalidPath(t *testing.T) {
	e := newTargetedEnv(t)

	for _, path := range []string{
		"../etc/passwd",           // traversal
		"/etc/passwd",             // outside every configured library
		"Movies/../../etc/passwd", // traversal with a mapped prefix
		"Shows/Not%20A%20Library", // no such library on this server
	} {
		for _, wait := range []string{"", "&wait=1"} {
			rec := e.rescan(t, "?path="+path+wait, "")
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("path %q%s = %d %s, want 400", path, wait, rec.Code, rec.Body.String())
			}
			out := decodeScanAnswer(t, rec)
			if out.OK || out.Error == "" {
				t.Fatalf("path %q%s body = %s, want ok=false with an error", path, wait, rec.Body.String())
			}
		}
	}
	if len(e.be.listings()) != 0 {
		t.Fatalf("a rejected path still listed %v", e.be.listings())
	}
}

// TestTargetedRescanRejectsMalformedJSON pins that an empty body stays valid while
// a broken one is refused.
func TestTargetedRescanRejectsMalformedJSON(t *testing.T) {
	e := newTargetedEnv(t)

	rec := e.rescan(t, "", `{"paths":[`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed body = %d %s, want 400", rec.Code, rec.Body.String())
	}
	out := decodeScanAnswer(t, rec)
	if out.OK || out.Error != "invalid json body" {
		t.Fatalf("answer = %s, want the invalid-json error", rec.Body.String())
	}

	// An empty body is the common case and must keep working.
	rec = e.rescan(t, "", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("empty body = %d %s, want 202", rec.Code, rec.Body.String())
	}
	waitScanIdle(t, e.scanner)
	// A whitespace-only body is just as empty.
	rec = e.rescan(t, "", "  \n\t ")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("blank body = %d %s, want 202", rec.Code, rec.Body.String())
	}
	waitScanIdle(t, e.scanner)
}

// TestTargetedRescanConflictWhileBusy pins 409 while another scan holds the slot.
func TestTargetedRescanConflictWhileBusy(t *testing.T) {
	e := newTargetedEnv(t)
	e.be.hold()
	if !e.scanner.TriggerAsync(false) {
		e.be.release()
		t.Fatal("could not start the background scan the conflict case needs")
	}
	t.Cleanup(e.be.release)

	rec := e.rescan(t, "?path=Movies/Known%20Film%20(2020)&wait=1", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("busy targeted rescan = %d %s, want 409", rec.Code, rec.Body.String())
	}
	out := decodeScanAnswer(t, rec)
	if out.OK || out.Error == "" {
		t.Fatalf("busy answer = %s, want ok=false with an error", rec.Body.String())
	}
	rec = e.rescan(t, "?wait=1", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("busy full rescan = %d %s, want 409", rec.Code, rec.Body.String())
	}
	e.be.release()
	waitScanIdle(t, e.scanner)
}

// TestTargetedRescanSyncFullScan pins that wait=1 without paths still runs and
// answers a full synchronous scan.
func TestTargetedRescanSyncFullScan(t *testing.T) {
	e := newTargetedEnv(t)

	rec := e.rescan(t, "?wait=1", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("sync full rescan = %d %s, want 200", rec.Code, rec.Body.String())
	}
	out := decodeScanAnswer(t, rec)
	if !out.OK || out.Scan == nil {
		t.Fatalf("answer = %s, want ok with a scan", rec.Body.String())
	}
	if out.Scan.Running {
		t.Fatalf("synchronous scan answered while still running: %+v", out.Scan)
	}
	if !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

// TestTargetedRescanWithoutScanner pins the degraded answers of a handler that was
// wired without a scanner.
func TestTargetedRescanWithoutScanner(t *testing.T) {
	e := newTargetedEnv(t)
	bare := NewHandler(e.h.cfg, e.st, e.be, nil, nil, nil, "server-bare")

	call := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/internal/rescan"+query, nil)
		req.RemoteAddr = "127.0.0.1:5555"
		rec := httptest.NewRecorder()
		bare.HandleInternalRescan(rec, req)
		return rec
	}
	if rec := call(""); rec.Code != http.StatusAccepted {
		t.Fatalf("no scanner, async = %d, want 202", rec.Code)
	}
	if rec := call("?wait=1"); rec.Code != http.StatusOK {
		t.Fatalf("no scanner, sync = %d, want 200", rec.Code)
	}
	out := decodeScanAnswer(t, call("?wait=1"))
	if !out.OK || out.Started {
		t.Fatalf("no scanner answer = %+v, want ok true and started false", out)
	}
}

// TestAdminTargetedScanTrigger pins the console route: ?path= starts a targeted
// scan and an unmapped path answers 400 instead of silently falling back.
func TestAdminTargetedScanTrigger(t *testing.T) {
	e := newTargetedEnv(t)
	wantID := e.writeMovie(t, "Console Film (2018)")
	e.be.reset()

	rec := e.adminScan(t, "?path=Movies/Console%20Film%20(2018)", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("console targeted scan = %d %s, want 200", rec.Code, rec.Body.String())
	}
	out := decodeScanAnswer(t, rec)
	if !out.Started || out.Scan == nil {
		t.Fatalf("answer = %s, want started true with a status", rec.Body.String())
	}
	if len(out.Paths) != 1 || out.Paths[0] != "Movies/Console Film (2018)" {
		t.Fatalf("paths = %v, want the scanned path back", out.Paths)
	}
	waitScanIdle(t, e.scanner)
	if _, err := e.st.GetItem(wantID, "", false); err != nil {
		t.Fatalf("console targeted scan did not add %s: %v", wantID, err)
	}
	if outside := e.be.outsideTarget("Movies/Console Film (2018)"); len(outside) != 0 {
		t.Fatalf("console targeted scan listed unrelated folders: %v", outside)
	}

	rec = e.adminScan(t, "?path=../etc/passwd", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("console invalid path = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if out := decodeScanAnswer(t, rec); out.OK || out.Error == "" {
		t.Fatalf("invalid path body = %s, want ok=false with an error", rec.Body.String())
	}

	// Not an admin: the route keeps its existing 401 gate.
	req := httptest.NewRequest(http.MethodPost, "/admin/api/scan?path=Movies/Known%20Film%20(2020)", nil)
	rec = httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous console scan = %d, want 401", rec.Code)
	}
}
