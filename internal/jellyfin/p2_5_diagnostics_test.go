package jellyfin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

func newP25Handler(t *testing.T) (*Handler, string) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	return &Handler{cfg: cfg, now: time.Now}, cfg.DataDir
}

func p25Do(t *testing.T, h *Handler, method, target string, u *store.User, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, body)
	if u != nil {
		req = withAuth(req, u, nil, ClientMeta{})
	}
	trimmed := strings.TrimRight(req.URL.Path, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	lower := strings.ToLower(trimmed)
	rec := httptest.NewRecorder()
	if !h.routeP2Diagnostics(rec, req, splitPath(trimmed), splitPath(lower), lower) {
		t.Fatalf("P2-5 route was not handled: %s %s", method, target)
	}
	return rec
}

func p25Admin() *store.User  { return &store.User{ID: "admin-user", IsAdmin: true} }
func p25Viewer() *store.User { return &store.User{ID: "viewer-user", IsAdmin: false} }

func p25Write(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func p25Decode(t *testing.T, rec *httptest.ResponseRecorder, value any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), value); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
}

func TestP2_5ServerLogsListFiltersAndSorts(t *testing.T) {
	h, dataDir := newP25Handler(t)
	rec := p25Do(t, h, http.MethodGet, "/System/Logs", p25Admin(), nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("missing log directory = %d %q, want 200 []", rec.Code, rec.Body.String())
	}

	logsDir := filepath.Join(dataDir, "logs")
	p25Write(t, filepath.Join(logsDir, "old.log"), []byte("old"))
	p25Write(t, filepath.Join(logsDir, "new.txt"), []byte("newest"))
	p25Write(t, filepath.Join(logsDir, "ignored.json"), []byte("ignored"))
	if err := os.Mkdir(filepath.Join(logsDir, "directory.log"), 0o750); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(dataDir, "outside.txt")
	p25Write(t, outside, []byte("outside"))
	if err := os.Symlink(outside, filepath.Join(logsDir, "symlink.log")); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-time.Hour)
	newTime := time.Now()
	if err := os.Chtimes(filepath.Join(logsDir, "old.log"), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(logsDir, "new.txt"), newTime, newTime); err != nil {
		t.Fatal(err)
	}

	rec = p25Do(t, h, http.MethodGet, "/system/logs", p25Admin(), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var files []LogFile
	p25Decode(t, rec, &files)
	if len(files) != 2 || files[0].Name != "new.txt" || files[1].Name != "old.log" {
		t.Fatalf("log files = %+v, want newest.txt then old.log", files)
	}
	if files[0].Size != int64(len("newest")) || files[0].DateCreated == "" || files[0].DateModified == "" {
		t.Fatalf("log metadata = %+v", files[0])
	}
}

func TestP2_5ServerLogsCapAndAdminCheck(t *testing.T) {
	h, dataDir := newP25Handler(t)
	logsDir := filepath.Join(dataDir, "logs")
	for i := 0; i < 70; i++ {
		p25Write(t, filepath.Join(logsDir, fmt.Sprintf("log-%02d.log", i)), []byte{byte(i)})
	}
	rec := p25Do(t, h, http.MethodGet, "/System/Logs", p25Viewer(), nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer list status = %d, want 403", rec.Code)
	}
	rec = p25Do(t, h, http.MethodGet, "/System/Logs", p25Admin(), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin list status = %d", rec.Code)
	}
	var files []LogFile
	p25Decode(t, rec, &files)
	if len(files) != 64 {
		t.Fatalf("log count = %d, want 64", len(files))
	}
}

