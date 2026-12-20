package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("not found")

// ErrAuthFailed is returned on invalid username or password.
var ErrAuthFailed = errors.New("authentication failed")

// User represents an isolated Tektifin user account.
type User struct {
	ID                 string           `json:"id"`
	Username           string           `json:"username"`
	PasswordHash       string           `json:"-"`
	IsAdmin            bool             `json:"is_admin"`
	StreamMode         string           `json:"stream_mode"` // "auto" | "redirect" | "proxy"
	AudioLang          string           `json:"audio_lang"`
	SubtitleLang       string           `json:"subtitle_lang"`
	SubtitleMode       string           `json:"subtitle_mode"` // "Default" | "Always" | "OnlyForced" | "None" | "Smart"
	LANRedirect        bool             `json:"lan_redirect"`
	AniListToken       string           `json:"-"`
	AniListLinked      bool             `json:"anilist_linked"`
	EnabledLibraries   []string         `json:"enabled_libraries"` // empty = all libraries enabled
	MaxParentalRating  int              `json:"max_parental_rating"`
	AvatarTag          string           `json:"avatar_tag"`
	OrderedViews       []string         `json:"ordered_views"`
	MyMediaExcludes    []string         `json:"my_media_excludes"`
	HidePlayedInLatest bool             `json:"hide_played_in_latest"`
	EnableRemoteAccess bool             `json:"enable_remote_access"`
	AccessSchedules    []AccessSchedule `json:"access_schedules"`
	IsHidden           bool             `json:"is_hidden"`
	IsDisabled         bool             `json:"is_disabled"`
	Config             UserConfigExtras `json:"-"`
	Policy             UserPolicyExtras `json:"-"`
	CreatedAt          int64            `json:"created_at"`
	LastLoginAt        int64            `json:"last_login_at"`
	LastActivityAt     int64            `json:"last_activity_at"`
}

// Session represents an authenticated Jellyfin client token or static API key.
type Session struct {
	Token      string `json:"token"`
	UserID     string `json:"user_id"`
	Username   string `json:"username,omitempty"`
	Client     string `json:"client"`
	Device     string `json:"device"`
	DeviceID   string `json:"device_id"`
	Version    string `json:"version"`
	IsAPIKey   bool   `json:"is_api_key"`
	Label      string `json:"label"`
	CreatedAt  int64  `json:"created_at"`
	LastSeenAt int64  `json:"last_seen_at"`
}

