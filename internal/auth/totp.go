// Package auth provides pure-Go stdlib authentication primitives for Tektifin:
// RFC 6238 TOTP two-factor codes with zero external dependencies.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	// totpSecretBytes is the number of random bytes in a generated secret.
	// 20 bytes = 160 bits, the RFC 6238 recommended minimum for HMAC-SHA1.
	totpSecretBytes = 20
	// totpPeriodSeconds is the RFC 6238 default time step.
	totpPeriodSeconds = 30
	// totpDigits is the number of decimal digits in a code.
	totpDigits = 6
	// totpSkewSteps is how many 30s steps either side of "now" are accepted,
	// tolerating authenticator clock drift of up to 30 seconds.
	totpSkewSteps = 1
)

// b32NoPad is the unpadded uppercase Base32 encoding authenticator apps expect.
var b32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateTOTPSecret returns 20 cryptographically random bytes encoded as
// unpadded uppercase Base32 (32 characters), ready to hand to an
// authenticator app or store as a user's pending secret.
func GenerateTOTPSecret() (string, error) {
	buf := make([]byte, totpSecretBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate totp secret: %w", err)
	}
	return b32NoPad.EncodeToString(buf), nil
}

// BuildOTPAuthURI constructs an otpauth:// URI that authenticator apps can
// scan as a QR code. Issuer and account are path- and query-escaped per the
// Google Authenticator Key Uri Format.
func BuildOTPAuthURI(issuer, account, secret string) string {
	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", "6")
	q.Set("period", "30")
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// decodeTOTPSecret normalizes and decodes a Base32 secret. Whitespace and
// hyphens are stripped and lowercase is accepted so user-typed secrets work.
func decodeTOTPSecret(secret string) ([]byte, error) {
	normalized := strings.ToUpper(strings.TrimSpace(secret))
	normalized = strings.ReplaceAll(normalized, " ", "")
	normalized = strings.ReplaceAll(normalized, "-", "")
	if normalized == "" {
		return nil, fmt.Errorf("empty totp secret")
	}
	raw, err := b32NoPad.DecodeString(normalized)
	if err != nil {
		return nil, fmt.Errorf("invalid base32 totp secret: %w", err)
	}
	if len(raw) < totpSecretBytes {
		return nil, fmt.Errorf("totp secret too short: %d bytes, want >= %d", len(raw), totpSecretBytes)
	}
	return raw, nil
}

// hotp computes the RFC 4226 HOTP value for one counter, truncated to
// totpDigits decimal digits.
func hotp(secret []byte, counter uint64) string {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, secret)
	mac.Write(buf[:])
	sum := mac.Sum(nil)
	// Dynamic truncation (RFC 4226 section 5.3).
	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset])&0x7f)<<24 |
		uint32(sum[offset+1])<<16 |
		uint32(sum[offset+2])<<8 |
		uint32(sum[offset+3])
	mod := uint32(1)
	for i := 0; i < totpDigits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", totpDigits, code%mod)
}

// GenerateTOTPCode returns the 6-digit zero-padded RFC 6238 code for secret
// at the given time (30s period, HMAC-SHA1).
func GenerateTOTPCode(secret string, at time.Time) (string, error) {
	raw, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	counter := uint64(at.UTC().Unix() / totpPeriodSeconds)
	return hotp(raw, counter), nil
}

// VerifyTOTPCode validates a 6-digit code against secret across the
// [-1, 0, +1] 30s steps around now, using constant-time comparison. It
// returns (matched, matchedStep): matchedStep is the absolute 30s step
// counter that produced the code, so callers can reject replayed steps by
// refusing any step <= the last recorded one.
func VerifyTOTPCode(secret, code string, now time.Time) (bool, int64) {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits {
		return false, 0
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return false, 0
		}
	}
	raw, err := decodeTOTPSecret(secret)
	if err != nil {
		return false, 0
	}
	center := now.UTC().Unix() / totpPeriodSeconds
	for step := int64(-totpSkewSteps); step <= totpSkewSteps; step++ {
		counter := center + step
		if counter < 0 {
			continue
		}
		expected := hotp(raw, uint64(counter))
		if subtle.ConstantTimeCompare([]byte(expected), []byte(code)) == 1 {
			return true, counter
		}
	}
	return false, 0
}