func TestP2_5LogFileReadAndTraversalDefense(t *testing.T) {
	h, dataDir := newP25Handler(t)
	logsDir := filepath.Join(dataDir, "logs")
	p25Write(t, filepath.Join(logsDir, "server.log"), []byte("log line\n"))

	rec := p25Do(t, h, http.MethodGet, "/System/Logs/Log?name=server.log", p25Admin(), nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "log line\n" {
		t.Fatalf("read log = %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if rec = p25Do(t, h, http.MethodGet, "/System/Logs/Log?name=missing.log", p25Admin(), nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing log status = %d, want 404", rec.Code)
	}
	if rec = p25Do(t, h, http.MethodGet, "/System/Logs/Log?name=", p25Admin(), nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty name status = %d, want 400", rec.Code)
	}

	for _, name := range []string{"../secret", `..\\secret`, "a/b", `a\\b`, "foo..bar", "bad\x00name"} {
		target := "/System/Logs/Log?name=" + url.QueryEscape(name)
		if rec = p25Do(t, h, http.MethodGet, target, p25Admin(), nil); rec.Code != http.StatusBadRequest {
			t.Errorf("unsafe name %q status = %d, want 400", name, rec.Code)
		}
	}

	outside := filepath.Join(dataDir, "secret.txt")
	p25Write(t, outside, []byte("do not disclose"))
	if err := os.Symlink(outside, filepath.Join(logsDir, "escape.log")); err != nil {
		t.Fatal(err)
	}
	rec = p25Do(t, h, http.MethodGet, "/System/Logs/Log?name=escape.log", p25Admin(), nil)
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "do not disclose") {
		t.Fatalf("escaping symlink = %d %q", rec.Code, rec.Body.String())
	}
	if rec = p25Do(t, h, http.MethodGet, "/System/Logs/Log?name=server.log", p25Viewer(), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer read status = %d, want 403", rec.Code)
	}
}

func TestP2_5LogFileSizeCap(t *testing.T) {
	h, dataDir := newP25Handler(t)
	logsDir := filepath.Join(dataDir, "logs")
	p25Write(t, filepath.Join(logsDir, "large.log"), bytes.Repeat([]byte{'x'}, 2*1024*1024+17))
	rec := p25Do(t, h, http.MethodGet, "/System/Logs/Log?name=large.log", p25Admin(), nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 2*1024*1024 {
		t.Fatalf("large log = status %d, body %d bytes", rec.Code, rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Length"); got != fmt.Sprint(2*1024*1024) {
		t.Fatalf("Content-Length = %q", got)
	}
}

func TestP2_5ActivityLogQueryAndBoundedRing(t *testing.T) {
	h, _ := newP25Handler(t)
	base := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	times := []time.Time{base, base.Add(time.Second), base.Add(2 * time.Second)}
	index := 0
	h.now = func() time.Time {
		value := times[index]
		index++
		return value
	}
	h.RecordActivity("first", "test", "overview one", "", "Information")
	h.RecordActivity("second", "test", "overview two", "user-1", "Warning")
	h.RecordActivity("third", "test", "overview three", "user-2", "Error")

	rec := p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries?limit=2", p25Admin(), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("activity status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var result ActivityLogEntryQueryResult
	p25Decode(t, rec, &result)
	if result.TotalRecordCount != 3 || result.StartIndex != 0 || len(result.Items) != 2 || result.Items[0].Name != "third" || result.Items[1].Name != "second" {
		t.Fatalf("activity page = %+v", result)
	}

	rec = p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries?startIndex=1&limit=1", p25Admin(), nil)
	p25Decode(t, rec, &result)
	if result.TotalRecordCount != 3 || result.StartIndex != 1 || len(result.Items) != 1 || result.Items[0].Name != "second" {
		t.Fatalf("activity offset = %+v", result)
	}

	minDate := url.QueryEscape((base.Add(time.Second)).Format(time.RFC3339Nano))
	rec = p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries?minDate="+minDate, p25Admin(), nil)
	p25Decode(t, rec, &result)
	if result.TotalRecordCount != 2 || len(result.Items) != 2 {
		t.Fatalf("minDate result = %+v", result)
	}
	rec = p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries?hasUserId=true", p25Admin(), nil)
	p25Decode(t, rec, &result)
	if result.TotalRecordCount != 2 {
		t.Fatalf("hasUserId=true result = %+v", result)
	}
	rec = p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries?hasUserId=false", p25Admin(), nil)
	p25Decode(t, rec, &result)
	if result.TotalRecordCount != 1 || result.Items[0].Name != "first" {
		t.Fatalf("hasUserId=false result = %+v", result)
	}
	if rec = p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries?limit=nope", p25Admin(), nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid limit status = %d, want 400", rec.Code)
	}
	if rec = p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries", p25Viewer(), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer activity status = %d, want 403", rec.Code)
	}

	h.now = func() time.Time { return base }
	for i := 0; i < 300; i++ {
		h.RecordActivity(fmt.Sprintf("event-%d", i), "test", "bounded", "user-1", "Information")
	}
	rec = p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries?limit=1000", p25Admin(), nil)
	p25Decode(t, rec, &result)
	if result.TotalRecordCount > 256 || len(result.Items) > 256 {
		t.Fatalf("ring exceeded bound: total=%d items=%d", result.TotalRecordCount, len(result.Items))
	}
}

