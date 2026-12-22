package auth

import (
	"encoding/base32"
	"strings"
	"testing"
	"time"
)

// rfc6238Secret is the ASCII secret "12345678901234567890" from RFC 6238
// Appendix B, encoded as unpadded uppercase Base32 exactly as an
// authenticator app would store it.
var rfc6238Secret = base32.StdEncoding.WithPadding(base32.NoPadding).
	EncodeToString([]byte("12345678901234567890"))

func TestTOTPRFC6238Vectors(t *testing.T) {
	// RFC 6238 Appendix B, HMAC-SHA1 with 6-digit truncation (the 8-digit
	// values in the RFC modulo 10^6).
	cases := []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	}
	for _, tc := range cases {
		at := time.Unix(tc.unix, 0).UTC()
		got, err := GenerateTOTPCode(rfc6238Secret, at)
		if err != nil {
			t.Fatalf("t=%d: %v", tc.unix, err)
		}
		if got != tc.want {
			t.Errorf("t=%d: code = %s, want %s", tc.unix, got, tc.want)
		}
	}
}

func TestTOTPVerifyAcceptsCurrentStep(t *testing.T) {
	now := time.Unix(1111111109, 0).UTC()
	code, err := GenerateTOTPCode(rfc6238Secret, now)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	ok, step := VerifyTOTPCode(rfc6238Secret, code, now)
	if !ok {
		t.Fatal("expected current-step code to verify")
	}
	wantStep := now.Unix() / 30
	if step != wantStep {
		t.Fatalf("matched step = %d, want %d", step, wantStep)
	}
}

func TestTOTPVerifySkew(t *testing.T) {
	now := time.Unix(1234567890, 0).UTC()
	center := now.Unix() / 30

	// Codes one step before and after must be accepted (clock drift).
	for _, drift := range []int64{-1, 1} {
		at := time.Unix((center+drift)*30, 0).UTC()
		code, err := GenerateTOTPCode(rfc6238Secret, at)
		if err != nil {
			t.Fatalf("generate drift %d: %v", drift, err)
		}
		ok, step := VerifyTOTPCode(rfc6238Secret, code, now)
		if !ok {
			t.Errorf("drift %+d step: expected acceptance", drift)
			continue
		}
		if step != center+drift {
			t.Errorf("drift %+d: matched step = %d, want %d", drift, step, center+drift)
		}
	}

	// Codes two steps away must be rejected.
	for _, drift := range []int64{-2, 2} {
		at := time.Unix((center+drift)*30, 0).UTC()
		code, err := GenerateTOTPCode(rfc6238Secret, at)
		if err != nil {
			t.Fatalf("generate drift %d: %v", drift, err)
		}
		if ok, _ := VerifyTOTPCode(rfc6238Secret, code, now); ok {
			t.Errorf("drift %+d step: expected rejection", drift)
		}
	}
}

func TestTOTPVerifyRejectsInvalidInput(t *testing.T) {
	now := time.Unix(59, 0).UTC()
	valid, _ := GenerateTOTPCode(rfc6238Secret, now)

	cases := []struct {
		name   string
		secret string
		code   string
	}{
		{"wrong code", rfc6238Secret, "000000"},
		{"short code", rfc6238Secret, "12345"},
		{"long code", rfc6238Secret, "1234567"},
		{"non-numeric", rfc6238Secret, "12345a"},
		{"empty code", rfc6238Secret, ""},
		{"invalid base32", "!!!not-base32!!!", valid},
		{"empty secret", "", valid},
		{"short secret", base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString([]byte("short")), valid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if ok, _ := VerifyTOTPCode(tc.secret, tc.code, now); ok {
				t.Errorf("expected rejection for %s", tc.name)
			}
		})
	}
}

func TestTOTPGenerateSecret(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 16; i++ {
		secret, err := GenerateTOTPSecret()
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if len(secret) != 32 {
			t.Fatalf("secret length = %d, want 32", len(secret))
		}
		if secret != strings.ToUpper(secret) {
			t.Fatalf("secret not uppercase: %q", secret)
		}
		if strings.Contains(secret, "=") {
			t.Fatalf("secret contains padding: %q", secret)
		}
		if seen[secret] {
			t.Fatal("duplicate secret generated")
		}
		seen[secret] = true
		// Round-trip: the secret must decode and produce codes.
		if _, err := GenerateTOTPCode(secret, time.Now()); err != nil {
			t.Fatalf("generated secret does not decode: %v", err)
		}
	}
}

func TestTOTPBuildOTPAuthURI(t *testing.T) {
	uri := BuildOTPAuthURI("Tektifin", "alice@example.com", "ABCDEFGHIJKLMNOP")
	if !strings.HasPrefix(uri, "otpauth://totp/") {
		t.Fatalf("bad scheme: %q", uri)
	}
	for _, want := range []string{
		"secret=ABCDEFGHIJKLMNOP",
		"issuer=Tektifin",
		"algorithm=SHA1",
		"digits=6",
		"period=30",
	} {
		if !strings.Contains(uri, want) {
			t.Errorf("URI %q missing %q", uri, want)
		}
	}
	// The account appears in the label path, escaped.
	if !strings.Contains(uri, "alice@example.com") && !strings.Contains(uri, "alice%40example.com") {
		t.Errorf("URI %q missing account in label", uri)
	}
}

func TestTOTPBuildOTPAuthURIEscaping(t *testing.T) {
	// Issuer and account with spaces / special chars must be escaped so the
	// URI stays parseable by authenticator apps.
	uri := BuildOTPAuthURI("My Server", "user:name", "SECRET")
	if strings.Contains(uri, " ") {
		t.Errorf("URI contains raw space: %q", uri)
	}
	if !strings.HasPrefix(uri, "otpauth://totp/") {
		t.Fatalf("bad scheme: %q", uri)
	}
}

func TestTOTPGenerateCodeRejectsBadSecret(t *testing.T) {
	if _, err := GenerateTOTPCode("!!!", time.Now()); err == nil {
		t.Fatal("expected error for invalid base32")
	}
	if _, err := GenerateTOTPCode("", time.Now()); err == nil {
		t.Fatal("expected error for empty secret")
	}
}
