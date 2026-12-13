package storage

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSignStreamURLMatchesLighttpdContract(t *testing.T) {
	secret := "0123456789abcdef0123456789abcdef"
	c, err := NewClient(
		"http://192.0.2.10:8080/Media",
		"u", "p",
		"http://192.0.2.10:8080",
		secret,
		time.Hour,
	)
	if err != nil {
		t.Fatal(err)
	}
	fixed := time.Unix(1700000000, 0).UTC()
	rel := "Shows/The Mentalist/Season 02/The Mentalist - S02E01 - Redemption (1080p).mkv"
	signed, err := c.SignStreamURL(rel, fixed)
	if err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	// Lighttpd decodes uri.path before regex matching in stream-auth.lua
	decodedPath := u.Path
	parts := strings.SplitN(strings.TrimPrefix(decodedPath, "/stream/"), "/", 3)
	if len(parts) != 3 {
		t.Fatalf("unexpected signed path %q", decodedPath)
	}
	gotSig, gotExpHex, gotRel := parts[0], parts[1], parts[2]
	if gotRel != rel {
		t.Fatalf("decoded rel mismatch: got %q want %q", gotRel, rel)
	}
	if gotExpHex != "6553ff10" {
		t.Fatalf("unexpected expHex %q", gotExpHex)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(gotExpHex + ":" + gotRel))
	wantSig := hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("sig mismatch: got %q want %q", gotSig, wantSig)
	}

	// Path traversal must be rejected
	if _, err := c.SignStreamURL("Shows/../../etc/passwd", fixed); err == nil {
		t.Fatalf("expected error on path traversal")
	}
}

func TestListDirAndRangeProxy(t *testing.T) {
	payload := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.WriteHeader(http.StatusMultiStatus)
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<D:multistatus xmlns:D="DAV:">
  <D:response>
    <D:href>/Media/Shows/</D:href>
    <D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
  </D:response>
  <D:response>
    <D:href>/Media/Shows/The%20Mentalist/</D:href>
    <D:propstat><D:prop><D:resourcetype><D:collection/></D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
  </D:response>
  <D:response>
    <D:href>/Media/Shows/Test%20File.mkv</D:href>
    <D:propstat><D:prop><D:getcontentlength>36</D:getcontentlength><D:getlastmodified>Mon, 07 Dec 2026 12:00:00 GMT</D:getlastmodified></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>
  </D:response>
</D:multistatus>`))
		case http.MethodGet:
			if r.Header.Get("Range") == "bytes=10-19" {
				w.Header().Set("Content-Range", "bytes 10-19/36")
				w.Header().Set("Accept-Ranges", "bytes")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[10:20])
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		}
	}))
	defer srv.Close()

	c, err := NewClient(srv.URL+"/Media", "u", "p", "", "", time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	entries, err := c.ListDir(context.Background(), "Shows")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %+v", entries)
	}
	if !entries[0].IsDir || entries[0].Name != "The Mentalist" || entries[0].RelPath != "Shows/The Mentalist" {
		t.Fatalf("bad dir entry: %+v", entries[0])
	}
	if entries[1].IsDir || entries[1].Size != 36 || entries[1].Name != "Test File.mkv" {
		t.Fatalf("bad file entry: %+v", entries[1])
	}

	chunk, total, err := c.ReadRange(context.Background(), "Shows/Test File.mkv", 10, 19)
	if err != nil || string(chunk) != "ABCDEFGHIJ" || total != 36 {
		t.Fatalf("ReadRange mismatch: %q total=%d err=%v", string(chunk), total, err)
	}

	// Test ProxyStream Range passthrough
	req := httptest.NewRequest(http.MethodGet, "/Videos/abc/stream", nil)
	req.Header.Set("Range", "bytes=10-19")
	rec := httptest.NewRecorder()
	if err := c.ProxyStream(rec, req, "Shows/Test File.mkv", "video/x-matroska"); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "ABCDEFGHIJ" || rec.Header().Get("Content-Range") != "bytes 10-19/36" {
		t.Fatalf("ProxyStream mismatch: code=%d body=%q cr=%q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Range"))
	}
}