// CreateUser creates a new user with bcrypt-hashed password (cost 10).
func (s *Store) CreateUser(username, password string, isAdmin bool, streamMode string) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, fmt.Errorf("username cannot be empty")
	}
	if streamMode == "" {
		streamMode = "auto"
	}
	switch streamMode {
	case "auto", "redirect", "proxy":
	default:
		return nil, fmt.Errorf("invalid stream_mode %q", streamMode)
	}
	hash := ""
	if password != "" {
		rawHash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return nil, fmt.Errorf("hash password: %w", err)
		}
		hash = string(rawHash)
	}
	now := nowUnix()
	u := &User{
		ID:                 NewRandomID(),
		Username:           username,
		PasswordHash:       hash,
		IsAdmin:            isAdmin,
		StreamMode:         streamMode,
		SubtitleMode:       "Default",
		EnabledLibraries:   []string{},
		OrderedViews:       []string{},
		MyMediaExcludes:    []string{},
		HidePlayedInLatest: true,
		EnableRemoteAccess: true,
		AccessSchedules:    []AccessSchedule{},
		IsHidden:           true,
		IsDisabled:         false,
		Config:             DefaultUserConfigExtras(),
		Policy:             DefaultUserPolicyExtras(),
		CreatedAt:          now,
	}
	configJSON, _ := json.Marshal(u.Config)
	policyJSON, _ := json.Marshal(u.Policy)
	adminInt := 0
	if isAdmin {
		adminInt = 1
	}
	_, err := s.db.Exec(
		`INSERT INTO users(id, username, password_hash, is_admin, stream_mode, is_hidden, is_disabled, config_json, policy_json, created_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.Username, u.PasswordHash, adminInt, u.StreamMode, boolInt(u.IsHidden), boolInt(u.IsDisabled),
		string(configJSON), string(policyJSON), u.CreatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("insert user %q: %w", username, err)
	}
	return u, nil
}

// AuthenticateUser verifies username+password using bcrypt.
func (s *Store) AuthenticateUser(username, password string) (*User, error) {
	u, err := s.GetUserByUsername(username)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrAuthFailed
		}
		return nil, err
	}
	if u.PasswordHash == "" {
		if password != "" {
			return nil, ErrAuthFailed
		}
	} else if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return nil, ErrAuthFailed
	}
	now := nowUnix()
	_, _ = s.db.Exec(`UPDATE users SET last_login_at = ?, last_activity_at = ? WHERE id = ?`, now, now, u.ID)
	u.LastLoginAt = now
	u.LastActivityAt = now
	return u, nil
}

// ChangeOwnPassword verifies currentPw (unless skipCurrentCheck is true for admins) and updates password.
func (s *Store) ChangeOwnPassword(userID, currentPw, newPw string, skipCurrentCheck bool) error {
	u, err := s.GetUserByID(userID)
	if err != nil {
		return err
	}
	if !skipCurrentCheck {
		if u.PasswordHash == "" {
			if currentPw != "" {
				return ErrAuthFailed
			}
		} else if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(currentPw)); err != nil {
			return ErrAuthFailed
		}
	}
	if u.IsAdmin && strings.TrimSpace(newPw) == "" {
		return fmt.Errorf("admin user passwords must not be empty")
	}
	return s.UpdateUserPassword(u.ID, newPw)
}

const selectUserCols = `id, username, password_hash, is_admin, stream_mode, audio_lang, subtitle_lang, subtitle_mode, lan_redirect, anilist_token, enabled_libraries_json, max_parental_rating, avatar_tag, ordered_views_json, my_media_excludes_json, hide_played_in_latest, created_at, last_login_at, last_activity_at, enable_remote_access, access_schedules_json, is_hidden, is_disabled, config_json, policy_json`

func scanUser(r rowScanner) (*User, error) {
	var u User
	var adminInt, lanInt, hidePlayedInt, remoteInt, hiddenInt, disabledInt int
	var enLibsJSON, ordViewsJSON, excJSON, schedJSON, configJSON, policyJSON string
	if err := r.Scan(
		&u.ID, &u.Username, &u.PasswordHash, &adminInt, &u.StreamMode,
		&u.AudioLang, &u.SubtitleLang, &u.SubtitleMode, &lanInt, &u.AniListToken,
		&enLibsJSON, &u.MaxParentalRating, &u.AvatarTag, &ordViewsJSON, &excJSON, &hidePlayedInt,
		&u.CreatedAt, &u.LastLoginAt, &u.LastActivityAt, &remoteInt, &schedJSON, &hiddenInt, &disabledInt,
		&configJSON, &policyJSON,
	); err != nil {
		return nil, err
	}
	u.IsAdmin = adminInt != 0
	u.LANRedirect = lanInt != 0
	u.HidePlayedInLatest = hidePlayedInt != 0
	u.EnableRemoteAccess = remoteInt != 0
	u.IsHidden = hiddenInt != 0
	u.IsDisabled = disabledInt != 0
	u.AccessSchedules = []AccessSchedule{}
	if schedJSON != "" {
		_ = json.Unmarshal([]byte(schedJSON), &u.AccessSchedules)
	}
	if u.AccessSchedules == nil {
		u.AccessSchedules = []AccessSchedule{}
	}
	decodeUserExtras(&u, configJSON, policyJSON)
	u.AniListLinked = strings.TrimSpace(u.AniListToken) != ""
	if u.SubtitleMode == "" {
		u.SubtitleMode = "Default"
	}
	_ = json.Unmarshal([]byte(enLibsJSON), &u.EnabledLibraries)
	_ = json.Unmarshal([]byte(ordViewsJSON), &u.OrderedViews)
	_ = json.Unmarshal([]byte(excJSON), &u.MyMediaExcludes)
	if u.EnabledLibraries == nil {
		u.EnabledLibraries = []string{}
	}
	if u.OrderedViews == nil {
		u.OrderedViews = []string{}
	}
	if u.MyMediaExcludes == nil {
		u.MyMediaExcludes = []string{}
	}
	return &u, nil
}

// GetUserByID fetches a user by normalized Jellyfin UUID.
func (s *Store) GetUserByID(id string) (*User, error) {
	id = NormalizeID(id)
	u, err := scanUser(s.reader().QueryRow(`SELECT `+selectUserCols+` FROM users WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return u, err
}

