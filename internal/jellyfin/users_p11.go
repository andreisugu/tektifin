package jellyfin

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

type userConfigPatch struct {
	AudioLanguagePreference    *string   `json:"AudioLanguagePreference"`
	PlayDefaultAudioTrack      *bool     `json:"PlayDefaultAudioTrack"`
	SubtitleLanguagePreference *string   `json:"SubtitleLanguagePreference"`
	DisplayMissingEpisodes     *bool     `json:"DisplayMissingEpisodes"`
	GroupedFolders             *[]string `json:"GroupedFolders"`
	SubtitleMode               *string   `json:"SubtitleMode"`
	DisplayCollectionsView     *bool     `json:"DisplayCollectionsView"`
	EnableLocalPassword        *bool     `json:"EnableLocalPassword"`
	OrderedViews               *[]string `json:"OrderedViews"`
	LatestItemsExcludes        *[]string `json:"LatestItemsExcludes"`
	MyMediaExcludes            *[]string `json:"MyMediaExcludes"`
	HidePlayedInLatest         *bool     `json:"HidePlayedInLatest"`
	RememberAudioSelections    *bool     `json:"RememberAudioSelections"`
	RememberSubtitleSelections *bool     `json:"RememberSubtitleSelections"`
	EnableNextEpisodeAutoPlay  *bool     `json:"EnableNextEpisodeAutoPlay"`
	CastReceiverId             *string   `json:"CastReceiverId"`
}

func validSubtitleMode(mode string) bool {
	switch mode {
	case "Default", "Always", "OnlyForced", "None", "Smart":
		return true
	}
	return false
}

func validSyncPlayAccess(v string) bool {
	switch v {
	case "CreateAndJoinGroups", "JoinGroups", "None":
		return true
	}
	return false
}

func validUnratedItem(v string) bool {
	switch v {
	case "Movie", "Trailer", "Series", "Music", "Book", "LiveTvChannel", "LiveTvProgram", "ChannelContent", "Other":
		return true
	}
	return false
}

func (p *userConfigPatch) validate() (field, message string, ok bool) {
	if p.SubtitleMode != nil && *p.SubtitleMode != "" && !validSubtitleMode(*p.SubtitleMode) {
		return "SubtitleMode", "The SubtitleMode field is invalid.", false
	}
	return "", "", true
}

func applyUserConfigPatch(target *store.User, p *userConfigPatch) store.UserConfigurationValues {
	audio := target.AudioLang
	if p.AudioLanguagePreference != nil {
		audio = *p.AudioLanguagePreference
	}
	subLang := target.SubtitleLang
	if p.SubtitleLanguagePreference != nil {
		subLang = *p.SubtitleLanguagePreference
	}
	subMode := target.SubtitleMode
	if p.SubtitleMode != nil && *p.SubtitleMode != "" {
		subMode = *p.SubtitleMode
	}
	ordered := target.OrderedViews
	if p.OrderedViews != nil {
		ordered = *p.OrderedViews
	}
	excludes := target.MyMediaExcludes
	if p.MyMediaExcludes != nil {
		excludes = *p.MyMediaExcludes
	}
	hidePlayed := target.HidePlayedInLatest
	if p.HidePlayedInLatest != nil {
		hidePlayed = *p.HidePlayedInLatest
	}
	extras := target.Config
	if p.PlayDefaultAudioTrack != nil {
		extras.PlayDefaultAudioTrack = *p.PlayDefaultAudioTrack
	}
	if p.DisplayMissingEpisodes != nil {
		extras.DisplayMissingEpisodes = *p.DisplayMissingEpisodes
	}
	if p.GroupedFolders != nil {
		extras.GroupedFolders = append([]string{}, (*p.GroupedFolders)...)
	}
	if p.DisplayCollectionsView != nil {
		extras.DisplayCollectionsView = *p.DisplayCollectionsView
	}
	if p.EnableLocalPassword != nil {
		extras.EnableLocalPassword = *p.EnableLocalPassword
	}
	if p.LatestItemsExcludes != nil {
		extras.LatestItemsExcludes = append([]string{}, (*p.LatestItemsExcludes)...)
	}
	if p.RememberAudioSelections != nil {
		extras.RememberAudioSelections = *p.RememberAudioSelections
	}
	if p.RememberSubtitleSelections != nil {
		extras.RememberSubtitleSelections = *p.RememberSubtitleSelections
	}
	if p.EnableNextEpisodeAutoPlay != nil {
		extras.EnableNextEpisodeAutoPlay = *p.EnableNextEpisodeAutoPlay
	}
	if p.CastReceiverId != nil {
		castID := strings.TrimSpace(*p.CastReceiverId)
		if castID == "F007D354" || castID == "6F511C87" {
			extras.CastReceiverId = castID
		}
	}
	return store.UserConfigurationValues{
		AudioLanguagePreference:    audio,
		SubtitleLanguagePreference: subLang,
		SubtitleMode:               subMode,
		OrderedViews:               ordered,
		MyMediaExcludes:            excludes,
		HidePlayedInLatest:         hidePlayed,
		Extras:                     extras,
	}
}

