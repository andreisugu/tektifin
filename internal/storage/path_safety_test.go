package storage

// Traversal rejection must be per path segment, not per substring: a real media
// name such as "Once Upon a Time... in Hollywood (2019).mkv" contains ".." but
// never traverses, while "..", "a/../b" and "../secret" must still be refused by
// both backends.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const ellipsisName = "Once Upon a Time... in Hollywood (2019).mkv"

// ellipsisTree writes a title whose filename carries an ellipsis.
func ellipsisTree(t *testing.T) (*LocalFS, string, []byte) {
	t.Helper()
	root := t.TempDir()
	payload := []byte("0123456789ELLIPSIS_MEDIA_PAYLOAD")
	rel := "Movies/" + ellipsisName
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, payload, 0o640); err != nil {
		t.Fatalf("write: %v", err)
	}
	lfs, err := NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	return lfs, rel, payload
}

func TestLocalFSAcceptsEllipsisFilename(t *testing.T) {
	lfs, rel, payload := ellipsisTree(t)
	ctx := context.Background()

	entries, err := lfs.ListDir(ctx, "Movies")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != ellipsisName {
		t.Fatalf("ListDir did not return the ellipsis title: %+v", entries)
	}

	got, total, err := lfs.ReadRange(ctx, rel, 0, 3)
	if err != nil {
		t.Fatalf("ReadRange rejected %q: %v", rel, err)
	}
	if string(got) != string(payload[:4]) || total != int64(len(payload)) {
		t.Fatalf("ReadRange returned %q total=%d", string(got), total)
	}

	small, err := lfs.ReadSmallFile(ctx, rel, 1024)
	if err != nil || string(small) != string(payload) {
		t.Fatalf("ReadSmallFile: %q %v", string(small), err)
	}

	rec := httptest.NewRecorder()
	if err := lfs.ProxyStream(rec, httptest.NewRequest(http.MethodGet, "/Videos/x/stream", nil), rel, ""); err != nil {
		t.Fatalf("ProxyStream rejected %q: %v", rel, err)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != string(payload) {
		t.Fatalf("ProxyStream = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestLocalFSStillRejectsTraversalAfterEllipsisFix(t *testing.T) {
	lfs, _, _ := ellipsisTree(t)
	ctx := context.Background()
	for _, rel := range []string{"..", "../secret", "sub/../../secret", "Movies/../secret", `a\b`, "Movies/\x00evil"} {
		if _, _, err := lfs.ReadRange(ctx, rel, 0, 8); err == nil {
			t.Fatalf("ReadRange accepted traversal %q", rel)
		}
		rec := httptest.NewRecorder()
		if err := lfs.ProxyStream(rec, httptest.NewRequest(http.MethodGet, "/s", nil), rel, ""); err == nil {
			t.Fatalf("ProxyStream accepted traversal %q", rel)
		}
		if err := lfs.PutFile(ctx, rel, []byte("pwned"), ""); err == nil {
			t.Fatalf("PutFile accepted traversal %q", rel)
		}
	}
}

// webdavEllipsisServer answers PROPFIND/GET for a title with an ellipsis in its name.
func webdavEllipsisServer(t *testing.T, payload []byte) *httptest.Server {
	t.Helper()
	escaped := "/Media/Movies/Once%20Upon%20a%20Time...%20in%20Hollywood%20(2019).mkv"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/Media/Movies/</D:href>
    <D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
  </D:response>
  <D:response>
    <D:href>` + escaped + `</D:href>
    <D:propstat><D:prop><D:getcontentlength>` + itoa(len(payload)) + `</D:getcontentlength></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
  </D:response>
</D:multistatus>`))
		case http.MethodGet:
			if r.Header.Get("Range") == "bytes=0-3" {
				w.Header().Set("Content-Range", "bytes 0-3/"+itoa(len(payload)))
				w.Header().Set("Accept-Ranges", "bytes")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[:4])
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestWebDAVAcceptsEllipsisFilename(t *testing.T) {
	payload := []byte("0123456789ELLIPSIS_WEBDAV_PAYLOAD")
	srv := webdavEllipsisServer(t, payload)
	c, err := NewClient(srv.URL+"/Media", "u", "p", "http://192.0.2.10:8080", "0123456789abcdef0123456789abcdef", time.Hour)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	rel := "Movies/" + ellipsisName

	entries, err := c.ListDir(context.Background(), "Movies")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != ellipsisName {
		t.Fatalf("ListDir did not return the ellipsis title: %+v", entries)
	}

	got, total, err := c.ReadRange(context.Background(), rel, 0, 3)
	if err != nil {
		t.Fatalf("ReadRange rejected %q: %v", rel, err)
	}
	if string(got) != string(payload[:4]) || total != int64(len(payload)) {
		t.Fatalf("ReadRange returned %q total=%d", string(got), total)
	}

	rec := httptest.NewRecorder()
	if err := c.ProxyStream(rec, httptest.NewRequest(http.MethodGet, "/Videos/x/stream", nil), rel, ""); err != nil {
		t.Fatalf("ProxyStream rejected %q: %v", rel, err)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != string(payload) {
		t.Fatalf("ProxyStream = %d body=%q", rec.Code, rec.Body.String())
	}

	signed, err := c.SignStreamURL(rel, time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatalf("SignStreamURL rejected %q: %v", rel, err)
	}
	if !strings.Contains(signed, "Once%20Upon%20a%20Time...%20in%20Hollywood") {
		t.Fatalf("signed URL lost the filename: %s", signed)
	}
}

func TestWebDAVStillRejectsTraversalAfterEllipsisFix(t *testing.T) {
	srv := webdavEllipsisServer(t, []byte("payload"))
	c, err := NewClient(srv.URL+"/Media", "u", "p", "http://192.0.2.10:8080", "0123456789abcdef0123456789abcdef", time.Hour)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	for _, rel := range []string{"..", "../secret", "a/../b", "Movies/../etc/passwd"} {
		if _, err := c.SignStreamURL(rel, time.Unix(1_800_000_000, 0)); err == nil {
			t.Fatalf("SignStreamURL accepted traversal %q", rel)
		}
		if _, _, err := c.ReadRange(context.Background(), rel, 0, 8); err == nil {
			t.Fatalf("ReadRange accepted traversal %q", rel)
		}
		if _, err := c.ReadSmallFile(context.Background(), rel, 1024); err == nil {
			t.Fatalf("ReadSmallFile accepted traversal %q", rel)
		}
		rec := httptest.NewRecorder()
		if err := c.ProxyStream(rec, httptest.NewRequest(http.MethodGet, "/s", nil), rel, ""); err == nil {
			t.Fatalf("ProxyStream accepted traversal %q", rel)
		}
	}
}
