package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// UserConfigExtras holds the UserConfiguration fields that do not have
// dedicated legacy columns. It is stored as JSON in users.config_json.
type UserConfigExtras struct {
	PlayDefaultAudioTrack      bool     `json:"PlayDefaultAudioTrack"`
	DisplayMissingEpisodes     bool     `json:"DisplayMissingEpisodes"`
	GroupedFolders             []string `json:"GroupedFolders"`
	DisplayCollectionsView     bool     `json:"DisplayCollectionsView"`
	EnableLocalPassword        bool     `json:"EnableLocalPassword"`
	LatestItemsExcludes        []string `json:"LatestItemsExcludes"`
	RememberAudioSelections    bool     `json:"RememberAudioSelections"`
	RememberSubtitleSelections bool     `json:"RememberSubtitleSelections"`
	EnableNextEpisodeAutoPlay  bool     `json:"EnableNextEpisodeAutoPlay"`
	CastReceiverId             string   `json:"CastReceiverId"`
}

// DefaultUserConfigExtras returns the 10.10.7 defaults for a new user.
func DefaultUserConfigExtras() UserConfigExtras {
	return UserConfigExtras{
		PlayDefaultAudioTrack:      true,
		GroupedFolders:             []string{},
		LatestItemsExcludes:        []string{},
		RememberAudioSelections:    true,
		RememberSubtitleSelections: true,
		EnableNextEpisodeAutoPlay:  true,
		CastReceiverId:             "F007D354",
	}
}

func normalizeUserConfigExtras(extras UserConfigExtras) UserConfigExtras {
	if extras.GroupedFolders == nil {
		extras.GroupedFolders = []string{}
	}
	if extras.LatestItemsExcludes == nil {
		extras.LatestItemsExcludes = []string{}
	}
	if strings.TrimSpace(extras.CastReceiverId) == "" {
		extras.CastReceiverId = "F007D354"
	}
	return extras
}

// UserPolicyExtras holds the UserPolicy fields that are not stored in dedicated
// columns (admin/hidden/disabled/remote/schedules/folders stay in columns for
// enforcement and existing admin-console queries).
type UserPolicyExtras struct {
	EnableCollectionManagement       bool     `json:"EnableCollectionManagement"`
	EnableSubtitleManagement         bool     `json:"EnableSubtitleManagement"`
	EnableLyricManagement            bool     `json:"EnableLyricManagement"`
	BlockedTags                      []string `json:"BlockedTags"`
	AllowedTags                      []string `json:"AllowedTags"`
	EnableUserPreferenceAccess       bool     `json:"EnableUserPreferenceAccess"`
	BlockUnratedItems                []string `json:"BlockUnratedItems"`
	EnableRemoteControlOfOtherUsers  bool     `json:"EnableRemoteControlOfOtherUsers"`
	EnableSharedDeviceControl        bool     `json:"EnableSharedDeviceControl"`
	EnableLiveTvManagement           bool     `json:"EnableLiveTvManagement"`
	EnableLiveTvAccess               bool     `json:"EnableLiveTvAccess"`
	EnableMediaPlayback              bool     `json:"EnableMediaPlayback"`
	EnableAudioPlaybackTranscoding   bool     `json:"EnableAudioPlaybackTranscoding"`
	EnableVideoPlaybackTranscoding   bool     `json:"EnableVideoPlaybackTranscoding"`
	EnablePlaybackRemuxing           bool     `json:"EnablePlaybackRemuxing"`
	ForceRemoteSourceTranscoding     bool     `json:"ForceRemoteSourceTranscoding"`
	EnableContentDeletion            bool     `json:"EnableContentDeletion"`
	EnableContentDeletionFromFolders []string `json:"EnableContentDeletionFromFolders"`
	EnableContentDownloading         bool     `json:"EnableContentDownloading"`
	EnableSyncTranscoding            bool     `json:"EnableSyncTranscoding"`
	EnableMediaConversion            bool     `json:"EnableMediaConversion"`
	EnabledDevices                   []string `json:"EnabledDevices"`
	EnableAllDevices                 bool     `json:"EnableAllDevices"`
	EnabledChannels                  []string `json:"EnabledChannels"`
	EnableAllChannels                bool     `json:"EnableAllChannels"`
	// EnableAllFolders is the explicit folder-access mode recorded from the
	// Jellyfin policy route. nil means the state was never recorded (legacy):
	// hydration then falls back to the historical enabled_libraries_json
	// semantics where an empty list means "all libraries". true means every
	// library is granted; false means enabled_libraries_json is the
	// authoritative allowlist, and an explicit empty list is deny-all
	// (official probe5 rec12: EnableAllFolders=false with EnabledFolders=[]).
	// It is a *bool so "absent" stays distinguishable from an explicit false.
	EnableAllFolders           *bool    `json:"EnableAllFolders,omitempty"`
	InvalidLoginAttemptCount   int      `json:"InvalidLoginAttemptCount"`
	LoginAttemptsBeforeLockout int      `json:"LoginAttemptsBeforeLockout"`
	MaxActiveSessions          int      `json:"MaxActiveSessions"`
	EnablePublicSharing        bool     `json:"EnablePublicSharing"`
	BlockedMediaFolders        []string `json:"BlockedMediaFolders"`
	BlockedChannels            []string `json:"BlockedChannels"`
	RemoteClientBitrateLimit   int      `json:"RemoteClientBitrateLimit"`
	AuthenticationProviderId   string   `json:"AuthenticationProviderId"`
	PasswordResetProviderId    string   `json:"PasswordResetProviderId"`
	SyncPlayAccess             string   `json:"SyncPlayAccess"`
}

