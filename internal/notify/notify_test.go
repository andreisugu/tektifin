package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// recordedRequest captures what a test server received.
type recordedRequest struct {
	header http.Header
	body   []byte
}

// recordServer returns an httptest server that stores each request and
// responds with the given status.
func recordServer(t *testing.T, status int, rec *atomic.Value) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.Store(recordedRequest{header: r.Header.Clone(), body: body})
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func mustDispatcher(t *testing.T, targets []WebhookTarget, apprise AppriseConfig) *Dispatcher {
	t.Helper()
	d, err := NewDispatcher(targets, apprise)
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	return d
}

func testEvent() Event {
	return Event{
		Type:       EventPlaybackStart,
		Timestamp:  "2025-01-02T03:04:05Z",
		ServerName: "media",
		Title:      "Playback started",
		Message:    "Alice started watching Movie",
		Data:       map[string]any{"user": "alice", "item": "Movie"},
	}
}

func TestWebhookSignatureAndHeaders(t *testing.T) {
	var rec atomic.Value
	srv := recordServer(t, http.StatusNoContent, &rec)

	d := mustDispatcher(t, []WebhookTarget{{URL: srv.URL, Secret: "s3cr3t"}}, AppriseConfig{})
	if err := d.Dispatch(context.Background(), testEvent()); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}

	got, ok := rec.Load().(recordedRequest)
	if !ok {
		t.Fatal("server received no request")
	}

	// The signature must be the HMAC-SHA256 of the exact body bytes sent.
	mac := hmac.New(sha256.New, []byte("s3cr3t"))
	mac.Write(got.body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if sig := got.header.Get("X-Tektifin-Signature-256"); sig != want {
		t.Errorf("X-Tektifin-Signature-256 = %q, want %q", sig, want)
	}
	if ct := got.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if ua := got.header.Get("User-Agent"); ua != "Tektifin" {
		t.Errorf("User-Agent = %q", ua)
	}
	if ev := got.header.Get("X-Tektifin-Event"); ev != EventPlaybackStart {
		t.Errorf("X-Tektifin-Event = %q", ev)
	}

	// The body must round-trip as the event JSON.
	var ev Event
	if err := json.Unmarshal(got.body, &ev); err != nil {
		t.Fatalf("body is not valid event JSON: %v", err)
	}
	if ev.Type != EventPlaybackStart || ev.Title != "Playback started" || ev.ServerName != "media" || ev.Data["user"] != "alice" {
		t.Errorf("round-tripped event mismatch: %+v", ev)
	}
}

func TestWebhookNoSecretNoSignature(t *testing.T) {
	var rec atomic.Value
	srv := recordServer(t, http.StatusOK, &rec)

	d := mustDispatcher(t, []WebhookTarget{{URL: srv.URL}}, AppriseConfig{})
	if err := d.Dispatch(context.Background(), testEvent()); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	got := rec.Load().(recordedRequest)
	if sig := got.header.Get("X-Tektifin-Signature-256"); sig != "" {
		t.Errorf("unexpected signature header %q without secret", sig)
	}
}

func TestEventFiltering(t *testing.T) {
	var hitsStart, hitsAdded, hitsAll atomic.Int64
	mkServer := func(hits *atomic.Int64) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	srvStart := mkServer(&hitsStart)
	srvAdded := mkServer(&hitsAdded)
	srvAll := mkServer(&hitsAll)

	d := mustDispatcher(t, []WebhookTarget{
		{URL: srvStart.URL, Events: []string{EventPlaybackStart}},
		{URL: srvAdded.URL, Events: []string{EventLibraryAdded}},
		{URL: srvAll.URL}, // empty Events = wildcard
	}, AppriseConfig{})

	dispatch := func(eventType string) {
		t.Helper()
		ev := testEvent()
		ev.Type = eventType
		if err := d.Dispatch(context.Background(), ev); err != nil {
			t.Fatalf("Dispatch(%s): %v", eventType, err)
		}
	}

	dispatch(EventPlaybackStart)
	if hitsStart.Load() != 1 || hitsAdded.Load() != 0 || hitsAll.Load() != 1 {
		t.Errorf("playback.start: start=%d added=%d all=%d, want 1/0/1",
			hitsStart.Load(), hitsAdded.Load(), hitsAll.Load())
	}

	dispatch(EventPlaybackStop)
	if hitsStart.Load() != 1 || hitsAdded.Load() != 0 || hitsAll.Load() != 2 {
		t.Errorf("playback.stop: start=%d added=%d all=%d, want 1/0/2",
			hitsStart.Load(), hitsAdded.Load(), hitsAll.Load())
	}

	dispatch(EventLibraryAdded)
	if hitsStart.Load() != 1 || hitsAdded.Load() != 1 || hitsAll.Load() != 3 {
		t.Errorf("library.added: start=%d added=%d all=%d, want 1/1/3",
			hitsStart.Load(), hitsAdded.Load(), hitsAll.Load())
	}

	dispatch(EventAuthFailed)
	if hitsStart.Load() != 1 || hitsAdded.Load() != 1 || hitsAll.Load() != 4 {
		t.Errorf("auth.failed: start=%d added=%d all=%d, want 1/1/4",
			hitsStart.Load(), hitsAdded.Load(), hitsAll.Load())
	}
}

