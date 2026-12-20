package jellyfin

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// batch2Env is a one-movie library wired to a handler whose config and media
// backend each test can override.
type batch2Env struct {
	h     *Handler
	st    *store.Store
	cfg   *config.Config
	tok   string
	movie string
}

func newBatch2Env(t *testing.T, tweak func(*config.Config), backend storage.Backend) *batch2Env {
	t.Helper()
	cfg := config.DefaultConfig()
	if tweak != nil {
		tweak(cfg)
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(cfg, st, backend, metadata.NewFetcher(t.TempDir(), nil), nil, serverID)

	u, err := st.CreateUser("parent", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	libID := store.DeterministicID("library:Movies")
	if err := st.SyncLibraries([]store.Library{
		{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	movie := store.DeterministicID("movie:Movies/Range/Range.mkv")
	if err := st.UpsertItem(&store.Item{
		ID: movie, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Range",
		RelPath: "Movies/Range/Range.mkv", Container: "mkv", SizeBytes: 32, Year: 2024,
	}); err != nil {
		t.Fatalf("upsert movie: %v", err)
	}
	sess, err := st.CreateSession(u.ID, "Test", "TestDevice", "dev-batch2", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return &batch2Env{h: h, st: st, cfg: cfg, tok: sess.Token, movie: movie}
}

func (e *batch2Env) get(path, token string, hdr map[string]string, remoteAddr string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// signingBackend stands in for the WebDAV client: only the signing methods
// are reached by the redirect path, and they record the base URL they were given.
type signingBackend struct {
	storage.Backend
	lastBase string
	calls    int
}

func (s *signingBackend) CanSignStream() bool { return true }

func (s *signingBackend) SignStreamURLWithBase(baseURL, relPath string, _ time.Time) (string, error) {
	s.lastBase = baseURL
	s.calls++
	return baseURL + "/stream/" + relPath, nil
}

// TestUntrustedPeerCannotSpoofForwardedHeaders pins P4-2: a caller talking to the
// server directly cannot use X-Real-IP / X-Forwarded-For to pick its own identity.
func TestUntrustedPeerCannotSpoofForwardedHeaders(t *testing.T) {
	t.Parallel()
	e := newBatch2Env(t, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:9999"
	req.Header.Set("X-Real-IP", "192.168.1.55")
	req.Header.Set("X-Forwarded-For", "198.51.100.7, 192.168.1.55")

	if got := e.h.clientIP(req); got != "203.0.113.5" {
		t.Fatalf("clientIP from untrusted peer = %q, want the direct peer 203.0.113.5", got)
	}
	if e.h.onLAN(req) {
		t.Fatal("untrusted peer claimed a home-LAN address through X-Real-IP")
	}
	if e.h.shouldUseLANRedirect(req, nil) {
		t.Fatal("untrusted peer was granted the LAN redirect")
	}

	// The auth limiter must also key on the real peer, so rotating spoofed headers
	// buys no extra attempts.
	for i := 0; i < authRateLimitMax; i++ {
		body := bytes.NewBufferString(`{"Username":"ghost","Pw":"nope"}`)
		post := httptest.NewRequest(http.MethodPost, "/Users/AuthenticateByName", body)
		post.RemoteAddr = "203.0.113.5:9999"
		post.Header.Set("X-Real-IP", "198.51.100."+strconv.Itoa(i+1))
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, post)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	post := httptest.NewRequest(http.MethodPost, "/Users/AuthenticateByName", bytes.NewBufferString(`{"Username":"ghost","Pw":"nope"}`))
	post.RemoteAddr = "203.0.113.5:9999"
	post.Header.Set("X-Real-IP", "198.51.100.250")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, post)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt %d = %d, want 429 because spoofed headers must not reset the bucket", authRateLimitMax+1, rec.Code)
	}
}

// TestTrustedProxyHonorsForwardedHeaders pins the other half of P4-2: behind the
// loopback Nginx the forwarded client address is believed.
func TestTrustedProxyHonorsForwardedHeaders(t *testing.T) {
	t.Parallel()
	e := newBatch2Env(t, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Real-IP", "192.168.1.55")
	if got := e.h.clientIP(req); got != "192.168.1.55" {
		t.Fatalf("clientIP via trusted loopback = %q, want 192.168.1.55", got)
	}
	if !e.h.onLAN(req) {
		t.Fatal("trusted proxy did not get LAN treatment for a 192.168.1.x client")
	}

	// Without forwarded headers the peer itself is the answer.
	bare := httptest.NewRequest(http.MethodGet, "/", nil)
	bare.RemoteAddr = "127.0.0.1:12345"
	if got := e.h.clientIP(bare); got != "127.0.0.1" {
		t.Fatalf("clientIP with no headers = %q", got)
	}

	// IPv6 loopback and a bare-IP trusted_proxies entry are accepted too.
	ipv6 := httptest.NewRequest(http.MethodGet, "/", nil)
	ipv6.RemoteAddr = "[::1]:12345"
	ipv6.Header.Set("X-Forwarded-For", "198.51.100.42")
	if got := e.h.clientIP(ipv6); got != "198.51.100.42" {
		t.Fatalf("clientIP via ::1 = %q", got)
	}

	custom := newBatch2Env(t, func(c *config.Config) {
		c.TrustedProxies = []string{"10.0.0.7"}
	}, nil)
	fromProxy := httptest.NewRequest(http.MethodGet, "/", nil)
	fromProxy.RemoteAddr = "10.0.0.7:5555"
	fromProxy.Header.Set("X-Real-IP", "198.51.100.9")
	if got := custom.h.clientIP(fromProxy); got != "198.51.100.9" {
		t.Fatalf("bare-IP trusted proxy entry not honored: %q", got)
	}
	notProxy := httptest.NewRequest(http.MethodGet, "/", nil)
	notProxy.RemoteAddr = "10.0.0.8:5555"
	notProxy.Header.Set("X-Real-IP", "198.51.100.9")
	if got := custom.h.clientIP(notProxy); got != "10.0.0.8" {
		t.Fatalf("unlisted proxy entry was trusted: %q", got)
	}
}

// TestLANRedirectUsesConfiguredCIDRs pins the configurable home subnet: a custom
// lan_cidrs entry drives the redirect URL, and nothing is hardcoded to 192.168.1.x.
func TestLANRedirectUsesConfiguredCIDRs(t *testing.T) {
	t.Parallel()
	backend := &signingBackend{}
	e := newBatch2Env(t, func(c *config.Config) {
		c.LANStreamBaseURL = "http://10.20.0.5:8080"
		c.StreamBaseURL = "http://192.0.2.10:8080"
		c.LANCIDRs = []string{"10.20.0.0/16"}
	}, backend)

	path := "/Videos/" + e.movie + "/stream"
	rec := e.get(path, e.tok, nil, "10.20.5.7:4444")
	if rec.Code != http.StatusFound {
		t.Fatalf("LAN client = %d, want 302 (body=%s)", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "http://10.20.0.5:8080/") {
		t.Fatalf("LAN redirect Location = %q, want the configured LAN base URL", loc)
	}
	if backend.lastBase != "http://10.20.0.5:8080" {
		t.Fatalf("signed base = %q", backend.lastBase)
	}

	// Outside the configured CIDR the public base URL is used instead.
	offLAN := e.get(path, e.tok, nil, "10.21.5.7:4444")
	if offLAN.Code != http.StatusFound {
		t.Fatalf("off-LAN client = %d, want 302", offLAN.Code)
	}
	if loc := offLAN.Header().Get("Location"); !strings.HasPrefix(loc, "http://192.0.2.10:8080/") {
		t.Fatalf("off-LAN Location = %q, want the public base URL", loc)
	}

	// The old hardcoded 192.168.1.x subnet no longer redirects once lan_cidrs is set.
	if got := e.h.shouldUseLANRedirect(httptest.NewRequest(http.MethodGet, "/", nil), nil); got {
		t.Fatal("empty RemoteAddr was treated as LAN")
	}
	legacy := httptest.NewRequest(http.MethodGet, path, nil)
	legacy.RemoteAddr = "192.168.1.55:1234"
	if e.h.shouldUseLANRedirect(legacy, nil) {
		t.Fatal("hardcoded 192.168.1.x still matched after lan_cidrs was overridden")
	}
}

// TestCORSAllowlist pins P4-3: the wildcard stays the default, and a configured
// allowlist echoes only matching origins.
func TestCORSAllowlist(t *testing.T) {
	t.Parallel()
	wildcard := newBatch2Env(t, nil, nil)
	rec := wildcard.get("/System/Ping", "", map[string]string{"Origin": "http://example.test"}, "203.0.113.5:1234")
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("default ACAO = %q, want *", got)
	}

	// An explicit "*" entry keeps wildcard behaviour.
	star := newBatch2Env(t, func(c *config.Config) { c.CORSAllowedOrigins = []string{"*"} }, nil)
	if got := star.get("/System/Ping", "", map[string]string{"Origin": "http://a.test"}, "").Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("explicit * ACAO = %q, want *", got)
	}

	e := newBatch2Env(t, func(c *config.Config) {
		c.CORSAllowedOrigins = []string{"https://Fladder.example", "http://10.0.0.9:8096"}
	}, nil)
	allowed := e.get("/System/Ping", "", map[string]string{"Origin": "https://fladder.example"}, "203.0.113.5:1234")
	if got := allowed.Header().Get("Access-Control-Allow-Origin"); got != "https://fladder.example" {
		t.Fatalf("allowed origin ACAO = %q, want the echoed origin", got)
	}
	if vary := allowed.Header().Get("Vary"); !strings.Contains(vary, "Origin") {
		t.Fatalf("allowed origin Vary = %q, want Origin", vary)
	}

	denied := e.get("/System/Ping", "", map[string]string{"Origin": "https://evil.example"}, "203.0.113.5:1234")
	if got := denied.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("disallowed origin ACAO = %q, want none", got)
	}
	// A request without an Origin header never gets a wildcard it did not negotiate.
	noOrigin := e.get("/System/Ping", "", nil, "203.0.113.5:1234")
	if got := noOrigin.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("originless request ACAO = %q, want none", got)
	}
}

// TestLocalFSRangeStreaming is the end-to-end proof that the LocalFS backend
// (Batch 2C) is wired into the Jellyfin handler: a Range request is answered from
// disk with 206 and the exact bytes.
func TestLocalFSRangeStreaming(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	payload := []byte("0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(filepath.Join(root, "Movies", "Range"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Movies", "Range", "Range.mkv"), payload, 0640); err != nil {
		t.Fatal(err)
	}
	local, err := storage.NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	e := newBatch2Env(t, nil, local)

	rec := e.get("/Videos/"+e.movie+"/stream", e.tok, map[string]string{"Range": "bytes=0-15"}, "203.0.113.5:1234")
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("range request = %d, want 206 (body=%s)", rec.Code, rec.Body.String())
	}
	body, _ := io.ReadAll(rec.Body)
	if !bytes.Equal(body, payload[:16]) {
		t.Fatalf("range body = %q, want %q", body, payload[:16])
	}
	if cr := rec.Header().Get("Content-Range"); cr != "bytes 0-15/32" {
		t.Fatalf("Content-Range = %q", cr)
	}
	if ar := rec.Header().Get("Accept-Ranges"); ar != "bytes" {
		t.Fatalf("Accept-Ranges = %q", ar)
	}

	// The whole file is served without a Range header, which is the fast path.
	full := e.get("/Videos/"+e.movie+"/stream", e.tok, nil, "203.0.113.5:1234")
	if full.Code != http.StatusOK {
		t.Fatalf("full request = %d, want 200", full.Code)
	}
	if body, _ := io.ReadAll(full.Body); !bytes.Equal(body, payload) {
		t.Fatalf("full body = %q", body)
	}
}
