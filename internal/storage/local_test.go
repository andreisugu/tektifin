package storage

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestLocalFS(t *testing.T) (*LocalFS, string) {
	t.Helper()
	root := t.TempDir()
	mustWrite := func(rel string, data []byte) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0750); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, data, 0640); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	mustWrite("Shows/Breaking Bad/Season 01/Breaking Bad S01E01.mkv", bytes.Repeat([]byte("A"), 64))
	mustWrite("Shows/Breaking Bad/poster.jpg", bytes.Repeat([]byte("P"), 48))
	mustWrite("Shows/Breaking Bad/.hidden-junk", []byte("skip me"))
	mustWrite("movies/Harry Potter.mkv", []byte("0123456789abcdefghij"))

	lfs, err := NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	return lfs, lfs.Root()
}

func TestNewLocalFSRejectsEmptyAndMissing(t *testing.T) {
	if _, err := NewLocalFS("   "); err == nil {
		t.Fatal("expected error for empty root")
	}
	if _, err := NewLocalFS(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("expected error for missing root")
	}
	f := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(f, []byte("x"), 0640); err != nil {
		t.Fatal(err)
	}
	if _, err := NewLocalFS(f); err == nil {
		t.Fatal("expected error for non-directory root")
	}
}

func TestLocalFSListDir(t *testing.T) {
	lfs, _ := newTestLocalFS(t)
	ctx := context.Background()

	root, err := lfs.ListDir(ctx, "")
	if err != nil {
		t.Fatalf("ListDir root: %v", err)
	}
	if len(root) != 2 || root[0].Name != "Shows" || root[1].Name != "movies" {
		t.Fatalf("unexpected root listing: %+v", root)
	}
	if !root[0].IsDir {
		t.Fatalf("expected Shows to be a directory")
	}

	sub, err := lfs.ListDir(ctx, "Shows/Breaking Bad")
	if err != nil {
		t.Fatalf("ListDir sub: %v", err)
	}
	var names []string
	for _, e := range sub {
		names = append(names, e.Name)
		if strings.HasPrefix(e.Name, ".") {
			t.Fatalf("hidden dotfile leaked into listing: %q", e.Name)
		}
	}
	if len(sub) != 2 {
		t.Fatalf("expected Season 01 + poster.jpg, got %v", names)
	}
	for _, e := range sub {
		if e.Name == "poster.jpg" {
			if e.IsDir || e.Size != 48 {
				t.Fatalf("bad poster entry: %+v", e)
			}
			if e.RelPath != "Shows/Breaking Bad/poster.jpg" {
				t.Fatalf("expected forward-slash relative path, got %q", e.RelPath)
			}
			if e.ModTime.IsZero() {
				t.Fatal("expected ModTime to be populated")
			}
		}
		if e.Name == "Season 01" && (!e.IsDir || e.RelPath != "Shows/Breaking Bad/Season 01") {
			t.Fatalf("bad season entry: %+v", e)
		}
	}

	missing, err := lfs.ListDir(ctx, "Shows/Nope/Nope")
	if err != nil {
		t.Fatalf("ListDir missing returned error: %v", err)
	}
	if missing != nil {
		t.Fatalf("expected nil for missing dir (WebDAV 404 parity), got %+v", missing)
	}
}