func TestApprisePayload(t *testing.T) {
	dispatch := func(t *testing.T, cfg AppriseConfig) map[string]any {
		t.Helper()
		var rec atomic.Value
		srv := recordServer(t, http.StatusOK, &rec)
		cfg.URL = srv.URL

		d := mustDispatcher(t, nil, cfg)
		if err := d.Dispatch(context.Background(), testEvent()); err != nil {
			t.Fatalf("Dispatch: %v", err)
		}
		got, ok := rec.Load().(recordedRequest)
		if !ok {
			t.Fatal("apprise server received no request")
		}
		if ct := got.header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type = %q", ct)
		}
		var payload map[string]any
		if err := json.Unmarshal(got.body, &payload); err != nil {
			t.Fatalf("apprise body is not JSON: %v", err)
		}
		return payload
	}

	t.Run("with tags", func(t *testing.T) {
		payload := dispatch(t, AppriseConfig{Tags: "media,alerts"})
		if payload["title"] != "Playback started" {
			t.Errorf("title = %v", payload["title"])
		}
		if payload["body"] != "Alice started watching Movie" {
			t.Errorf("body = %v", payload["body"])
		}
		if payload["tag"] != "media,alerts" {
			t.Errorf("tag = %v", payload["tag"])
		}
		if len(payload) != 3 {
			t.Errorf("unexpected extra keys: %v", payload)
		}
	})

	t.Run("without tags", func(t *testing.T) {
		payload := dispatch(t, AppriseConfig{})
		if _, ok := payload["tag"]; ok {
			t.Errorf("tag present although empty: %v", payload)
		}
		if len(payload) != 2 {
			t.Errorf("unexpected keys: %v", payload)
		}
	})
}

func TestValidateURL(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1:8000/notify",
		"https://example.com/hook",
		"http://apprise:8000/notify", // Docker service name
		"HTTP://EXAMPLE.COM/hook",
	} {
		if err := ValidateURL(raw); err != nil {
			t.Errorf("ValidateURL(%q) = %v, want nil", raw, err)
		}
	}
	for _, raw := range []string{
		"",
		"file:///etc/passwd",
		"gopher://example.com/",
		"ftp://example.com/x",
		"http://",
		"http://?foo=bar",
		"https://",
		"://broken",
	} {
		if err := ValidateURL(raw); err == nil {
			t.Errorf("ValidateURL(%q) = nil, want error", raw)
		}
	}
}

func TestNewDispatcherRejectsInvalidURLs(t *testing.T) {
	if _, err := NewDispatcher([]WebhookTarget{{URL: "file:///etc/passwd"}}, AppriseConfig{}); err == nil {
		t.Error("webhook with file:// scheme accepted")
	}
	if _, err := NewDispatcher(nil, AppriseConfig{URL: "gopher://example.com/"}); err == nil {
		t.Error("apprise with gopher:// scheme accepted")
	}
	if _, err := NewDispatcher([]WebhookTarget{{URL: ""}}, AppriseConfig{}); err == nil {
		t.Error("webhook with empty URL accepted")
	}
	if d, err := NewDispatcher(nil, AppriseConfig{}); err != nil || d == nil {
		t.Errorf("empty config: d=%v err=%v, want usable dispatcher", d, err)
	}
}

func TestDispatchNoTargets(t *testing.T) {
	d := mustDispatcher(t, nil, AppriseConfig{})
	if err := d.Dispatch(context.Background(), testEvent()); err != nil {
		t.Errorf("Dispatch with no targets = %v, want nil", err)
	}
}

