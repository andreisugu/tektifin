package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestProbeHealth200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Healthy"))
	}))
	defer srv.Close()

	if err := probeHealth(context.Background(), srv.URL); err != nil {
		t.Fatalf("probeHealth(200) = %v, want nil", err)
	}
}

func TestProbeHealth503(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	if err := probeHealth(context.Background(), srv.URL); err == nil {
		t.Fatal("probeHealth(503) = nil, want error")
	}
}

func TestProbeHealthConnectionRefused(t *testing.T) {
	// Bind a port, close it immediately, then probe — nothing is listening.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := probeHealth(ctx, "http://"+addr+"/health"); err == nil {
		t.Fatal("probeHealth(refused) = nil, want error")
	}
}

func TestProbeHealthTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := probeHealth(ctx, srv.URL); err == nil {
		t.Fatal("probeHealth(timeout) = nil, want error")
	}
}

func TestProbeHealthInvalidURL(t *testing.T) {
	if err := probeHealth(context.Background(), "://not-a-valid-url"); err == nil {
		t.Fatal("probeHealth(invalid URL) = nil, want error")
	}
}

func TestProbeHealthRedirectNotFollowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusFound)
	}))
	defer srv.Close()

	if err := probeHealth(context.Background(), srv.URL); err == nil {
		t.Fatal("probeHealth(302 redirect) = nil, want error (redirects must not be followed)")
	}
}

func TestRunHealthcheckHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	if code := runHealthcheck([]string{"-url", srv.URL}); code != 0 {
		t.Fatalf("runHealthcheck(healthy) = %d, want 0", code)
	}
}

func TestRunHealthcheckUnhealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	if code := runHealthcheck([]string{"-url", srv.URL}); code != 1 {
		t.Fatalf("runHealthcheck(503) = %d, want 1", code)
	}
}

func TestRunHealthcheckEnvOverride(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	t.Setenv("TEKTIFIN_HEALTHCHECK_URL", srv.URL)
	if code := runHealthcheck(nil); code != 0 {
		t.Fatalf("runHealthcheck(env override) = %d, want 0", code)
	}
}

func TestRunHealthcheckEnvOverrideUnhealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	t.Setenv("TEKTIFIN_HEALTHCHECK_URL", srv.URL)
	if code := runHealthcheck(nil); code != 1 {
		t.Fatalf("runHealthcheck(env override 500) = %d, want 1", code)
	}
}

func TestRunHealthcheckBadFlag(t *testing.T) {
	if code := runHealthcheck([]string{"-nonexistent-flag"}); code != 1 {
		t.Fatalf("runHealthcheck(bad flag) = %d, want 1", code)
	}
}
