package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
)

// generateTestCert generates a self-signed ECDSA cert/key pair at runtime.
// Never commit private keys to source files (make check-privacy blocks that).
func generateTestCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	dir := t.TempDir()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test.local"},
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}

	certPath := filepath.Join(dir, "cert.pem")
	certOut, err := os.Create(certPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := pem.Encode(certOut, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		t.Fatal(err)
	}
	certOut.Close()

	keyPath := filepath.Join(dir, "key.pem")
	keyOut, err := os.Create(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := pem.Encode(keyOut, &pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes}); err != nil {
		t.Fatal(err)
	}
	keyOut.Close()

	return certPath, keyPath
}

func TestSecurityHeadersMiddleware(t *testing.T) {
	cfg := config.DefaultConfig()
	trusted := []string{"127.0.0.1/32"}
	proxies := parseTestIPNets(trusted)

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := securityHeadersMiddleware(next, cfg, proxies)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q, want DENY", got)
	}
	if got := rec.Header().Get("Permissions-Policy"); got == "" {
		t.Fatal("Permissions-Policy not set")
	}
	// No HSTS for plain HTTP from untrusted peer.
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS set for plain HTTP: %q", got)
	}
	// CSP for web UI route.
	if got := rec.Header().Get("Content-Security-Policy"); got == "" {
		t.Fatal("CSP not set for / route")
	}
}

func TestSecurityHeadersHSTS(t *testing.T) {
	hstsVal := 86400
	cfg := config.DefaultConfig()
	cfg.HSTSMaxAgeSeconds = &hstsVal
	proxies := parseTestIPNets([]string{"127.0.0.1/32"})

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := securityHeadersMiddleware(next, cfg, proxies)

	// Trusted proxy with X-Forwarded-Proto: https should get HSTS.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-Proto", "https")
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("Strict-Transport-Security"); got != "max-age=86400" {
		t.Fatalf("HSTS = %q, want max-age=86400", got)
	}
}

func TestSecurityHeadersHSTSDisabled(t *testing.T) {
	zero := 0
	cfg := config.DefaultConfig()
	cfg.HSTSMaxAgeSeconds = &zero
	proxies := parseTestIPNets([]string{"127.0.0.1/32"})

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := securityHeadersMiddleware(next, cfg, proxies)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-Proto", "https")
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("HSTS should be disabled but got %q", got)
	}
}

func TestAdminCSP(t *testing.T) {
	cfg := config.DefaultConfig()
	proxies := parseTestIPNets([]string{"127.0.0.1/32"})

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := securityHeadersMiddleware(next, cfg, proxies)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	handler.ServeHTTP(rec, req)

	csp := rec.Header().Get("Content-Security-Policy")
	if csp == "" {
		t.Fatal("CSP not set for /admin")
	}
	if csp != cspAdmin {
		t.Fatalf("admin CSP = %q, want %q", csp, cspAdmin)
	}
}

func TestHardenedServerConfig(t *testing.T) {
	srv := hardenedServerConfig("127.0.0.1:8096", http.NotFoundHandler())
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 60*time.Second {
		t.Fatalf("IdleTimeout = %v, want 60s", srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != 64<<10 {
		t.Fatalf("MaxHeaderBytes = %d, want 64KiB", srv.MaxHeaderBytes)
	}
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout = %v, want 0", srv.WriteTimeout)
	}
}

func TestLimitedListener(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	limited := newLimitedListener(ln, 2)

	// Accept two connections - should succeed.
	addr := limited.Addr().String()
	conn1, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn1.Close()
	conn2, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()

	// Accept them on the server side.
	srvConn1, err := limited.Accept()
	if err != nil {
		t.Fatal(err)
	}
	srvConn2, err := limited.Accept()
	if err != nil {
		t.Fatal(err)
	}

	// Closing one should release a slot.
	srvConn1.Close()

	// Third connection should be accepted now.
	conn3, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn3.Close()
	srvConn3, err := limited.Accept()
	if err != nil {
		t.Fatal(err)
	}
	srvConn3.Close()
	srvConn2.Close()
}

func TestLimitedListenerCloseUnblocksAtCapacity(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	limited := newLimitedListener(ln, 1)

	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	srvConn, err := limited.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer srvConn.Close()

	acceptDone := make(chan error, 1)
	go func() {
		_, aerr := limited.Accept()
		acceptDone <- aerr
	}()

	// Close while at capacity: Accept must unblock immediately rather than deadlocking Shutdown.
	if err := limited.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-acceptDone:
		if err == nil {
			t.Fatal("expected error from Accept after Close")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("limitedListener.Accept deadlocked after Close at capacity")
	}
}

func TestIsLoopbackHTTPSURL(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"https://127.0.0.1:8096", true},
		{"https://[::1]:8096", true},
		{"http://127.0.0.1:8096", false},
		{"https://192.0.2.10:8096", false},
		{"https://media.example.com", false},
		{"not-a-url", false},
	}
	for _, tc := range cases {
		if got := isLoopbackHTTPSURL(tc.raw); got != tc.want {
			t.Errorf("isLoopbackHTTPSURL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestTLSConfigGeneration(t *testing.T) {
	certFile, keyFile := generateTestCert(t)

	// Verify the files exist and are non-empty.
	certData, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(certData) == 0 {
		t.Fatal("cert file is empty")
	}
	keyData, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if len(keyData) == 0 {
		t.Fatal("key file is empty")
	}
}

func parseTestIPNets(list []string) []*net.IPNet {
	// Use the exported ParseIPNets from jellyfin package.
	return parseIPNetsForTest(list)
}

// parseIPNetsForTest is a local helper that mirrors jellyfin.ParseIPNets.
func parseIPNetsForTest(list []string) []*net.IPNet {
	var out []*net.IPNet
	for _, entry := range list {
		if _, n, err := net.ParseCIDR(entry); err == nil {
			out = append(out, n)
			continue
		}
		ip := net.ParseIP(entry)
		if ip == nil {
			continue
		}
		bits := 128
		if ip.To4() != nil {
			ip = ip.To4()
			bits = 32
		}
		out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return out
}