func canUpdateUser(caller, target *store.User, restrictPreferences bool) bool {
	if caller == nil || target == nil {
		return false
	}
	if target.ID != caller.ID && !caller.IsAdmin {
		return false
	}
	if restrictPreferences && !caller.IsAdmin && !target.Policy.EnableUserPreferenceAccess {
		return false
	}
	return true
}

// handleUpdateUser serves POST /Users (UpdateUser legacy model update): rename
// and replace Configuration for the caller or, for admins, another user.
func (h *Handler) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	caller := currentUser(r)
	targetID := queryAny(r.URL.Query(), "userId", "UserId")
	if targetID == "" {
		targetID = caller.ID
	}
	target, err := h.store.GetUserByID(targetID)
	if err != nil {
		writeRouteNotFound(w)
		return
	}
	if !canUpdateUser(caller, target, true) {
		writeJSON(w, http.StatusForbidden, "User update not allowed.")
		return
	}
	var body struct {
		Name          *string          `json:"Name"`
		Configuration *userConfigPatch `json:"Configuration"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if body.Name == nil {
		// Jellyfin's UpdateUser always passes Name to RenameUser, so an
		// omitted Name fails username validation with an ArgumentException.
		writeWireException(w, wireExceptionArgument)
		return
	}
	name := strings.TrimSpace(*body.Name)
	if name != target.Username {
		if err := h.store.RenameUser(target.ID, name); err != nil {
			writeWireException(w, wireExceptionArgument)
			return
		}
	}
	if body.Configuration != nil {
		if field, message, ok := body.Configuration.validate(); !ok {
			writeWireValidationProblem(w, field, message)
			return
		}
		if err := h.store.UpdateUserConfigurationValues(target.ID, applyUserConfigPatch(target, body.Configuration)); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func generatePasswordResetPin() (string, error) {
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return fmt.Sprintf("%02X-%02X-%02X-%02X", raw[0], raw[1], raw[2], raw[3]), nil
}

func (h *Handler) passwordResetFilePath(userID string) string {
	return filepath.Join(h.cfg.DataDir, "passwordreset"+store.NormalizeID(userID)+".json")
}

// handleForgotPassword serves POST /Users/ForgotPassword. Local requests for an
// existing user receive a PinCode written to a per-user reset file; unknown
// users and remote requests receive InNetworkRequired, matching Jellyfin.
func (h *Handler) handleForgotPassword(w http.ResponseWriter, r *http.Request) {
	if !h.rateLimitCheck(w, r, h.auth) {
		return
	}
	var body struct {
		EnteredUsername string `json:"EnteredUsername"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	username := strings.TrimSpace(body.EnteredUsername)
	if username == "" {
		writeWireValidationProblem(w, "EnteredUsername", "The EnteredUsername field is required.")
		return
	}
	if !isLocalNetworkIP(h.clientIP(r)) {
		writeJSON(w, http.StatusOK, ForgotPasswordResult{Action: "InNetworkRequired", PinFile: ""})
		return
	}
	user, err := h.store.GetUserByUsername(username)
	if err != nil {
		writeJSON(w, http.StatusOK, ForgotPasswordResult{Action: "InNetworkRequired", PinFile: ""})
		return
	}
	pin, err := generatePasswordResetPin()
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	expires := h.nowTime().UTC().Add(30 * time.Minute)
	filePath := h.passwordResetFilePath(user.ID)
	payload := store.PasswordResetFile{
		PinFile:        filePath,
		ExpirationDate: expires.Format(time.RFC3339Nano),
		Pin:            pin,
		UserName:       user.Username,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if err := os.MkdirAll(h.cfg.DataDir, 0o750); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if err := os.WriteFile(filePath, encoded, 0o600); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	expiresText := expires.Format(time.RFC3339Nano)
	writeJSON(w, http.StatusOK, ForgotPasswordResult{
		Action:            "PinCode",
		PinFile:           filePath,
		PinExpirationDate: &expiresText,
	})
}

// handleForgotPasswordPin serves POST /Users/ForgotPassword/Pin using the
// DefaultPasswordResetProvider semantics: matching reset files are consumed,
// the password becomes the submitted PIN (without removing hyphens from the
// password itself), and no match/invalid PIN returns ResourceNotFound 404.
func (h *Handler) handleForgotPasswordPin(w http.ResponseWriter, r *http.Request) {
	if !h.rateLimitCheck(w, r, h.auth) {
		return
	}
	var body struct {
		Pin string `json:"Pin"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	pin := body.Pin
	if strings.TrimSpace(pin) == "" {
		writeWireValidationProblem(w, "Pin", "The Pin field is required.")
		return
	}
	entries, err := os.ReadDir(h.cfg.DataDir)
	if err != nil && !os.IsNotExist(err) {
		writeWireException(w, wireExceptionInternal)
		return
	}
	now := h.nowTime().UTC()
	usersReset := []string{}
	normalizedPin := strings.ReplaceAll(pin, "-", "")
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "passwordreset") || !strings.HasSuffix(name, ".json") {
			continue
		}
		filePath := filepath.Join(h.cfg.DataDir, name)
		raw, err := os.ReadFile(filePath)
		if err != nil {
			continue
		}
		var reset store.PasswordResetFile
		if err := json.Unmarshal(raw, &reset); err != nil {
			continue
		}
		expires, err := time.Parse(time.RFC3339Nano, reset.ExpirationDate)
		if err != nil {
			continue
		}
		if now.After(expires) {
			_ = os.Remove(filePath)
			continue
		}
		if normalizedPin == "" || strings.ReplaceAll(reset.Pin, "-", "") != normalizedPin {
			continue
		}
		user, err := h.store.GetUserByUsername(reset.UserName)
		if err != nil {
			continue
		}
		if err := h.store.UpdateUserPassword(user.ID, pin); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		usersReset = append(usersReset, user.Username)
		_ = os.Remove(filePath)
	}
	if len(usersReset) == 0 {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	writeJSON(w, http.StatusOK, PinRedeemResult{Success: true, UsersReset: usersReset})
}

type userPolicyPatch struct {
	IsAdministrator                  *bool                   `json:"IsAdministrator"`
	IsHidden                         *bool                   `json:"IsHidden"`
	EnableCollectionManagement       *bool                   `json:"EnableCollectionManagement"`
	EnableSubtitleManagement         *bool                   `json:"EnableSubtitleManagement"`
	EnableLyricManagement            *bool                   `json:"EnableLyricManagement"`
	IsDisabled                       *bool                   `json:"IsDisabled"`
	MaxParentalRating                *int                    `json:"MaxParentalRating"`
	BlockedTags                      *[]string               `json:"BlockedTags"`
	AllowedTags                      *[]string               `json:"AllowedTags"`
	EnableUserPreferenceAccess       *bool                   `json:"EnableUserPreferenceAccess"`
	AccessSchedules                  *[]store.AccessSchedule `json:"AccessSchedules"`
	BlockUnratedItems                *[]string               `json:"BlockUnratedItems"`
	EnableRemoteControlOfOtherUsers  *bool                   `json:"EnableRemoteControlOfOtherUsers"`
	EnableSharedDeviceControl        *bool                   `json:"EnableSharedDeviceControl"`
	EnableRemoteAccess               *bool                   `json:"EnableRemoteAccess"`
	EnableLiveTvManagement           *bool                   `json:"EnableLiveTvManagement"`
	EnableLiveTvAccess               *bool                   `json:"EnableLiveTvAccess"`
	EnableMediaPlayback              *bool                   `json:"EnableMediaPlayback"`
	EnableAudioPlaybackTranscoding   *bool                   `json:"EnableAudioPlaybackTranscoding"`
	EnableVideoPlaybackTranscoding   *bool                   `json:"EnableVideoPlaybackTranscoding"`
	EnablePlaybackRemuxing           *bool                   `json:"EnablePlaybackRemuxing"`
	ForceRemoteSourceTranscoding     *bool                   `json:"ForceRemoteSourceTranscoding"`
	EnableContentDeletion            *bool                   `json:"EnableContentDeletion"`
	EnableContentDeletionFromFolders *[]string               `json:"EnableContentDeletionFromFolders"`
	EnableContentDownloading         *bool                   `json:"EnableContentDownloading"`
	EnableSyncTranscoding            *bool                   `json:"EnableSyncTranscoding"`
	EnableMediaConversion            *bool                   `json:"EnableMediaConversion"`
	EnabledDevices                   *[]string               `json:"EnabledDevices"`
	EnableAllDevices                 *bool                   `json:"EnableAllDevices"`
	EnabledChannels                  *[]string               `json:"EnabledChannels"`
	EnableAllChannels                *bool                   `json:"EnableAllChannels"`
	EnabledFolders                   *[]string               `json:"EnabledFolders"`
	EnableAllFolders                 *bool                   `json:"EnableAllFolders"`
	InvalidLoginAttemptCount         *int                    `json:"InvalidLoginAttemptCount"`
	LoginAttemptsBeforeLockout       *int                    `json:"LoginAttemptsBeforeLockout"`
	MaxActiveSessions                *int                    `json:"MaxActiveSessions"`
	EnablePublicSharing              *bool                   `json:"EnablePublicSharing"`
	BlockedMediaFolders              *[]string               `json:"BlockedMediaFolders"`
	BlockedChannels                  *[]string               `json:"BlockedChannels"`
	RemoteClientBitrateLimit         *int                    `json:"RemoteClientBitrateLimit"`
	AuthenticationProviderId         *string                 `json:"AuthenticationProviderId"`
	PasswordResetProviderId          *string                 `json:"PasswordResetProviderId"`
	SyncPlayAccess                   *string                 `json:"SyncPlayAccess"`
}

func (p *userPolicyPatch) validate() (field, message string, ok bool) {
	if p.AccessSchedules != nil {
		if err := store.ValidateAccessSchedules(*p.AccessSchedules); err != nil {
			return "AccessSchedules", err.Error(), false
		}
	}
	if p.SyncPlayAccess != nil && !validSyncPlayAccess(*p.SyncPlayAccess) {
		return "SyncPlayAccess", "The SyncPlayAccess field is invalid.", false
	}
	if p.BlockUnratedItems != nil {
		for _, item := range *p.BlockUnratedItems {
			if !validUnratedItem(item) {
				return "BlockUnratedItems", "The BlockUnratedItems field contains an invalid value.", false
			}
		}
	}
	return "", "", true
}

func applyUserPolicyPatch(target *store.User, p *userPolicyPatch) store.UserPolicyValues {
	vals := store.UserPolicyValues{
		IsAdministrator:    target.IsAdmin,
		IsHidden:           target.IsHidden,
		IsDisabled:         target.IsDisabled,
		EnableRemoteAccess: target.EnableRemoteAccess,
		EnabledLibraries:   append([]string{}, target.EnabledLibraries...),
		MaxParentalRating:  target.MaxParentalRating,
		AccessSchedules:    append([]store.AccessSchedule{}, target.AccessSchedules...),
		Extras:             target.Policy,
	}
	if p.IsAdministrator != nil {
		vals.IsAdministrator = *p.IsAdministrator
	}
	if p.IsHidden != nil {
		vals.IsHidden = *p.IsHidden
	}
	if p.IsDisabled != nil {
		vals.IsDisabled = *p.IsDisabled
	}
	if p.EnableRemoteAccess != nil {
		vals.EnableRemoteAccess = *p.EnableRemoteAccess
	}
	if p.MaxParentalRating != nil {
		vals.MaxParentalRating = *p.MaxParentalRating
	}
	if p.AccessSchedules != nil {
		vals.AccessSchedules = append([]store.AccessSchedule{}, (*p.AccessSchedules)...)
	}
	// Folder access tri-state (official probe5 rec11/rec12): EnableAllFolders=true
	// grants every library and ignores EnabledFolders; false makes EnabledFolders
	// the authoritative allowlist, and an explicit empty EnabledFolders is
	// deny-all. The mode is recorded in Extras.EnableAllFolders (*bool) so an
	// explicit deny-all stays distinguishable from a legacy user whose state was
	// never recorded (nil), which keeps the historical empty-means-all behavior.
	if p.EnableAllFolders != nil || p.EnabledFolders != nil {
		all := p.EnableAllFolders != nil && *p.EnableAllFolders
		mode := all
		vals.Extras.EnableAllFolders = &mode
		if all {
			vals.EnabledLibraries = []string{}
		} else if p.EnabledFolders != nil {
			vals.EnabledLibraries = append([]string{}, (*p.EnabledFolders)...)
		}
	}
	extras := &vals.Extras
	if p.EnableCollectionManagement != nil {
		extras.EnableCollectionManagement = *p.EnableCollectionManagement
	}
	if p.EnableSubtitleManagement != nil {
		extras.EnableSubtitleManagement = *p.EnableSubtitleManagement
	}
	if p.EnableLyricManagement != nil {
		extras.EnableLyricManagement = *p.EnableLyricManagement
	}
	if p.BlockedTags != nil {
		extras.BlockedTags = append([]string{}, (*p.BlockedTags)...)
	}
	if p.AllowedTags != nil {
		extras.AllowedTags = append([]string{}, (*p.AllowedTags)...)
	}
	if p.EnableUserPreferenceAccess != nil {
		extras.EnableUserPreferenceAccess = *p.EnableUserPreferenceAccess
	}
	if p.BlockUnratedItems != nil {
		extras.BlockUnratedItems = append([]string{}, (*p.BlockUnratedItems)...)
	}
	if p.EnableRemoteControlOfOtherUsers != nil {
		extras.EnableRemoteControlOfOtherUsers = *p.EnableRemoteControlOfOtherUsers
	}
	if p.EnableSharedDeviceControl != nil {
		extras.EnableSharedDeviceControl = *p.EnableSharedDeviceControl
	}
	if p.EnableLiveTvManagement != nil {
		extras.EnableLiveTvManagement = *p.EnableLiveTvManagement
	}
	if p.EnableLiveTvAccess != nil {
		extras.EnableLiveTvAccess = *p.EnableLiveTvAccess
	}
	if p.EnableMediaPlayback != nil {
		extras.EnableMediaPlayback = *p.EnableMediaPlayback
	}
	if p.EnableAudioPlaybackTranscoding != nil {
		extras.EnableAudioPlaybackTranscoding = *p.EnableAudioPlaybackTranscoding
	}
	if p.EnableVideoPlaybackTranscoding != nil {
		extras.EnableVideoPlaybackTranscoding = *p.EnableVideoPlaybackTranscoding
	}
	if p.EnablePlaybackRemuxing != nil {
		extras.EnablePlaybackRemuxing = *p.EnablePlaybackRemuxing
	}
	if p.ForceRemoteSourceTranscoding != nil {
		extras.ForceRemoteSourceTranscoding = *p.ForceRemoteSourceTranscoding
	}
	if p.EnableContentDeletion != nil {
		extras.EnableContentDeletion = *p.EnableContentDeletion
	}
	if p.EnableContentDeletionFromFolders != nil {
		extras.EnableContentDeletionFromFolders = append([]string{}, (*p.EnableContentDeletionFromFolders)...)
	}
	if p.EnableContentDownloading != nil {
		extras.EnableContentDownloading = *p.EnableContentDownloading
	}
	if p.EnableSyncTranscoding != nil {
		extras.EnableSyncTranscoding = *p.EnableSyncTranscoding
	}
	if p.EnableMediaConversion != nil {
		extras.EnableMediaConversion = *p.EnableMediaConversion
	}
	if p.EnabledDevices != nil {
		extras.EnabledDevices = append([]string{}, (*p.EnabledDevices)...)
	}
	if p.EnableAllDevices != nil {
		extras.EnableAllDevices = *p.EnableAllDevices
	}
	if p.EnabledChannels != nil {
		extras.EnabledChannels = append([]string{}, (*p.EnabledChannels)...)
	}
	if p.EnableAllChannels != nil {
		extras.EnableAllChannels = *p.EnableAllChannels
	}
	if p.InvalidLoginAttemptCount != nil {
		extras.InvalidLoginAttemptCount = *p.InvalidLoginAttemptCount
	}
	if p.LoginAttemptsBeforeLockout != nil {
		extras.LoginAttemptsBeforeLockout = *p.LoginAttemptsBeforeLockout
	}
	if p.MaxActiveSessions != nil {
		extras.MaxActiveSessions = *p.MaxActiveSessions
	}
	if p.EnablePublicSharing != nil {
		extras.EnablePublicSharing = *p.EnablePublicSharing
	}
	if p.BlockedMediaFolders != nil {
		extras.BlockedMediaFolders = append([]string{}, (*p.BlockedMediaFolders)...)
	}
	if p.BlockedChannels != nil {
		extras.BlockedChannels = append([]string{}, (*p.BlockedChannels)...)
	}
	if p.RemoteClientBitrateLimit != nil {
		extras.RemoteClientBitrateLimit = *p.RemoteClientBitrateLimit
	}
	if p.AuthenticationProviderId != nil && strings.TrimSpace(*p.AuthenticationProviderId) != "" {
		extras.AuthenticationProviderId = *p.AuthenticationProviderId
	}
	if p.PasswordResetProviderId != nil && strings.TrimSpace(*p.PasswordResetProviderId) != "" {
		extras.PasswordResetProviderId = *p.PasswordResetProviderId
	}
	if p.SyncPlayAccess != nil {
		extras.SyncPlayAccess = *p.SyncPlayAccess
	}
	return vals
}
