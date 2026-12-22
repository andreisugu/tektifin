package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// ErrTOTPReplay is returned by RecordUserTOTPStep when the submitted 30s step
// was already consumed, blocking TOTP replay attacks.
var ErrTOTPReplay = errors.New("totp step already used")

// EnsureTOTPSchema idempotently adds the TOTP columns to the users table.
// Existing rows keep zero values (no secret, disabled, step 0); no data is
// lost. Safe to call on every startup.
func (s *Store) EnsureTOTPSchema() error {
	cols := []struct {
		name, def string
	}{
		{"totp_secret", "TEXT NOT NULL DEFAULT ''"},
		{"totp_enabled", "INTEGER NOT NULL DEFAULT 0"},
		{"totp_last_step", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, c := range cols {
		if _, err := s.addColumnIfMissing("users", c.name, c.def); err != nil {
			return fmt.Errorf("add users.%s: %w", c.name, err)
		}
	}
	return nil
}

// GetUserTOTP returns the user's TOTP secret, whether TOTP is enabled, and
// the last consumed 30s step counter (0 if none).
func (s *Store) GetUserTOTP(userID string) (secret string, enabled bool, lastStep int64, err error) {
	var enabledInt int
	err = s.reader().QueryRow(
		`SELECT totp_secret, totp_enabled, totp_last_step FROM users WHERE id = ?`,
		NormalizeID(userID),
	).Scan(&secret, &enabledInt, &lastStep)
	if err == sql.ErrNoRows {
		return "", false, 0, ErrNotFound
	}
	if err != nil {
		return "", false, 0, err
	}
	return secret, enabledInt != 0, lastStep, nil
}

// SetUserTOTPPending stores a newly generated secret without enabling TOTP.
// The user must verify a code before the secret becomes active; enabling
// resets last_step so a code from the setup window cannot be replayed later.
func (s *Store) SetUserTOTPPending(userID, secret string) error {
	res, err := s.db.Exec(
		`UPDATE users SET totp_secret = ?, totp_enabled = 0, totp_last_step = 0 WHERE id = ?`,
		secret, NormalizeID(userID),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// EnableUserTOTP marks TOTP as enabled and records the step of the verified
// setup code so it cannot be replayed.
func (s *Store) EnableUserTOTP(userID string, step int64) error {
	res, err := s.db.Exec(
		`UPDATE users SET totp_enabled = 1, totp_last_step = ? WHERE id = ?`,
		step, NormalizeID(userID),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordUserTOTPStep atomically advances totp_last_step to step, but only when
// step is strictly greater than the stored value. A step that was already
// consumed (or is older) leaves the row unchanged and returns ErrTOTPReplay,
// which is what prevents a captured code from being used twice.
func (s *Store) RecordUserTOTPStep(userID string, step int64) error {
	res, err := s.db.Exec(
		`UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?`,
		step, NormalizeID(userID), step,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrTOTPReplay
	}
	return nil
}

// DisableUserTOTP clears the secret, the enabled flag, and the replay
// watermark, returning the user to password-only auth.
func (s *Store) DisableUserTOTP(userID string) error {
	res, err := s.db.Exec(
		`UPDATE users SET totp_secret = '', totp_enabled = 0, totp_last_step = 0 WHERE id = ?`,
		NormalizeID(userID),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
