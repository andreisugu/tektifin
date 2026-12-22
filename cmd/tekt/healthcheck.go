package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// defaultHealthcheckURL is the loopback address the embedded server binds to
// in the distroless image; overridable via -url or TEKTIFIN_HEALTHCHECK_URL.
const defaultHealthcheckURL = "http://127.0.0.1:8096/health"

// runHealthcheck probes the local /health endpoint and returns a process exit
// code: 0 when the server answers HTTP 200, 1 on any failure. It is designed
// for Docker HEALTHCHECK and Compose healthcheck blocks — tiny, stdlib-only,
// no config file or database access required.
func runHealthcheck(args []string) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	defaultURL := defaultHealthcheckURL
	if env := os.Getenv("TEKTIFIN_HEALTHCHECK_URL"); env != "" {
		defaultURL = env
	}
	targetURL := fs.String("url", defaultURL, "health endpoint URL to probe")
	timeout := fs.Duration("timeout", 3*time.Second, "probe timeout")
	if err := fs.Parse(args); err != nil {
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	if err := probeHealth(ctx, *targetURL); err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck: %v\n", err)
		return 1
	}
	return 0
}

// probeHealth performs a single bounded GET against targetURL and returns nil
// only when the server responds with HTTP 200. Redirects are not followed and
// the response body is capped at 4 KiB so a misbehaving endpoint cannot stall
// or exhaust memory inside the healthcheck window.
func probeHealth(ctx context.Context, targetURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}

	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", targetURL, err)
	}
	defer resp.Body.Close()

	// Drain a bounded slice so the connection can be reused and a hostile or
	// broken server cannot stream indefinitely.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: unexpected status %d %s", targetURL, resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	return nil
}