func TestLocalFSReadRange(t *testing.T) {
	lfs, _ := newTestLocalFS(t)
	ctx := context.Background()
	const rel = "movies/Harry Potter.mkv"

	data, total, err := lfs.ReadRange(ctx, rel, 0, 3)
	if err != nil {
		t.Fatalf("head range: %v", err)
	}
	if string(data) != "0123" || total != 20 {
		t.Fatalf("head range = %q total=%d", data, total)
	}

	data, total, err = lfs.ReadRange(ctx, rel, 5, 9)
	if err != nil {
		t.Fatalf("mid range: %v", err)
	}
	if string(data) != "56789" || total != 20 {
		t.Fatalf("mid range = %q total=%d", data, total)
	}

	data, total, err = lfs.ReadRange(ctx, rel, -4, 0)
	if err != nil {
		t.Fatalf("suffix range: %v", err)
	}
	if string(data) != "ghij" || total != 20 {
		t.Fatalf("suffix range = %q total=%d", data, total)
	}

	// Oversized request is clamped to the file, then capped at 16 MiB.
	big := filepath.Join(lfs.Root(), "big.bin")
	if err := os.WriteFile(big, nil, 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, 17*1024*1024); err != nil {
		t.Fatal(err)
	}
	data, total, err = lfs.ReadRange(ctx, "big.bin", 0, 17*1024*1024-1)
	if err != nil {
		t.Fatalf("capped range: %v", err)
	}
	if len(data) != 16*1024*1024 {
		t.Fatalf("expected 16 MiB cap, read %d bytes", len(data))
	}
	if total != 17*1024*1024 {
		t.Fatalf("expected total 17 MiB, got %d", total)
	}

	if _, _, err := lfs.ReadRange(ctx, "movies/missing.mkv", 0, 1); err == nil {
		t.Fatal("expected error reading missing file")
	}
}

