package jellyfin

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClientIPForRequestUntrustedPeer(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32", "::1/128"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:9999"
	req.Header.Set("CF-Connecting-IP", "192.168.1.55")
	req.Header.Set("X-Real-IP", "192.168.1.55")
	req.Header.Set("X-Forwarded-For", "198.51.100.7, 192.168.1.55")

	got := ClientIPForRequest(req, proxies)
	if got != "203.0.113.5" {
		t.Fatalf("untrusted peer = %q, want 203.0.113.5 (headers ignored)", got)
	}
}

func TestClientIPForRequestTrustedCFConnectingIP(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("CF-Connecting-IP", "203.0.113.99")
	req.Header.Set("X-Real-IP", "192.168.1.55")
	req.Header.Set("X-Forwarded-For", "198.51.100.7")

	got := ClientIPForRequest(req, proxies)
	if got != "203.0.113.99" {
		t.Fatalf("trusted CF-Connecting-IP = %q, want 203.0.113.99", got)
	}
}

func TestClientIPForRequestXRealIP(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Real-IP", "198.51.100.42")

	got := ClientIPForRequest(req, proxies)
	if got != "198.51.100.42" {
		t.Fatalf("X-Real-IP = %q, want 198.51.100.42", got)
	}
}

func TestClientIPForRequestXRealIPWithPort(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Real-IP", "198.51.100.42:5555")

	got := ClientIPForRequest(req, proxies)
	if got != "198.51.100.42" {
		t.Fatalf("X-Real-IP with port = %q, want 198.51.100.42", got)
	}
}

func TestClientIPForRequestXFFRightToLeft(t *testing.T) {
	// Trusted proxy chain: 127.0.0.1 and 10.0.0.2 are trusted.
	proxies := ParseIPNets([]string{"127.0.0.1/32", "10.0.0.2/32"})

	// Spoofed leftmost XFF: 192.168.1.55, 203.0.113.99
	// The rightmost untrusted IP should win: 203.0.113.99
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "192.168.1.55, 203.0.113.99")

	got := ClientIPForRequest(req, proxies)
	if got != "203.0.113.99" {
		t.Fatalf("XFF right-to-left = %q, want 203.0.113.99 (not spoofed 192.168.1.55)", got)
	}
}

func TestClientIPForRequestXFFMultiHopTrusted(t *testing.T) {
	// Chain: client -> 10.0.0.2 (trusted) -> 127.0.0.1 (trusted) -> server
	proxies := ParseIPNets([]string{"127.0.0.1/32", "10.0.0.2/32"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "198.51.100.7, 10.0.0.2")

	got := ClientIPForRequest(req, proxies)
	if got != "198.51.100.7" {
		t.Fatalf("XFF multi-hop = %q, want 198.51.100.7", got)
	}
}

func TestClientIPForRequestXFFAllTrusted(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32", "10.0.0.2/32", "10.0.0.3/32"})

	// All XFF entries are trusted proxies - return leftmost.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "10.0.0.3, 10.0.0.2")

	got := ClientIPForRequest(req, proxies)
	if got != "10.0.0.3" {
		t.Fatalf("XFF all trusted = %q, want leftmost 10.0.0.3", got)
	}
}

func TestClientIPForRequestFallbackToPeer(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32"})

	// Trusted peer but no forwarding headers.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"

	got := ClientIPForRequest(req, proxies)
	if got != "127.0.0.1" {
		t.Fatalf("no headers = %q, want peer 127.0.0.1", got)
	}
}

func TestIsHTTPSRequestDirectTLS(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32"})

	// httptest.NewRequest with https:// URL sets TLS state automatically.
	req := httptest.NewRequest(http.MethodGet, "https://example.com/", nil)
	if !IsHTTPSRequest(req, proxies) {
		t.Fatal("direct TLS request not detected as HTTPS")
	}
}

func TestIsHTTPSRequestTrustedProxyXFP(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-Proto", "https")

	if !IsHTTPSRequest(req, proxies) {
		t.Fatal("trusted proxy X-Forwarded-Proto: https not detected")
	}
}

func TestIsHTTPSRequestTrustedProxyXFPCaseInsensitive(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-Proto", "HTTPS")

	if !IsHTTPSRequest(req, proxies) {
		t.Fatal("X-Forwarded-Proto: HTTPS (uppercase) not detected")
	}
}

func TestIsHTTPSRequestUntrustedProxyIgnored(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:9999"
	req.Header.Set("X-Forwarded-Proto", "https")

	if IsHTTPSRequest(req, proxies) {
		t.Fatal("untrusted peer X-Forwarded-Proto should be ignored")
	}
}

func TestIsHTTPSRequestCloudflareVisitor(t *testing.T) {
	proxies := ParseIPNets([]string{"127.0.0.1/32"})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("CF-Visitor", `{"scheme":"https"}`)

	if !IsHTTPSRequest(req, proxies) {
		t.Fatal("CF-Visitor scheme:https not detected")
	}
}

func TestParseIPNets(t *testing.T) {
	nets := ParseIPNets([]string{"127.0.0.1/32", "10.0.0.5", "invalid", "::1/128"})
	if len(nets) != 3 {
		t.Fatalf("ParseIPNets returned %d nets, want 3 (invalid skipped)", len(nets))
	}
	if !IPInNets("127.0.0.1", nets) {
		t.Fatal("127.0.0.1 should be in nets")
	}
	if !IPInNets("10.0.0.5", nets) {
		t.Fatal("10.0.0.5 should be in nets")
	}
	if !IPInNets("::1", nets) {
		t.Fatal("::1 should be in nets")
	}
	if IPInNets("203.0.113.1", nets) {
		t.Fatal("203.0.113.1 should NOT be in nets")
	}
}