func TestP2_5ClientLogUploadSizeAndPruning(t *testing.T) {
	h, dataDir := newP25Handler(t)
	rec := p25Do(t, h, http.MethodPost, "/ClientLog/Document", p25Viewer(), strings.NewReader("client line\n"))
	if rec.Code != http.StatusOK {
		t.Fatalf("client log status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var response ClientLogDocumentResponseDto
	p25Decode(t, rec, &response)
	if !strings.HasPrefix(response.FileName, "client_") || !strings.HasSuffix(response.FileName, ".log") {
		t.Fatalf("client log name = %q", response.FileName)
	}
	path := filepath.Join(dataDir, "logs", response.FileName)
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "client line\n" {
		t.Fatalf("client log body = %q, err = %v", body, err)
	}

	before := len(mustP25ClientLogs(t, dataDir))
	rec = p25Do(t, h, http.MethodPost, "/ClientLog/Document", p25Viewer(), bytes.NewReader(bytes.Repeat([]byte{'z'}, 512*1024+1)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized client log status = %d, want 413", rec.Code)
	}
	if after := len(mustP25ClientLogs(t, dataDir)); after != before {
		t.Fatalf("oversized upload changed file count from %d to %d", before, after)
	}
	unknownLength := io.LimitReader(bytes.NewReader(bytes.Repeat([]byte{'z'}, 512*1024+1)), 512*1024+1)
	rec = p25Do(t, h, http.MethodPost, "/ClientLog/Document", p25Viewer(), unknownLength)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("unknown-length oversized client log status = %d, want 413", rec.Code)
	}
	if after := len(mustP25ClientLogs(t, dataDir)); after != before {
		t.Fatalf("unknown-length oversized upload changed file count from %d to %d", before, after)
	}
	exactLength := io.LimitReader(bytes.NewReader(bytes.Repeat([]byte{'z'}, 512*1024)), 512*1024)
	rec = p25Do(t, h, http.MethodPost, "/ClientLog/Document", p25Viewer(), exactLength)
	if rec.Code != http.StatusOK {
		t.Fatalf("exact-size client log status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}

	pruneHandler, pruneData := newP25Handler(t)
	logsDir := filepath.Join(pruneData, "logs")
	for i := 0; i < 16; i++ {
		name := fmt.Sprintf("client_%03d_old.log", i)
		path := filepath.Join(logsDir, name)
		p25Write(t, path, []byte(name))
		old := time.Now().Add(-time.Duration(100-i) * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	rec = p25Do(t, pruneHandler, http.MethodPost, "/ClientLog/Document", p25Viewer(), strings.NewReader("new"))
	if rec.Code != http.StatusOK {
		t.Fatalf("pruning upload status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := len(mustP25ClientLogs(t, pruneData)); got != 16 {
		t.Fatalf("client log count after pruning = %d, want 16", got)
	}
	if _, err := os.Stat(filepath.Join(logsDir, "client_000_old.log")); !os.IsNotExist(err) {
		t.Fatalf("oldest client log was not pruned: %v", err)
	}
}

func mustP25ClientLogs(t *testing.T, dataDir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dataDir, "logs"))
	if err != nil {
		t.Fatalf("read client logs: %v", err)
	}
	out := make([]os.DirEntry, 0)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "client_") && strings.HasSuffix(entry.Name(), ".log") {
			out = append(out, entry)
		}
	}
	return out
}

func TestP2_5BitrateTestSizesAndValidation(t *testing.T) {
	h, _ := newP25Handler(t)
	rec := p25Do(t, h, http.MethodGet, "/Playback/BitrateTest", p25Viewer(), nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 102400 {
		t.Fatalf("default bitrate = %d, %d bytes", rec.Code, rec.Body.Len())
	}
	if rec.Header().Get("Content-Type") != "application/octet-stream" || rec.Header().Get("Content-Length") != "102400" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("bitrate headers = %+v", rec.Header())
	}
	rec = p25Do(t, h, http.MethodGet, "/Playback/BitrateTest?size=32769", p25Viewer(), nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 32769 {
		t.Fatalf("custom bitrate = %d, %d bytes", rec.Code, rec.Body.Len())
	}
	first := append([]byte(nil), rec.Body.Bytes()...)
	rec = p25Do(t, h, http.MethodGet, "/Playback/BitrateTest?size=32769", p25Viewer(), nil)
	if !bytes.Equal(first, rec.Body.Bytes()) || rec.Body.Len() != 32769 {
		t.Fatal("bitrate response is not deterministic")
	}
	rec = p25Do(t, h, http.MethodGet, "/Playback/BitrateTest?size=1", p25Viewer(), nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 1 {
		t.Fatalf("one-byte bitrate = %d, %d bytes", rec.Code, rec.Body.Len())
	}
	for _, size := range []string{"0", "-1", "100000001", "not-a-number"} {
		rec = p25Do(t, h, http.MethodGet, "/Playback/BitrateTest?size="+size, p25Viewer(), nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("size %q status = %d, want 400", size, rec.Code)
		}
		// Official Jellyfin returns a JSON validation ProblemDetails.
		ct := strings.ToLower(strings.TrimSpace(strings.Split(rec.Header().Get("Content-Type"), ";")[0]))
		if ct != "application/json" {
			t.Errorf("size %q content-type = %q, want application/json", size, ct)
		}
		var problem map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
			t.Errorf("size %q: body is not JSON: %v", size, err)
		} else if problem["status"] != float64(400) {
			t.Errorf("size %q: problem status = %v, want 400", size, problem["status"])
		}
	}
	if rec = p25Do(t, h, http.MethodGet, "/Playback/BitrateTest", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous bitrate status = %d, want 401", rec.Code)
	}
}

func TestP2_5ActivityRingRaceSafety(t *testing.T) {
	h, _ := newP25Handler(t)
	h.now = func() time.Time { return time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC) }
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				h.RecordActivity(fmt.Sprintf("worker-%d-event-%d", worker, i), "race", "bounded", "user-1", "Information")
			}
		}(worker)
	}
	for i := 0; i < 20; i++ {
		rec := p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries?limit=100", p25Admin(), nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("concurrent activity query = %d", rec.Code)
		}
	}
	wg.Wait()
	rec := p25Do(t, h, http.MethodGet, "/System/ActivityLog/Entries?limit=1000", p25Admin(), nil)
	var result ActivityLogEntryQueryResult
	p25Decode(t, rec, &result)
	if result.TotalRecordCount > 256 || len(result.Items) > 256 {
		t.Fatalf("race ring exceeded bound: total=%d items=%d", result.TotalRecordCount, len(result.Items))
	}
}