// GetUserByUsername fetches a user case-insensitively.
func (s *Store) GetUserByUsername(username string) (*User, error) {
	u, err := scanUser(s.reader().QueryRow(`SELECT `+selectUserCols+` FROM users WHERE username = ? COLLATE NOCASE`, strings.TrimSpace(username)))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return u, err
}

// ListUsers returns all users ordered alphabetically.
func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.reader().Query(`SELECT ` + selectUserCols + ` FROM users ORDER BY username COLLATE NOCASE ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// UpdateUserPassword replaces a user's bcrypt password hash.
func (s *Store) UpdateUserPassword(userID, newPassword string) error {
	userID = NormalizeID(userID)
	hash := ""
	if newPassword != "" {
		rawHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		hash = string(rawHash)
	}
	res, err := s.db.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, hash, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateUserSettings updates admin flag and stream mode.
func (s *Store) UpdateUserSettings(userID string, isAdmin bool, streamMode string) error {
	userID = NormalizeID(userID)
	switch streamMode {
	case "auto", "redirect", "proxy":
	default:
		return fmt.Errorf("invalid stream_mode %q", streamMode)
	}
	res, err := s.db.Exec(`UPDATE users SET is_admin = ?, stream_mode = ? WHERE id = ?`, boolInt(isAdmin), streamMode, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateUserPreferences updates per-user audio/subtitle preferences and optional LAN redirect mode.
func (s *Store) UpdateUserPreferences(userID, audioLang, subtitleLang, subtitleMode string, lanRedirect *bool) error {
	userID = NormalizeID(userID)
	if subtitleMode == "" {
		subtitleMode = "Default"
	}
	if lanRedirect != nil {
		_, err := s.db.Exec(
			`UPDATE users SET audio_lang = ?, subtitle_lang = ?, subtitle_mode = ?, lan_redirect = ? WHERE id = ?`,
			strings.ToLower(strings.TrimSpace(audioLang)),
			strings.ToLower(strings.TrimSpace(subtitleLang)),
			subtitleMode,
			boolInt(*lanRedirect),
			userID,
		)
		return err
	}
	_, err := s.db.Exec(
		`UPDATE users SET audio_lang = ?, subtitle_lang = ?, subtitle_mode = ? WHERE id = ?`,
		strings.ToLower(strings.TrimSpace(audioLang)),
		strings.ToLower(strings.TrimSpace(subtitleLang)),
		subtitleMode,
		userID,
	)
	return err
}

// UpdateUserHomePrefs persists per-user Home view ordering, hidden libraries, and HidePlayedInLatest.
func (s *Store) UpdateUserHomePrefs(userID string, orderedViews, myMediaExcludes []string, hidePlayedInLatest *bool) error {
	userID = NormalizeID(userID)
	if orderedViews != nil {
		raw, _ := json.Marshal(nonNilSlice(orderedViews))
		if _, err := s.db.Exec(`UPDATE users SET ordered_views_json = ? WHERE id = ?`, string(raw), userID); err != nil {
			return err
		}
	}
	if myMediaExcludes != nil {
		raw, _ := json.Marshal(nonNilSlice(myMediaExcludes))
		if _, err := s.db.Exec(`UPDATE users SET my_media_excludes_json = ? WHERE id = ?`, string(raw), userID); err != nil {
			return err
		}
	}
	if hidePlayedInLatest != nil {
		if _, err := s.db.Exec(`UPDATE users SET hide_played_in_latest = ? WHERE id = ?`, boolInt(*hidePlayedInLatest), userID); err != nil {
			return err
		}
	}
	return nil
}

// UpdateUserPermissions updates per-user library restrictions (empty = all libraries) and max parental rating (0 = unrestricted).
func (s *Store) UpdateUserPermissions(userID string, enabledLibraries []string, maxParentalRating int) error {
	userID = NormalizeID(userID)
	norm := make([]string, 0, len(enabledLibraries))
	for _, id := range enabledLibraries {
		if n := NormalizeID(id); n != "" {
			norm = append(norm, n)
		}
	}
	raw, _ := json.Marshal(norm)
	if maxParentalRating < 0 {
		maxParentalRating = 0
	}
	_, err := s.db.Exec(`UPDATE users SET enabled_libraries_json = ?, max_parental_rating = ? WHERE id = ?`, string(raw), maxParentalRating, userID)
	return err
}

// SetUserAvatarTag persists the cached avatar tag (or "" to clear).
func (s *Store) SetUserAvatarTag(userID, tag string) error {
	_, err := s.db.Exec(`UPDATE users SET avatar_tag = ? WHERE id = ?`, strings.TrimSpace(tag), NormalizeID(userID))
	return err
}

// SetUserAniListToken stores or clears a user's optional AniList OAuth token.
func (s *Store) SetUserAniListToken(userID, token string) error {
	_, err := s.db.Exec(`UPDATE users SET anilist_token = ? WHERE id = ?`, strings.TrimSpace(token), NormalizeID(userID))
	return err
}

// DeleteUser removes a user and cascades sessions & watch data.
func (s *Store) DeleteUser(userID string) error {
	userID = NormalizeID(userID)
	res, err := s.db.Exec(`DELETE FROM users WHERE id = ?`, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Stale-session retention. A login session unused for staleSessionMaxAge is
// deleted; the opportunistic prune runs at most once per sessionPruneInterval so
// the normal login path costs one atomic load and no query.
const (
	staleSessionMaxAge   = int64(90 * 24 * 3600)
	sessionPruneInterval = int64(3600)
)

// CreateSession issues a new random bearer token for a logged-in client or API key.
func (s *Store) CreateSession(userID, client, device, deviceID, version string, isAPIKey bool, label string) (*Session, error) {
	userID = NormalizeID(userID)
	now := nowUnix()
	// Opportunistic retention: whoever logs in first after the interval elapses
	// pays for the prune, and only one of them can win the compare-and-swap.
	if prev := s.lastSessionPrune.Load(); now-prev >= sessionPruneInterval &&
		s.lastSessionPrune.CompareAndSwap(prev, now) {
		_, _ = s.PruneStaleSessions(staleSessionMaxAge)
	}
	sess := &Session{
		Token:      NewToken(),
		UserID:     userID,
		Client:     client,
		Device:     device,
		DeviceID:   deviceID,
		Version:    version,
		IsAPIKey:   isAPIKey,
		Label:      label,
		CreatedAt:  now,
		LastSeenAt: now,
	}
	if !isAPIKey && deviceID != "" {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND device_id = ? AND is_api_key = 0`, userID, deviceID)
	}
	_, err := s.db.Exec(
		`INSERT INTO sessions(token, user_id, client, device, device_id, version, is_api_key, label, created_at, last_seen_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.Token, sess.UserID, sess.Client, sess.Device, sess.DeviceID, sess.Version, boolInt(isAPIKey), sess.Label, sess.CreatedAt, sess.LastSeenAt,
	)
	if err != nil {
		return nil, err
	}
	return sess, nil
}

// LookupSession resolves a token to its Session and User, updating last_seen_at opportunistically.
func (s *Store) LookupSession(token string) (*Session, *User, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, nil, ErrNotFound
	}
	var sess Session
	var u User
	var apiInt, adminInt, lanInt, hidePlayedInt, remoteInt, hiddenInt, disabledInt int
	var enLibsJSON, ordViewsJSON, excJSON, schedJSON, configJSON, policyJSON string
	err := s.reader().QueryRow(`
		SELECT s.token, s.user_id, s.client, s.device, s.device_id, s.version, s.is_api_key, s.label, s.created_at, s.last_seen_at,
		       u.id, u.username, u.password_hash, u.is_admin, u.stream_mode, u.audio_lang, u.subtitle_lang, u.subtitle_mode, u.lan_redirect, u.anilist_token,
		       u.enabled_libraries_json, u.max_parental_rating, u.avatar_tag, u.ordered_views_json, u.my_media_excludes_json, u.hide_played_in_latest,
		       u.created_at, u.last_login_at, u.last_activity_at, u.enable_remote_access, u.access_schedules_json,
		       u.is_hidden, u.is_disabled, u.config_json, u.policy_json
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token = ?`, token,
	).Scan(
		&sess.Token, &sess.UserID, &sess.Client, &sess.Device, &sess.DeviceID, &sess.Version, &apiInt, &sess.Label, &sess.CreatedAt, &sess.LastSeenAt,
		&u.ID, &u.Username, &u.PasswordHash, &adminInt, &u.StreamMode, &u.AudioLang, &u.SubtitleLang, &u.SubtitleMode, &lanInt, &u.AniListToken,
		&enLibsJSON, &u.MaxParentalRating, &u.AvatarTag, &ordViewsJSON, &excJSON, &hidePlayedInt,
		&u.CreatedAt, &u.LastLoginAt, &u.LastActivityAt, &remoteInt, &schedJSON,
		&hiddenInt, &disabledInt, &configJSON, &policyJSON,
	)
	if err == sql.ErrNoRows {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	sess.IsAPIKey = apiInt != 0
	sess.Username = u.Username
	u.IsAdmin = adminInt != 0
	u.LANRedirect = lanInt != 0
	u.HidePlayedInLatest = hidePlayedInt != 0
	u.EnableRemoteAccess = remoteInt != 0
	u.IsHidden = hiddenInt != 0
	u.IsDisabled = disabledInt != 0
	u.AccessSchedules = []AccessSchedule{}
	if schedJSON != "" {
		_ = json.Unmarshal([]byte(schedJSON), &u.AccessSchedules)
	}
	if u.AccessSchedules == nil {
		u.AccessSchedules = []AccessSchedule{}
	}
	decodeUserExtras(&u, configJSON, policyJSON)
	u.AniListLinked = strings.TrimSpace(u.AniListToken) != ""
	if u.SubtitleMode == "" {
		u.SubtitleMode = "Default"
	}
	_ = json.Unmarshal([]byte(enLibsJSON), &u.EnabledLibraries)
	_ = json.Unmarshal([]byte(ordViewsJSON), &u.OrderedViews)
	_ = json.Unmarshal([]byte(excJSON), &u.MyMediaExcludes)
	if u.EnabledLibraries == nil {
		u.EnabledLibraries = []string{}
	}
	if u.OrderedViews == nil {
		u.OrderedViews = []string{}
	}
	if u.MyMediaExcludes == nil {
		u.MyMediaExcludes = []string{}
	}

	now := nowUnix()
	if now-sess.LastSeenAt >= 60 {
		// Hand both stamps to the background writer: the returned values stay
		// fresh for this request while the two UPDATEs commit off the request
		// path in one transaction instead of two.
		s.touchSession(token, u.ID, now)
		sess.LastSeenAt = now
		u.LastActivityAt = now
	}
	return &sess, &u, nil
}

// DeleteSession revokes a single bearer token or API key.
func (s *Store) DeleteSession(token string) error {
	if _, err := s.db.Exec(`DELETE FROM sessions WHERE token = ?`, strings.TrimSpace(token)); err != nil {
		return err
	}
	return s.cleanupOrphanedSessionStateP14a()
}

// ListDevices returns all logged-in client sessions (excluding static API keys).
func (s *Store) ListDevices(userID string, isAdmin bool) ([]Session, error) {
	var rows *sql.Rows
	var err error
	if isAdmin {
		rows, err = s.reader().Query(`
			SELECT s.token, s.user_id, u.username, s.client, s.device, s.device_id, s.version, s.is_api_key, s.label, s.created_at, s.last_seen_at
			FROM sessions s JOIN users u ON u.id = s.user_id
			WHERE s.is_api_key = 0 ORDER BY s.last_seen_at DESC`)
	} else {
		rows, err = s.reader().Query(`
			SELECT s.token, s.user_id, u.username, s.client, s.device, s.device_id, s.version, s.is_api_key, s.label, s.created_at, s.last_seen_at
			FROM sessions s JOIN users u ON u.id = s.user_id
			WHERE s.is_api_key = 0 AND s.user_id = ? ORDER BY s.last_seen_at DESC`, NormalizeID(userID))
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var sess Session
		var apiInt int
		if err := rows.Scan(&sess.Token, &sess.UserID, &sess.Username, &sess.Client, &sess.Device, &sess.DeviceID, &sess.Version, &apiInt, &sess.Label, &sess.CreatedAt, &sess.LastSeenAt); err != nil {
			return nil, err
		}
		sess.IsAPIKey = apiInt != 0
		out = append(out, sess)
	}
	return out, rows.Err()
}

// DeleteDevice revokes a logged-in device session by device_id or session token prefix/value.
func (s *Store) DeleteDevice(deviceOrID, callerUserID string, isAdmin bool) error {
	deviceOrID = strings.TrimSpace(deviceOrID)
	if deviceOrID == "" {
		return ErrNotFound
	}
	var res sql.Result
	var err error
	if isAdmin {
		res, err = s.db.Exec(`DELETE FROM sessions WHERE is_api_key = 0 AND (device_id = ? OR token = ? OR substr(token, 1, 16) = ?)`, deviceOrID, deviceOrID, deviceOrID)
	} else {
		res, err = s.db.Exec(`DELETE FROM sessions WHERE is_api_key = 0 AND user_id = ? AND (device_id = ? OR token = ? OR substr(token, 1, 16) = ?)`, NormalizeID(callerUserID), deviceOrID, deviceOrID, deviceOrID)
	}
	if err != nil {
		return err
	}
	if err := s.cleanupOrphanedSessionStateP14a(); err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ListAPIKeys lists static API keys (e.g. for Seerr / scripts).
func (s *Store) ListAPIKeys() ([]Session, error) {
	rows, err := s.reader().Query(`
		SELECT token, user_id, client, device, device_id, version, is_api_key, label, created_at, last_seen_at
		FROM sessions WHERE is_api_key = 1 ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var sess Session
		var apiInt int
		if err := rows.Scan(&sess.Token, &sess.UserID, &sess.Client, &sess.Device, &sess.DeviceID, &sess.Version, &apiInt, &sess.Label, &sess.CreatedAt, &sess.LastSeenAt); err != nil {
			return nil, err
		}
		sess.IsAPIKey = apiInt != 0
		out = append(out, sess)
	}
	return out, rows.Err()
}

