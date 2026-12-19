package store

import (
	"errors"
	"testing"
)

func openUserStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestPasswordlessUsersAndDefaults(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("nopass", "", false, "auto")
	if err != nil {
		t.Fatalf("create passwordless user: %v", err)
	}
	if u.PasswordHash != "" {
		t.Fatalf("passwordless user hash = %q", u.PasswordHash)
	}
	if !u.IsHidden || u.IsDisabled || !u.EnableRemoteAccess || !u.HidePlayedInLatest {
		t.Fatalf("default policy flags = %+v", u)
	}
	if u.Config.CastReceiverId != "F007D354" || !u.Config.PlayDefaultAudioTrack || !u.Config.RememberAudioSelections {
		t.Fatalf("default config extras = %+v", u.Config)
	}
	pol := u.Policy
	if pol.SyncPlayAccess != "CreateAndJoinGroups" || pol.LoginAttemptsBeforeLockout != -1 || !pol.EnableMediaPlayback ||
		pol.EnableVideoPlaybackTranscoding != true || pol.AuthenticationProviderId == "" || pol.PasswordResetProviderId == "" {
		t.Fatalf("default policy extras = %+v", pol)
	}
	if _, err := st.AuthenticateUser("nopass", ""); err != nil {
		t.Fatalf("passwordless auth: %v", err)
	}
	if _, err := st.AuthenticateUser("nopass", "wrong"); err != ErrAuthFailed {
		t.Fatalf("passwordless user accepted non-empty password: %v", err)
	}
	if err := st.UpdateUserPassword(u.ID, "ab"); err != nil {
		t.Fatalf("set short password: %v", err)
	}
	if ok, err := st.VerifyUserPassword(u.ID, "ab"); err != nil || !ok {
		t.Fatalf("verify short password = %v err=%v", ok, err)
	}
	if ok, err := st.VerifyUserPassword(u.ID, "abc"); err != nil || ok {
		t.Fatalf("verify wrong password = %v err=%v", ok, err)
	}
	// Empty passwords clear the credential and allow passwordless login again.
	if err := st.UpdateUserPassword(u.ID, ""); err != nil {
		t.Fatalf("clear password: %v", err)
	}
	if ok, err := st.VerifyUserPassword(u.ID, ""); err != nil || !ok {
		t.Fatalf("verify cleared password = %v err=%v", ok, err)
	}
	if _, err := st.AuthenticateUser("nopass", "ab"); err != ErrAuthFailed {
		t.Fatalf("cleared password accepted old credential: %v", err)
	}
}