// DefaultUserPolicyExtras returns the Jellyfin 10.10.7 default permissions and
// policy values (Jellyfin.Data.Entities.User.AddDefaultPermissions).
func DefaultUserPolicyExtras() UserPolicyExtras {
	return UserPolicyExtras{
		BlockedTags:                      []string{},
		AllowedTags:                      []string{},
		EnableUserPreferenceAccess:       true,
		BlockUnratedItems:                []string{},
		EnableSharedDeviceControl:        true,
		EnableLiveTvManagement:           true,
		EnableLiveTvAccess:               true,
		EnableMediaPlayback:              true,
		EnableAudioPlaybackTranscoding:   true,
		EnableVideoPlaybackTranscoding:   true,
		EnablePlaybackRemuxing:           true,
		EnableContentDeletionFromFolders: []string{},
		EnableContentDownloading:         true,
		EnableSyncTranscoding:            true,
		EnableMediaConversion:            true,
		EnabledDevices:                   []string{},
		EnableAllDevices:                 true,
		EnabledChannels:                  []string{},
		EnableAllChannels:                true,
		LoginAttemptsBeforeLockout:       -1,
		EnablePublicSharing:              true,
		BlockedMediaFolders:              []string{},
		BlockedChannels:                  []string{},
		AuthenticationProviderId:         "Jellyfin.Server.Implementations.Users.DefaultAuthenticationProvider",
		PasswordResetProviderId:          "Jellyfin.Server.Implementations.Users.DefaultPasswordResetProvider",
		SyncPlayAccess:                   "CreateAndJoinGroups",
	}
}

func normalizeUserPolicyExtras(extras UserPolicyExtras) UserPolicyExtras {
	if extras.BlockedTags == nil {
		extras.BlockedTags = []string{}
	}
	if extras.AllowedTags == nil {
		extras.AllowedTags = []string{}
	}
	if extras.BlockUnratedItems == nil {
		extras.BlockUnratedItems = []string{}
	}
	if extras.EnableContentDeletionFromFolders == nil {
		extras.EnableContentDeletionFromFolders = []string{}
	}
	if extras.EnabledDevices == nil {
		extras.EnabledDevices = []string{}
	}
	if extras.EnabledChannels == nil {
		extras.EnabledChannels = []string{}
	}
	if extras.BlockedMediaFolders == nil {
		extras.BlockedMediaFolders = []string{}
	}
	if extras.BlockedChannels == nil {
		extras.BlockedChannels = []string{}
	}
	if strings.TrimSpace(extras.AuthenticationProviderId) == "" {
		extras.AuthenticationProviderId = "Jellyfin.Server.Implementations.Users.DefaultAuthenticationProvider"
	}
	if strings.TrimSpace(extras.PasswordResetProviderId) == "" {
		extras.PasswordResetProviderId = "Jellyfin.Server.Implementations.Users.DefaultPasswordResetProvider"
	}
	if strings.TrimSpace(extras.SyncPlayAccess) == "" {
		extras.SyncPlayAccess = "CreateAndJoinGroups"
	}
	return extras
}

// UserConfigurationValues is the complete persisted UserConfiguration payload.
type UserConfigurationValues struct {
	AudioLanguagePreference    string
	SubtitleLanguagePreference string
	SubtitleMode               string
	OrderedViews               []string
	MyMediaExcludes            []string
	HidePlayedInLatest         bool
	Extras                     UserConfigExtras
}

