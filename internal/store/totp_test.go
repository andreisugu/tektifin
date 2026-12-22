package store

import (
	"errors"
	"testing"
)

func TestTOTPUserSchemaIdempotent(t *testing.T) {
	st := openUserStore(t)
	if err := st.EnsureTOTPSchema(); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	// Second and third calls must be no-ops.
	for i := 0; i < 2; i++ {
		if err := st.EnsureTOTPSchema(); err != nil {
			t.Fatalf("re-run %d: %v", i, err)
		}
	}

	// Existing users must survive the migration with zero values.
	u, err := st.CreateUser("alice", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	secret, enabled, lastStep, err := st.GetUserTOTP(u.ID)
	if err != nil {
		t.Fatalf("get totp: %v", err)
	}
	if secret != "" || enabled || lastStep != 0 {
		t.Fatalf("fresh user totp = (%q, %v, %d), want empty/disabled/0", secret, enabled, lastStep)
	}
}

func TestTOTPUserLifecycle(t *testing.T) {
	st := openUserStore(t)
	if err := st.EnsureTOTPSchema(); err != nil {
		t.Fatalf("migration: %v", err)
	}
	u, err := st.CreateUser("bob", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	// Pending: secret stored, not yet enabled.
	if err := st.SetUserTOTPPending(u.ID, "PENDINGSECRET"); err != nil {
		t.Fatalf("set pending: %v", err)
	}
	secret, enabled, lastStep, err := st.GetUserTOTP(u.ID)
	if err != nil {
		t.Fatalf("get pending: %v", err)
	}
	if secret != "PENDINGSECRET" || enabled || lastStep != 0 {
		t.Fatalf("pending = (%q, %v, %d), want (PENDINGSECRET, false, 0)", secret, enabled, lastStep)
	}

	// Enable at step 100.
	if err := st.EnableUserTOTP(u.ID, 100); err != nil {
		t.Fatalf("enable: %v", err)
	}
	secret, enabled, lastStep, err = st.GetUserTOTP(u.ID)
	if err != nil {
		t.Fatalf("get enabled: %v", err)
	}
	if !enabled || lastStep != 100 || secret != "PENDINGSECRET" {
		t.Fatalf("enabled = (%q, %v, %d), want (PENDINGSECRET, true, 100)", secret, enabled, lastStep)
	}

	// Record a newer step: accepted.
	if err := st.RecordUserTOTPStep(u.ID, 101); err != nil {
		t.Fatalf("record step 101: %v", err)
	}
	_, _, lastStep, _ = st.GetUserTOTP(u.ID)
	if lastStep != 101 {
		t.Fatalf("lastStep = %d, want 101", lastStep)
	}

	// Replay the same step: rejected.
	if err := st.RecordUserTOTPStep(u.ID, 101); !errors.Is(err, ErrTOTPReplay) {
		t.Fatalf("replay step 101: err = %v, want ErrTOTPReplay", err)
	}

	// Replay an older step: also rejected.
	if err := st.RecordUserTOTPStep(u.ID, 100); !errors.Is(err, ErrTOTPReplay) {
		t.Fatalf("replay step 100: err = %v, want ErrTOTPReplay", err)
	}

	// The watermark must not have moved on rejected replays.
	_, _, lastStep, _ = st.GetUserTOTP(u.ID)
	if lastStep != 101 {
		t.Fatalf("lastStep after replays = %d, want 101", lastStep)
	}

	// Disable clears everything.
	if err := st.DisableUserTOTP(u.ID); err != nil {
		t.Fatalf("disable: %v", err)
	}
	secret, enabled, lastStep, err = st.GetUserTOTP(u.ID)
	if err != nil {
		t.Fatalf("get disabled: %v", err)
	}
	if secret != "" || enabled || lastStep != 0 {
		t.Fatalf("disabled = (%q, %v, %d), want empty/false/0", secret, enabled, lastStep)
	}
}

func TestTOTPUserNotFound(t *testing.T) {
	st := openUserStore(t)
	if err := st.EnsureTOTPSchema(); err != nil {
		t.Fatalf("migration: %v", err)
	}
	missing := NewRandomID()
	if _, _, _, err := st.GetUserTOTP(missing); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing: err = %v, want ErrNotFound", err)
	}
	if err := st.SetUserTOTPPending(missing, "X"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("pending missing: err = %v, want ErrNotFound", err)
	}
	if err := st.EnableUserTOTP(missing, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("enable missing: err = %v, want ErrNotFound", err)
	}
	if err := st.DisableUserTOTP(missing); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disable missing: err = %v, want ErrNotFound", err)
	}
	// RecordUserTOTPStep on a missing user also reports replay (no row moved).
	if err := st.RecordUserTOTPStep(missing, 1); !errors.Is(err, ErrTOTPReplay) {
		t.Fatalf("record missing: err = %v, want ErrTOTPReplay", err)
	}
}

func TestTOTPSetPendingResetsWatermark(t *testing.T) {
	st := openUserStore(t)
	if err := st.EnsureTOTPSchema(); err != nil {
		t.Fatalf("migration: %v", err)
	}
	u, err := st.CreateUser("carol", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := st.SetUserTOTPPending(u.ID, "OLDSECRET"); err != nil {
		t.Fatalf("pending: %v", err)
	}
	if err := st.EnableUserTOTP(u.ID, 500); err != nil {
		t.Fatalf("enable: %v", err)
	}
	// Re-running setup must reset the watermark so the old step is usable
	// exactly once during the new enrollment window.
	if err := st.SetUserTOTPPending(u.ID, "NEWSECRET"); err != nil {
		t.Fatalf("re-pending: %v", err)
	}
	secret, enabled, lastStep, err := st.GetUserTOTP(u.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if secret != "NEWSECRET" || enabled || lastStep != 0 {
		t.Fatalf("re-pending = (%q, %v, %d), want (NEWSECRET, false, 0)", secret, enabled, lastStep)
	}
}
