package jellyfin

import (
	"net"
	"net/http"
	"strings"
)

// The auth rate limiter and the LAN stream redirect both key off the caller's IP,
// so both must only believe forwarding headers that a trusted proxy wrote. CIDR
// lists are parsed once in NewHandler and matched per request with zero parsing.

// parseIPNets converts configured CIDRs into matchable networks. Bare addresses
// ("127.0.0.1", "::1") are accepted and widened to /32 or /128, and unparsable
// entries are skipped rather than failing the whole server.
func parseIPNets(list []string) []*net.IPNet {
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

// ipInNets reports whether addr falls inside any of nets.
func ipInNets(addr string, nets []*net.IPNet) bool {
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

// peerIP returns the direct TCP peer of r with any port removed.
func peerIP(r *http.Request) string {
	addr := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// clientIP resolves the caller address. Forwarding headers are honored only when
// the direct peer is a configured trusted proxy, so a client talking to the server
// directly cannot forge X-Real-IP / X-Forwarded-For to escape rate limiting or to
// claim home-LAN treatment.
func (h *Handler) clientIP(r *http.Request) string {
	peer := peerIP(r)
	if h == nil || !ipInNets(peer, h.trustedProxies) {
		return peer
	}
	ip := requestClientIP(r)
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	if ip = strings.TrimSpace(ip); ip != "" {
		return ip
	}
	return peer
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