// TokenID returns a non-secret opaque identifier for a session token: the first
// 16 hex characters of its SHA-256 digest. Admin listings show this instead of
// the token, and revocation accepts either form.
func TokenID(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])[:16]
}

// DeleteAPIKeyByID revokes a static API key by its raw token or by the TokenID
// published in the admin API key listing.
func (s *Store) DeleteAPIKeyByID(idOrToken string) error {
	key := strings.TrimSpace(idOrToken)
	if key == "" {
		return ErrNotFound
	}
	keys, err := s.ListAPIKeys()
	if err != nil {
		return err
	}
	for _, k := range keys {
		if k.Token != key && TokenID(k.Token) != key {
			continue
		}
		if _, err := s.db.Exec(`DELETE FROM sessions WHERE token = ? AND is_api_key = 1`, k.Token); err != nil {
			return err
		}
		return nil
	}
	return ErrNotFound
}

// GetDisplayPrefs returns raw JSON stored for a user's DisplayPreferences.
func (s *Store) GetDisplayPrefs(userID, client, prefsID string) (string, error) {
	var data string
	err := s.reader().QueryRow(
		`SELECT data_json FROM display_prefs WHERE user_id = ? AND client = ? AND prefs_id = ?`,
		NormalizeID(userID), client, prefsID,
	).Scan(&data)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return data, err
}