// UpdateUserConfigurationValues atomically persists the full configuration.
func (s *Store) UpdateUserConfigurationValues(userID string, v UserConfigurationValues) error {
	userID = NormalizeID(userID)
	if v.SubtitleMode == "" {
		v.SubtitleMode = "Default"
	}
	extras := normalizeUserConfigExtras(v.Extras)
	configJSON, err := json.Marshal(extras)
	if err != nil {
		return err
	}
	ordered, err := json.Marshal(nonNilSlice(v.OrderedViews))
	if err != nil {
		return err
	}
	excludes, err := json.Marshal(nonNilSlice(v.MyMediaExcludes))
	if err != nil {
		return err
	}
	res, err := s.db.Exec(
		`UPDATE users SET audio_lang = ?, subtitle_lang = ?, subtitle_mode = ?,
		 ordered_views_json = ?, my_media_excludes_json = ?, hide_played_in_latest = ?, config_json = ?
		 WHERE id = ?`,
		strings.ToLower(strings.TrimSpace(v.AudioLanguagePreference)),
		strings.ToLower(strings.TrimSpace(v.SubtitleLanguagePreference)),
		v.SubtitleMode,
		string(ordered),
		string(excludes),
		boolInt(v.HidePlayedInLatest),
		string(configJSON),
		userID,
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

// UserPolicyValues is the complete persisted UserPolicy payload.
type UserPolicyValues struct {
	IsAdministrator    bool
	IsHidden           bool
	IsDisabled         bool
	EnableRemoteAccess bool
	EnabledLibraries   []string
	MaxParentalRating  int
	AccessSchedules    []AccessSchedule
	Extras             UserPolicyExtras
}

// UpdateUserPolicyValues atomically persists all UserPolicy fields.
func (s *Store) UpdateUserPolicyValues(userID string, v UserPolicyValues) error {
	userID = NormalizeID(userID)
	if err := ValidateAccessSchedules(v.AccessSchedules); err != nil {
		return err
	}
	if v.AccessSchedules == nil {
		v.AccessSchedules = []AccessSchedule{}
	}
	if v.MaxParentalRating < 0 {
		v.MaxParentalRating = 0
	}
	extras := normalizeUserPolicyExtras(v.Extras)
	// Jellyfin stores 0 as the default lockout threshold of 3 attempts; -1
	// means disabled and round-trips as -1.
	if extras.LoginAttemptsBeforeLockout == 0 {
		extras.LoginAttemptsBeforeLockout = 3
	}
	policyJSON, err := json.Marshal(extras)
	if err != nil {
		return err
	}
	schedulesJSON, err := json.Marshal(v.AccessSchedules)
	if err != nil {
		return err
	}
	libs, err := json.Marshal(nonNilSlice(v.EnabledLibraries))
	if err != nil {
		return err
	}
	res, err := s.db.Exec(
		`UPDATE users SET is_admin = ?, is_hidden = ?, is_disabled = ?, enable_remote_access = ?,
		 enabled_libraries_json = ?, max_parental_rating = ?, access_schedules_json = ?, policy_json = ?
		 WHERE id = ?`,
		boolInt(v.IsAdministrator), boolInt(v.IsHidden), boolInt(v.IsDisabled), boolInt(v.EnableRemoteAccess),
		string(libs), v.MaxParentalRating, string(schedulesJSON), string(policyJSON), userID,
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

// RevokeUserSessions deletes all sessions for userID except exceptToken.
func (s *Store) RevokeUserSessions(userID, exceptToken string) error {
	userID = NormalizeID(userID)
	// Static API keys are separate credentials and survive user password
	// changes/revocations, matching Jellyfin's DeviceManager token revocation.
	if exceptToken == "" {
		_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND is_api_key = 0`, userID)
		return err
	}
	_, err := s.db.Exec(`DELETE FROM sessions WHERE user_id = ? AND is_api_key = 0 AND token != ?`, userID, exceptToken)
	return err
}

// VerifyUserPassword checks a user's password without touching login activity.
func (s *Store) VerifyUserPassword(userID, password string) (bool, error) {
	u, err := s.GetUserByID(userID)
	if err != nil {
		return false, err
	}
	if u.PasswordHash == "" {
		return password == "", nil
	}
	return bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) == nil, nil
}

var validUsernameRE = regexp.MustCompile(`^[\p{L}\p{N}\p{M}_ \-'._@]+$`)

// ValidUsername matches Jellyfin's ValidUsernameRegex.
func ValidUsername(name string) bool {
	return !strings.ContainsAny(name, "\r\n\t") && validUsernameRE.MatchString(strings.TrimSpace(name))
}

// RenameUser updates the username after Jellyfin's username validation.
func (s *Store) RenameUser(userID, name string) error {
	userID = NormalizeID(userID)
	name = strings.TrimSpace(name)
	if !ValidUsername(name) {
		return fmt.Errorf("invalid username %q", name)
	}
	res, err := s.db.Exec(`UPDATE users SET username = ? WHERE id = ?`, name, userID)
	if err != nil {
		return fmt.Errorf("rename user: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// PasswordResetFile holds the on-disk reset request format used by
// /Users/ForgotPassword and /Users/ForgotPassword/Pin.
type PasswordResetFile struct {
	PinFile        string `json:"PinFile"`
	ExpirationDate string `json:"ExpirationDate"`
	Pin            string `json:"Pin"`
	UserName       string `json:"UserName"`
}

func decodeUserExtras(u *User, configJSON, policyJSON string) {
	cfg := DefaultUserConfigExtras()
	if strings.TrimSpace(configJSON) != "" {
		_ = json.Unmarshal([]byte(configJSON), &cfg)
	}
	u.Config = normalizeUserConfigExtras(cfg)
	policy := DefaultUserPolicyExtras()
	if strings.TrimSpace(policyJSON) != "" {
		_ = json.Unmarshal([]byte(policyJSON), &policy)
	}
	u.Policy = normalizeUserPolicyExtras(policy)
}