func TestUpdateUserConfigurationAndPolicyValues(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("alice", "pw", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	cfg := UserConfigurationValues{
		AudioLanguagePreference:    "jpn",
		SubtitleLanguagePreference: "spa",
		SubtitleMode:               "Always",
		OrderedViews:               []string{"00000000000000000000000000000001"},
		MyMediaExcludes:            []string{"00000000000000000000000000000002"},
		HidePlayedInLatest:         true,
		Extras: UserConfigExtras{
			PlayDefaultAudioTrack:      true,
			DisplayMissingEpisodes:     true,
			GroupedFolders:             []string{"00000000000000000000000000000003"},
			DisplayCollectionsView:     true,
			EnableLocalPassword:        true,
			LatestItemsExcludes:        []string{"00000000000000000000000000000004"},
			RememberAudioSelections:    true,
			RememberSubtitleSelections: true,
			EnableNextEpisodeAutoPlay:  false,
			CastReceiverId:             "6F511C87",
		},
	}
	if err := st.UpdateUserConfigurationValues(u.ID, cfg); err != nil {
		t.Fatalf("update config: %v", err)
	}
	got, err := st.GetUserByID(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioLang != "jpn" || got.SubtitleLang != "spa" || got.SubtitleMode != "Always" || !got.HidePlayedInLatest ||
		len(got.OrderedViews) != 1 || len(got.MyMediaExcludes) != 1 || got.Config.CastReceiverId != "6F511C87" ||
		!got.Config.DisplayMissingEpisodes || !got.Config.DisplayCollectionsView || !got.Config.EnableLocalPassword ||
		len(got.Config.GroupedFolders) != 1 || len(got.Config.LatestItemsExcludes) != 1 || got.Config.EnableNextEpisodeAutoPlay {
		t.Fatalf("configuration roundtrip = %+v extras=%+v", got, got.Config)
	}

	extras := DefaultUserPolicyExtras()
	extras.EnableCollectionManagement = true
	extras.EnableSubtitleManagement = true
	extras.EnableLyricManagement = true
	extras.BlockedTags = []string{"blocked"}
	extras.AllowedTags = []string{"allowed"}
	extras.EnableUserPreferenceAccess = false
	extras.BlockUnratedItems = []string{"Movie"}
	extras.EnableRemoteControlOfOtherUsers = true
	extras.EnableSharedDeviceControl = false
	extras.EnableLiveTvManagement = false
	extras.EnableLiveTvAccess = false
	extras.EnableMediaPlayback = false
	extras.EnableAudioPlaybackTranscoding = false
	extras.EnableVideoPlaybackTranscoding = false
	extras.EnablePlaybackRemuxing = false
	extras.ForceRemoteSourceTranscoding = true
	extras.EnableContentDeletion = true
	extras.EnableContentDeletionFromFolders = []string{"folder-delete"}
	extras.EnableContentDownloading = false
	extras.EnableSyncTranscoding = false
	extras.EnableMediaConversion = false
	extras.EnabledDevices = []string{"device-allowed"}
	extras.EnableAllDevices = false
	extras.EnabledChannels = []string{"channel-allowed"}
	extras.EnableAllChannels = false
	extras.InvalidLoginAttemptCount = 2
	extras.LoginAttemptsBeforeLockout = 0
	extras.MaxActiveSessions = 3
	extras.EnablePublicSharing = false
	extras.BlockedMediaFolders = []string{"blocked-folder"}
	extras.BlockedChannels = []string{"blocked-channel"}
	extras.RemoteClientBitrateLimit = 1234
	extras.AuthenticationProviderId = "provider-auth"
	extras.PasswordResetProviderId = "provider-reset"
	extras.SyncPlayAccess = "JoinGroups"
	pol := UserPolicyValues{
		IsAdministrator:    false,
		IsHidden:           false,
		IsDisabled:         false,
		EnableRemoteAccess: false,
		EnabledLibraries:   []string{"folder-allowed"},
		MaxParentalRating:  7,
		AccessSchedules:    []AccessSchedule{{DayOfWeek: "Everyday", StartHour: 8, EndHour: 20}},
		Extras:             extras,
	}
	if err := st.UpdateUserPolicyValues(u.ID, pol); err != nil {
		t.Fatalf("update policy: %v", err)
	}
	got, err = st.GetUserByID(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.IsAdmin || got.IsHidden || got.IsDisabled || got.EnableRemoteAccess || got.MaxParentalRating != 7 ||
		len(got.EnabledLibraries) != 1 || len(got.AccessSchedules) != 1 || got.AccessSchedules[0].DayOfWeek != "Everyday" {
		t.Fatalf("policy columns = %+v", got)
	}
	// 0 is normalized to Jellyfin's default lockout threshold of 3.
	if got.Policy.LoginAttemptsBeforeLockout != 3 || got.Policy.InvalidLoginAttemptCount != 2 || got.Policy.MaxActiveSessions != 3 ||
		got.Policy.EnableCollectionManagement != true || got.Policy.EnableMediaPlayback || got.Policy.EnableVideoPlaybackTranscoding ||
		got.Policy.ForceRemoteSourceTranscoding != true || got.Policy.SyncPlayAccess != "JoinGroups" ||
		got.Policy.BlockedTags[0] != "blocked" || got.Policy.AllowedTags[0] != "allowed" ||
		got.Policy.BlockedMediaFolders[0] != "blocked-folder" || got.Policy.RemoteClientBitrateLimit != 1234 ||
		got.Policy.AuthenticationProviderId != "provider-auth" || got.Policy.PasswordResetProviderId != "provider-reset" {
		t.Fatalf("policy extras roundtrip = %+v", got.Policy)
	}
	bad := pol
	bad.AccessSchedules = []AccessSchedule{{DayOfWeek: "Funday", StartHour: 8, EndHour: 20}}
	if err := st.UpdateUserPolicyValues(u.ID, bad); err == nil {
		t.Fatal("invalid access schedule was accepted")
	}
}

func TestRevokeUserSessionsPreservesCurrentAndAPIKeys(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("bob", "pw", true, "auto")
	if err != nil {
		t.Fatal(err)
	}
	first, err := st.CreateSession(u.ID, "A", "A", "d1", "1", false, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.CreateSession(u.ID, "B", "B", "d2", "1", false, "")
	if err != nil {
		t.Fatal(err)
	}
	key, err := st.CreateSession(u.ID, "Key", "Script", "", "1", true, "cron")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeUserSessions(u.ID, first.Token); err != nil {
		t.Fatalf("revoke keeping current: %v", err)
	}
	if _, _, err := st.LookupSession(first.Token); err != nil {
		t.Fatalf("current session revoked: %v", err)
	}
	if _, _, err := st.LookupSession(second.Token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other session survived: %v", err)
	}
	if _, _, err := st.LookupSession(key.Token); err != nil {
		t.Fatalf("api key revoked: %v", err)
	}
	if err := st.RevokeUserSessions(u.ID, ""); err != nil {
		t.Fatalf("revoke all: %v", err)
	}
	if _, _, err := st.LookupSession(first.Token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session survived revoke-all: %v", err)
	}
	if _, _, err := st.LookupSession(key.Token); err != nil {
		t.Fatalf("api key revoked by revoke-all: %v", err)
	}
}

func TestRenameUserValidationAndUniqueness(t *testing.T) {
	st := openUserStore(t)
	a, err := st.CreateUser("alice", "pw", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser("bob", "pw", false, "auto"); err != nil {
		t.Fatal(err)
	}
	if err := st.RenameUser(a.ID, "alice-renamed"); err != nil {
		t.Fatalf("valid rename: %v", err)
	}
	if got, err := st.GetUserByID(a.ID); err != nil || got.Username != "alice-renamed" {
		t.Fatalf("renamed user = %+v err=%v", got, err)
	}
	if err := st.RenameUser(a.ID, "bad\tname"); err == nil {
		t.Fatal("control character accepted in username")
	}
	if err := st.RenameUser(a.ID, "bob"); err == nil {
		t.Fatal("duplicate username rename accepted")
	}
	if err := st.RenameUser("ffffffffffffffffffffffffffffffff", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing user rename = %v", err)
	}
}