// SetDisplayPrefs persists DisplayPreferences JSON for a user & client.
func (s *Store) SetDisplayPrefs(userID, client, prefsID, dataJSON string) error {
	_, err := s.db.Exec(`
		INSERT INTO display_prefs(user_id, client, prefs_id, data_json)
		VALUES(?, ?, ?, ?)
		ON CONFLICT(user_id, client, prefs_id) DO UPDATE SET data_json = excluded.data_json`,
		NormalizeID(userID), client, prefsID, dataJSON,
	)
	return err
}

// DenyAllLibrariesID is a placeholder library-filter entry that matches no real
// library (real library IDs normalize to 32 lowercase hex chars). It is returned
// as the sole entry of EffectiveLibraryIDs for an explicit deny-all policy so
// that existing len(filter) > 0 SQL filters restrict to zero rows instead of
// treating an empty list as "all libraries". It is never persisted to
// enabled_libraries_json and never serialized into a DTO.
const DenyAllLibrariesID = "__deny_all_libraries__"

// CanAccessLibrary returns true when user has access to libraryID. It honors the
// explicit folder-access tri-state recorded in Policy.EnableAllFolders:
//   - true: every library is granted.
//   - false: EnabledLibraries is the authoritative allowlist; an explicit empty
//     list is deny-all (no library is granted).
//   - nil (legacy, never recorded): the historical behavior is kept, where an
//     empty EnabledLibraries means all libraries.
func (u *User) CanAccessLibrary(libraryID string) bool {
	if u == nil {
		return true
	}
	if u.Policy.EnableAllFolders != nil {
		if *u.Policy.EnableAllFolders {
			return true
		}
		want := NormalizeID(libraryID)
		for _, id := range u.EnabledLibraries {
			if NormalizeID(id) == want {
				return true
			}
		}
		return false
	}
	if len(u.EnabledLibraries) == 0 {
		return true
	}
	want := NormalizeID(libraryID)
	for _, id := range u.EnabledLibraries {
		if NormalizeID(id) == want {
			return true
		}
	}
	return false
}

