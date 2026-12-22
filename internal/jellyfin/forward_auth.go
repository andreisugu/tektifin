package jellyfin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/andreisugu/tektifin/internal/auth"
	"github.com/andreisugu/tektifin/internal/store"
	"golang.org/x/crypto/bcrypt"
)

// HandleForwardAuth serves GET/POST /api/auth/forward for trusted reverse
// proxies that terminate SSO and inject an authenticated username header
// (e.g. X-Remote-User from an auth proxy). The header is only ever believed
// when the direct TCP peer is inside h.trustedProxies; a client talking to the
// server directly cannot forge it. An empty headerName means the feature is
// disabled and the route 404s. Users are never auto-created: the named user
// must already exist and not be disabled.
func (h *Handler) HandleForwardAuth(w http.ResponseWriter, r *http.Request, headerName string) {
	if strings.TrimSpace(headerName) == "" {
		writeRouteNotFound(w)
		return
	}
	if !ipInNets(peerIP(r), h.trustedProxies) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	username := strings.TrimSpace(r.Header.Get(headerName))
	if username == "" {
		writeWireException(w, wireExceptionAuthentication)
		return
	}
	u, err := h.store.GetUserByUsername(username)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeWireException(w, wireExceptionAuthentication)
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	if u.IsDisabled {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	sess, err := h.store.CreateSession(u.ID, "Tektifin Web", "ForwardAuth", "", "1.0", false, "")
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, AuthenticationResult{
		User:        h.userDto(u),
		SessionInfo: h.sessionDtoForRequest(sess, u, r),
		AccessToken: sess.Token,
		ServerId:    h.serverID,
	})
}

// totpStatusResponse is the GET /api/totp/status body.
type totpStatusResponse struct {
	Enabled bool `json:"enabled"`
}

// totpSetupResponse is the POST /api/totp/setup body.
type totpSetupResponse struct {
	Secret     string `json:"secret"`
	OTPAuthURI string `json:"otpauth_uri"`
}

// totpVerifyResponse is the POST /api/totp/verify body.
type totpVerifyResponse struct {
	Enabled bool `json:"enabled"`
}

// HandleTOTPStatus serves GET /api/totp/status for the authenticated user,
// reporting whether TOTP is currently enabled.
func (h *Handler) HandleTOTPStatus(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	_, enabled, _, err := h.store.GetUserTOTP(u.ID)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, totpStatusResponse{Enabled: enabled})
}

// HandleTOTPSetup serves POST /api/totp/setup. It generates a fresh secret,
// stores it as pending (not yet enabled), and returns the secret plus an
// otpauth:// URI the user can scan into an authenticator app. Calling setup
// again replaces any previous pending or active secret.
func (h *Handler) HandleTOTPSetup(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	secret, err := auth.GenerateTOTPSecret()
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if err := h.store.SetUserTOTPPending(u.ID, secret); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	issuer := h.cfg.GetServerName()
	if issuer == "" {
		issuer = "Tektifin"
	}
	writeJSON(w, http.StatusOK, totpSetupResponse{
		Secret:     secret,
		OTPAuthURI: auth.BuildOTPAuthURI(issuer, u.Username, secret),
	})
}

// HandleTOTPVerify serves POST /api/totp/verify. It validates the submitted
// 6-digit code against the pending secret; on success TOTP becomes enabled and
// the matched step is recorded so the setup code cannot be replayed.
func (h *Handler) HandleTOTPVerify(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	if !h.rateLimitCheck(w, r, h.auth) {
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	secret, enabled, _, err := h.store.GetUserTOTP(u.ID)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if secret == "" {
		writeWireValidationProblem(w, "code", "No TOTP setup is pending.")
		return
	}
	ok, step := auth.VerifyTOTPCode(secret, body.Code, h.nowTime())
	if !ok {
		writeWireException(w, wireExceptionAuthentication)
		return
	}
	if !enabled {
		// First verification activates TOTP and watermarks the setup step.
		if err := h.store.EnableUserTOTP(u.ID, step); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
	} else if err := h.store.RecordUserTOTPStep(u.ID, step); err != nil {
		// Already-enabled user re-verifying: the step must be fresh.
		if errors.Is(err, store.ErrTOTPReplay) {
			writeWireException(w, wireExceptionAuthentication)
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, totpVerifyResponse{Enabled: true})
}

// HandleTOTPDisable serves POST /api/totp/disable. The authenticated user must
// confirm their current password unless they are an admin targeting another
// user via ?userId=, in which case no password is required.
func (h *Handler) HandleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	caller := currentUser(r)
	if caller == nil {
		writeAuthChallenge(w)
		return
	}
	if !h.rateLimitCheck(w, r, h.auth) {
		return
	}
	targetID := caller.ID
	adminOverride := false
	if q := strings.TrimSpace(r.URL.Query().Get("userId")); q != "" {
		if !caller.IsAdmin {
			writeAuthorizationDenied(w)
			return
		}
		targetID = store.NormalizeID(q)
		adminOverride = true
	}
	if !adminOverride {
		var body struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4*1024)).Decode(&body); err != nil {
			writeWireRequestValidationProblem(w)
			return
		}
		target, err := h.store.GetUserByID(targetID)
		if err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		if target.PasswordHash == "" {
			if body.Password != "" {
				writeWireException(w, wireExceptionAuthentication)
				return
			}
		} else if err := bcrypt.CompareHashAndPassword([]byte(target.PasswordHash), []byte(body.Password)); err != nil {
			writeWireException(w, wireExceptionAuthentication)
			return
		}
	}
	if err := h.store.DisableUserTOTP(targetID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeWireException(w, wireExceptionResourceNotFound)
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, totpStatusResponse{Enabled: false})
}

// VerifyUserTOTP is the login-time second-factor gate the web and admin login
// flows plug in after password authentication. It returns (true, nil) when the
// user has no TOTP enabled. When TOTP is enabled it validates the code and
// atomically records the matched 30s step; a code whose step was already
// consumed returns (false, nil), blocking replay.
func (h *Handler) VerifyUserTOTP(userID, totpCode string) (bool, error) {
	secret, enabled, _, err := h.store.GetUserTOTP(userID)
	if err != nil {
		return false, err
	}
	if !enabled || secret == "" {
		return true, nil
	}
	ok, step := auth.VerifyTOTPCode(secret, totpCode, h.nowTime())
	if !ok {
		return false, nil
	}
	if err := h.store.RecordUserTOTPStep(userID, step); err != nil {
		if errors.Is(err, store.ErrTOTPReplay) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
