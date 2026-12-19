package jellyfin

import (
	"net"
	"net/http"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// isLocalNetworkIP matches the local-network scope used by Jellyfin's
// DefaultAuthorizationHandler and login path: loopback, RFC 1918/ULA private
// addresses, and link-local unicast addresses.
func isLocalNetworkIP(raw string) bool {
	ip := net.ParseIP(raw)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

func (h *Handler) nowTime() time.Time {
	if h != nil && h.now != nil {
		return h.now()
	}
	return time.Now()
}

// authorizeSession applies the default authorization checks from Jellyfin's
// CustomAuthenticationHandler/DefaultAuthorizationHandler:
//   - API keys are unrestricted and receive the Administrator role.
//   - A remote user without EnableRemoteAccess is rejected with the empty policy
//     403 response.
//   - Non-admin users with AccessSchedules are validated against local server
//     time unless the route uses IgnoreParentalControl.
func (h *Handler) authorizeSession(w http.ResponseWriter, r *http.Request, sess *store.Session, u *store.User, lowSegs []string, lowerTrim string) bool {
	if sess != nil && sess.IsAPIKey {
		if u != nil {
			u.IsAdmin = true
		}
		return true
	}
	if u == nil {
		writeAuthChallenge(w)
		return false
	}
	if u.IsDisabled {
		writeAuthorizationDenied(w)
		return false
	}
	if !isLocalNetworkIP(h.clientIP(r)) && !u.EnableRemoteAccess {
		writeAuthorizationDenied(w)
		return false
	}
	if !u.IsAdmin && !routeIgnoresParentalSchedule(r, lowSegs, lowerTrim) && !u.IsParentalScheduleAllowed(h.nowTime()) {
		writeAuthorizationDenied(w)
		return false
	}
	return true
}

// authorizeLogin mirrors UserManager.AuthenticateUser's remote-access and
// parental-schedule checks. Failures are SecurityException -> 403 production
// text/plain body.
func (h *Handler) authorizeLogin(w http.ResponseWriter, r *http.Request, u *store.User) bool {
	if u.IsDisabled {
		writeWireException(w, wireExceptionSecurity)
		return false
	}
	if !isLocalNetworkIP(h.clientIP(r)) && !u.EnableRemoteAccess {
		writeWireException(w, wireExceptionSecurity)
		return false
	}
	if !u.IsParentalScheduleAllowed(h.nowTime()) {
		writeWireException(w, wireExceptionSecurity)
		return false
	}
	return true
}