func TestLocalFSReadSmallFile(t *testing.T) {
	lfs, _ := newTestLocalFS(t)
	ctx := context.Background()

	data, err := lfs.ReadSmallFile(ctx, "movies/Harry Potter.mkv", 0)
	if err != nil {
		t.Fatalf("ReadSmallFile: %v", err)
	}
	if string(data) != "0123456789abcdefghij" {
		t.Fatalf("unexpected contents %q", data)
	}

	data, err = lfs.ReadSmallFile(ctx, "movies/Harry Potter.mkv", 5)
	if err != nil {
		t.Fatalf("capped ReadSmallFile: %v", err)
	}
	if string(data) != "01234" {
		t.Fatalf("expected maxBytes cap, got %q", data)
	}

	if _, err := lfs.ReadSmallFile(ctx, "movies/missing.nfo", 0); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestLocalFSProxyStream(t *testing.T) {
	lfs, _ := newTestLocalFS(t)
	const rel = "movies/Harry Potter.mkv"

	rec := httptest.NewRecorder()
	if err := lfs.ProxyStream(rec, httptest.NewRequest(http.MethodGet, "/stream", nil), rel, ""); err != nil {
		t.Fatalf("ProxyStream: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if rec.Body.String() != "0123456789abcdefghij" {
		t.Fatalf("unexpected body %q", rec.Body.String())
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("missing Accept-Ranges: %v", rec.Header())
	}

	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	req.Header.Set("Range", "bytes=0-9")
	rec = httptest.NewRecorder()
	if err := lfs.ProxyStream(rec, req, rel, "video/x-matroska"); err != nil {
		t.Fatalf("ProxyStream range: %v", err)
	}
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206, got %d", rec.Code)
	}
	if rec.Body.String() != "0123456789" {
		t.Fatalf("unexpected range body %q", rec.Body.String())
	}
	if cr := rec.Header().Get("Content-Range"); cr != "bytes 0-9/20" {
		t.Fatalf("bad Content-Range %q", cr)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/x-matroska" {
		t.Fatalf("override Content-Type not applied: %q", ct)
	}

	rec = httptest.NewRecorder()
	if err := lfs.ProxyStream(rec, httptest.NewRequest(http.MethodHead, "/stream", nil), rel, ""); err != nil {
		t.Fatalf("ProxyStream HEAD: %v", err)
	}
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("bad HEAD response: code=%d body=%q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Length") != "20" {
		t.Fatalf("HEAD Content-Length = %q", rec.Header().Get("Content-Length"))
	}

	rec = httptest.NewRecorder()
	if err := lfs.ProxyStream(rec, httptest.NewRequest(http.MethodGet, "/stream", nil), "movies/missing.mkv", ""); err == nil {
		t.Fatal("expected error for missing file")
	}
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	if err := lfs.ProxyStream(rec, httptest.NewRequest(http.MethodGet, "/stream", nil), "../etc/passwd", ""); err == nil {
		t.Fatal("expected error for unsafe path")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestLocalFSPutFileAndPutRootPath(t *testing.T) {
	lfs, root := newTestLocalFS(t)
	ctx := context.Background()

	if err := lfs.PutFile(ctx, "movies/Harry Potter.srt", []byte("1\n00:00:01,000 --> 00:00:02,000\nhi\n"), "text/plain"); err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "movies", "Harry Potter.srt"))
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !strings.Contains(string(got), "hi") {
		t.Fatalf("unexpected contents %q", got)
	}

	if err := lfs.PutRootPath(ctx, "MediaServerData/Backups/tektifin.db.gz", []byte("backup"), ""); err != nil {
		t.Fatalf("PutRootPath: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "MediaServerData", "Backups", "tektifin.db.gz")); err != nil || string(b) != "backup" {
		t.Fatalf("PutRootPath read back: %q %v", b, err)
	}

	// Overwriting must be atomic: no leftover temp files, new content visible.
	if err := lfs.PutRootPath(ctx, "MediaServerData/Backups/tektifin.db.gz", []byte("backup-v2"), ""); err != nil {
		t.Fatalf("PutRootPath overwrite: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "MediaServerData", "Backups", "tektifin.db.gz")); err != nil || string(b) != "backup-v2" {
		t.Fatalf("overwrite read back: %q %v", b, err)
	}
	ents, err := os.ReadDir(filepath.Join(root, "MediaServerData", "Backups"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 {
		t.Fatalf("expected only the final file, found %d entries", len(ents))
	}

	if err := lfs.PutFile(ctx, "../escape.txt", []byte("nope"), ""); err == nil {
		t.Fatal("expected error for escaping PutFile")
	}
}

func TestLocalFSRejectsEscapes(t *testing.T) {
	lfs, root := newTestLocalFS(t)
	ctx := context.Background()

	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("top secret"), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "linked-secret.mkv")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linked-dir")); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}

	cases := []string{
		"../etc/passwd",
		"sub/../../secret",
		`a\b`,
		"linked-secret.mkv",
		"linked-dir/secret.txt",
	}
	for _, rel := range cases {
		if _, _, err := lfs.ReadRange(ctx, rel, 0, 10); err == nil {
			t.Fatalf("ReadRange accepted unsafe path %q", rel)
		}
		if _, err := lfs.ReadSmallFile(ctx, rel, 1024); err == nil {
			t.Fatalf("ReadSmallFile accepted unsafe path %q", rel)
		}
		rec := httptest.NewRecorder()
		if err := lfs.ProxyStream(rec, httptest.NewRequest(http.MethodGet, "/s", nil), rel, ""); err == nil {
			t.Fatalf("ProxyStream accepted unsafe path %q", rel)
		}
		if err := lfs.PutFile(ctx, rel, []byte("pwned"), ""); err == nil {
			t.Fatalf("PutFile accepted unsafe path %q", rel)
		}
		if err := lfs.PutRootPath(ctx, rel, []byte("pwned"), ""); err == nil {
			t.Fatalf("PutRootPath accepted unsafe path %q", rel)
		}
	}

	// The symlinked directory must still be listed but not traversable outside the root.
	if _, err := lfs.ListDir(ctx, "linked-dir"); err == nil {
		t.Fatal("ListDir followed a symlink out of the media root")
	}
	if b, err := os.ReadFile(secret); err != nil || string(b) != "top secret" {
		t.Fatalf("outside file was modified: %q %v", b, err)
	}
}

func TestLocalFSStreamSigningUnsupported(t *testing.T) {
	lfs, _ := newTestLocalFS(t)
	if lfs.CanSignStream() {
		t.Fatal("LocalFS must not claim stream signing support")
	}
	if _, err := lfs.SignStreamURL("movies/Harry Potter.mkv", time.Now()); err == nil {
		t.Fatal("expected SignStreamURL to fail")
	}
	if _, err := lfs.SignStreamURLWithBase("http://host", "movies/Harry Potter.mkv", time.Now()); err == nil {
		t.Fatal("expected SignStreamURLWithBase to fail")
	}
}
