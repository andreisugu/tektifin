package main

import (
	"crypto/tls"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/jellyfin"
)

// Security header values.
const (
	hdrXContentTypeOptions = "X-Content-Type-Options"
	hdrReferrerPolicy      = "Referrer-Policy"
	hdrXFrameOptions       = "X-Frame-Options"
	hdrPermissionsPolicy   = "Permissions-Policy"
	hdrHSTS                = "Strict-Transport-Security"
	hdrCSP                 = "Content-Security-Policy"
)

const (
	cspAdmin = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
	cspWebUI = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; media-src 'self' https: http: blob:; connect-src 'self' ws: wss: https: http:; worker-src 'self' blob:; font-src 'self' data:; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
)

// securityHeadersMiddleware wraps root and sets security headers on every response.
// It writes directly to w.Header() before calling next.ServeHTTP, so http.Hijacker
// and http.Flusher are preserved (zero wrapper allocation).
func securityHeadersMiddleware(next http.Handler, cfg *config.Config, trustedProxies []*net.IPNet) http.Handler {
	hstsMaxAge := cfg.GetHSTSMaxAgeSeconds()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set(hdrXContentTypeOptions, "nosniff")
		h.Set(hdrReferrerPolicy, "no-referrer")
		h.Set(hdrXFrameOptions, "DENY")
		h.Set(hdrPermissionsPolicy, "camera=(), microphone=(), geolocation=(), payment=(), usb=()")

		// HSTS: only when the request arrived over HTTPS (direct TLS or trusted proxy).
		if hstsMaxAge > 0 && jellyfin.IsHTTPSRequest(r, trustedProxies) {
			h.Set(hdrHSTS, "max-age="+itoa(hstsMaxAge))
		}

		// Tailored CSP on HTML/UI routes only, and only when not already set.
		if h.Get(hdrCSP) == "" {
			p := r.URL.Path
			switch {
			case p == "/admin" || strings.HasPrefix(p, "/admin/"):
				h.Set(hdrCSP, cspAdmin)
			case p == "/" || p == "/web" || strings.HasPrefix(p, "/web/") ||
				p == "/app" || strings.HasPrefix(p, "/app/") || strings.HasPrefix(p, "/wasm/"):
				h.Set(hdrCSP, cspWebUI)
			}
		}

		next.ServeHTTP(w, r)
	})
}

// itoa converts an int to a decimal string without importing strconv.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// hardenedServerConfig returns an http.Server with hardened timeouts.
func hardenedServerConfig(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10, // 64 KiB
		WriteTimeout:      0,        // long streams & WebSockets need no write timeout
	}
}

// limitedListener wraps a net.Listener with a semaphore channel to bound
// concurrent connections. Slots are acquired before Accept and unblocked
// immediately on Close so http.Server.Shutdown never deadlocks at capacity.
type limitedListener struct {
	net.Listener
	sem       chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func newLimitedListener(ln net.Listener, maxConns int) *limitedListener {
	return &limitedListener{
		Listener: ln,
		sem:      make(chan struct{}, maxConns),
		done:     make(chan struct{}),
	}
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.sem <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	conn, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitedConn{Conn: conn, sem: l.sem}, nil
}

func (l *limitedListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

// limitedConn releases its semaphore slot exactly once on Close.
type limitedConn struct {
	net.Conn
	sem  chan struct{}
	once sync.Once
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { <-c.sem })
	return err
}

// serveWithTLS serves srv over ln, using native TLS when cfg.TLSEnabled().
func serveWithTLS(srv *http.Server, ln net.Listener, cfg *config.Config) error {
	if cfg.TLSEnabled() {
		certFile, keyFile := cfg.GetTLSFiles()
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		return srv.ServeTLS(ln, certFile, keyFile)
	}
	return srv.Serve(ln)
}