// EffectiveLibraryIDs returns the library filter to apply to item and facet
// queries, preserving the same tri-state as CanAccessLibrary. Callers that pass
// a user's library list into a store query (which treats an empty list as "no
// restriction") must use this instead of the raw EnabledLibraries field so an
// explicit deny-all policy yields zero rows. Legacy users (EnableAllFolders never
// recorded) keep the historical empty-means-all behavior.
func (u *User) EffectiveLibraryIDs() []string {
	if u == nil {
		return nil
	}
	if u.Policy.EnableAllFolders != nil {
		if *u.Policy.EnableAllFolders {
			return nil
		}
		if len(u.EnabledLibraries) == 0 {
			return []string{DenyAllLibrariesID}
		}
		return u.EnabledLibraries
	}
	return u.EnabledLibraries
}

// RatingLevel maps common MPAA / TV parental ratings to Jellyfin's numeric scale (0=unrated, 1=G/TV-G, 5=PG/TV-PG, 7=PG-13/TV-14, 9=R/TV-MA, 10=NC-17).
func RatingLevel(officialRating string) int {
	switch strings.ToUpper(strings.TrimSpace(officialRating)) {
	case "G", "TV-G", "TV-Y", "TV-Y7", "U", "ALL":
		return 1
	case "PG", "TV-PG", "PG-7":
		return 5
	case "PG-13", "TV-14", "12", "12A", "13+":
		return 7
	case "R", "TV-MA", "15", "16", "16+", "M":
		return 9
	case "NC-17", "18", "18+", "X":
		return 10
	default:
		return 0
	}
}
