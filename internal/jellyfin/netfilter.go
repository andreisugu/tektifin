package jellyfin

import (
	"net"
	"net/http"
	"strings"
)

// The auth rate limiter and the LAN stream redirect both key off the caller's IP,
// so both must only believe forwarding headers that a trusted proxy wrote. CIDR
// lists are parsed once in NewHandler and matched per request with zero parsing.

// ParseIPNets converts configured CIDRs into matchable networks. Bare addresses
// ("127.0.0.1", "::1") are accepted and widened to /32 or /128, and unparsable
// entries are skipped rather than failing the whole server.
func ParseIPNets(list []string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(list))
	for _, entry := range list {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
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

// IPInNets reports whether addr falls inside any of nets.
func IPInNets(addr string, nets []*net.IPNet) bool {
	ip := net.ParseIP(strings.TrimSpace(addr))
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// parseIPNets is the unexported alias kept for internal use.
func parseIPNets(list []string) []*net.IPNet { return ParseIPNets(list) }

// ipInNets is the unexported alias kept for internal use.
func ipInNets(addr string, nets []*net.IPNet) bool { return IPInNets(addr, nets) }

// peerIP returns the direct TCP peer of r with any port removed.
func peerIP(r *http.Request) string {
	addr := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// stripPort removes an optional :port suffix from an IP string.
func stripPort(s string) string {
	s = strings.TrimSpace(s)
	if host, _, err := net.SplitHostPort(s); err == nil {
		return host
	}
	return s
}

// ClientIPForRequest resolves the caller address for r. Forwarding headers are
// honored only when the direct peer is a configured trusted proxy, so a client
// talking to the server directly cannot forge X-Real-IP / X-Forwarded-For /
// CF-Connecting-IP to escape rate limiting or to claim home-LAN treatment.
//
// When the peer IS trusted, the resolution order is:
//  1. CF-Connecting-IP (Cloudflare edge & cloudflared overwrite this)
//  2. X-Real-IP (stripping optional port)
//  3. X-Forwarded-For parsed right-to-left, skipping trusted proxies
//  4. peerIP fallback
func ClientIPForRequest(r *http.Request, trustedProxies []*net.IPNet) string {
	peer := peerIP(r)
	if !IPInNets(peer, trustedProxies) {
		return peer
	}

	// 1. CF-Connecting-IP: Cloudflare edge and cloudflared both overwrite this
	// header, preventing client spoofing.
	if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
		if ip := net.ParseIP(stripPort(cf)); ip != nil {
			return ip.String()
		}
	}

	// 2. X-Real-IP: strip optional port, validate.
	if xr := strings.TrimSpace(r.Header.Get("X-Real-IP")); xr != "" {
		if ip := net.ParseIP(stripPort(xr)); ip != nil {
			return ip.String()
		}
	}

	// 3. X-Forwarded-For: parse right-to-left, skip trusted proxies, return the
	// first untrusted valid IP. This defeats leftmost-spoofing attacks.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		// Walk from right to left.
		for i := len(parts) - 1; i >= 0; i-- {
			entry := strings.TrimSpace(parts[i])
			if entry == "" {
				continue
			}
			ip := net.ParseIP(stripPort(entry))
			if ip == nil {
				continue
			}
			canonical := ip.String()
			if !IPInNets(canonical, trustedProxies) {
				return canonical
			}
		}
		// If every entry is trusted, return the leftmost valid one.
		for i := 0; i < len(parts); i++ {
			entry := strings.TrimSpace(parts[i])
			if entry == "" {
				continue
			}
			if ip := net.ParseIP(stripPort(entry)); ip != nil {
				return ip.String()
			}
		}
	}

	return peer
}

// IsHTTPSRequest reports whether r arrived over HTTPS, either directly (r.TLS
// != nil) or through a trusted proxy that set X-Forwarded-Proto: https or a
// Cloudflare CF-Visitor header with "scheme":"https".
func IsHTTPSRequest(r *http.Request, trustedProxies []*net.IPNet) bool {
	if r.TLS != nil {
		return true
	}
	peer := peerIP(r)
	if !IPInNets(peer, trustedProxies) {
		return false
	}
	// X-Forwarded-Proto: take the first value, trim, compare case-insensitively.
	if proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); proto != "" {
		// Split on comma in case of multiple values.
		first := strings.TrimSpace(strings.Split(proto, ",")[0])
		if strings.EqualFold(first, "https") {
			return true
		}
	}
	// Cloudflare CF-Visitor header: {"scheme":"https"}
	if cfv := r.Header.Get("CF-Visitor"); cfv != "" {
		if strings.Contains(cfv, `"scheme":"https"`) || strings.Contains(cfv, `"scheme": "https"`) {
			return true
		}
	}
	return false
}

// clientIP resolves the caller address using the shared ClientIPForRequest
// helper with the handler's configured trusted proxies.
func (h *Handler) clientIP(r *http.Request) string {
	if h == nil {
		return peerIP(r)
	}
	return ClientIPForRequest(r, h.trustedProxies)
}

// onLAN reports whether the caller sits on a configured home subnet.
func (h *Handler) onLAN(r *http.Request) bool {
	return ipInNets(h.clientIP(r), h.lanNets)
}

// applyCORS writes the Access-Control-Allow-Origin header for one request. With
// no configured allowlist the historical wildcard is kept, which native mobile and
// TV clients rely on. With an allowlist only a matching Origin is echoed back.
func (h *Handler) applyCORS(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.corsAllowAll {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		return
	}
	w.Header().Add("Vary", "Origin")
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return
	}
	if _, ok := h.corsOrigins[strings.ToLower(origin)]; ok {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
}