func TestTimeoutHandling(t *testing.T) {
	// slowServer blocks briefly so a client-side timeout fires first. The
	// sleep is short because httptest.Server.Close waits for handlers.
	slowServer := func(t *testing.T) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(400 * time.Millisecond):
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	t.Run("caller context deadline", func(t *testing.T) {
		srv := slowServer(t)
		d := mustDispatcher(t, []WebhookTarget{{URL: srv.URL}}, AppriseConfig{})

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := d.Dispatch(ctx, testEvent())
		if err == nil {
			t.Fatal("Dispatch = nil, want context deadline error")
		}
		if !strings.Contains(err.Error(), "context deadline exceeded") {
			t.Errorf("error = %v, want context deadline exceeded", err)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Errorf("Dispatch took %v, want prompt cancellation", elapsed)
		}
	})

	t.Run("client timeout", func(t *testing.T) {
		srv := slowServer(t)
		d := mustDispatcher(t, []WebhookTarget{{URL: srv.URL}}, AppriseConfig{})
		d.client.Timeout = 150 * time.Millisecond // shrink the 8s bound for the test

		start := time.Now()
		err := d.Dispatch(context.Background(), testEvent())
		if err == nil {
			t.Fatal("Dispatch = nil, want client timeout error")
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Errorf("Dispatch took %v, want ~150ms", elapsed)
		}
	})
}

func TestPartialFailureResilience(t *testing.T) {
	var goodHits, appriseHits atomic.Int64
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(good.Close)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	apprise := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appriseHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(apprise.Close)

	// The failing target comes first: remaining targets must still be attempted.
	d := mustDispatcher(t, []WebhookTarget{
		{URL: bad.URL},
		{URL: good.URL},
	}, AppriseConfig{URL: apprise.URL})

	err := d.Dispatch(context.Background(), testEvent())
	if err == nil {
		t.Fatal("Dispatch = nil, want joined error for the failing target")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error = %v, want it to mention the 500 status", err)
	}
	if goodHits.Load() != 1 {
		t.Errorf("healthy webhook hits = %d, want 1 (attempted despite earlier failure)", goodHits.Load())
	}
	if appriseHits.Load() != 1 {
		t.Errorf("apprise hits = %d, want 1 (attempted despite webhook failure)", appriseHits.Load())
	}

	// Two failing targets produce a joined error mentioning both.
	d2 := mustDispatcher(t, []WebhookTarget{{URL: bad.URL}, {URL: bad.URL + "/again"}}, AppriseConfig{})
	err = d2.Dispatch(context.Background(), testEvent())
	if err == nil || !strings.Contains(err.Error(), bad.URL) || !strings.Contains(err.Error(), "/again") {
		t.Errorf("joined error = %v, want both target URLs", err)
	}
}

func TestRedirectHandling(t *testing.T) {
	t.Run("non-http scheme refused", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		}))
		t.Cleanup(srv.Close)

		d := mustDispatcher(t, []WebhookTarget{{URL: srv.URL}}, AppriseConfig{})
		err := d.Dispatch(context.Background(), testEvent())
		if err == nil {
			t.Fatal("Dispatch = nil, want redirect refusal error")
		}
		if !strings.Contains(err.Error(), "refusing redirect") {
			t.Errorf("error = %v, want redirect refusal", err)
		}
	})

	t.Run("http redirect followed", func(t *testing.T) {
		var hits atomic.Int64
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(target.Close)
		redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, http.StatusFound)
		}))
		t.Cleanup(redirector.Close)

		d := mustDispatcher(t, []WebhookTarget{{URL: redirector.URL}}, AppriseConfig{})
		if err := d.Dispatch(context.Background(), testEvent()); err != nil {
			t.Fatalf("Dispatch: %v", err)
		}
		if hits.Load() != 1 {
			t.Errorf("redirect target hits = %d, want 1", hits.Load())
		}
	})
}

func TestLargeResponseBodyDrained(t *testing.T) {
	// A target returning a body far larger than the 64 KiB drain bound must
	// not hang or fail the dispatch.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(make([]byte, 1<<20))
	}))
	t.Cleanup(srv.Close)

	d := mustDispatcher(t, []WebhookTarget{{URL: srv.URL}}, AppriseConfig{})
	if err := d.Dispatch(context.Background(), testEvent()); err != nil {
		t.Errorf("Dispatch with 1 MiB response body: %v", err)
	}
}
