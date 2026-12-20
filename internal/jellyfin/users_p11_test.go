package jellyfin

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

func p11DecodeUser(t *testing.T, recBody []byte) UserDto {
	t.Helper()
	var dto UserDto
	if err := json.Unmarshal(recBody, &dto); err != nil {
		t.Fatalf("decode UserDto: %v (body=%s)", err, recBody)
	}
	return dto
}

func p11JSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return string(raw)
}

func fullConfigBody() map[string]any {
	return map[string]any{
		"AudioLanguagePreference":    "jpn",
		"PlayDefaultAudioTrack":      false,
		"SubtitleLanguagePreference": "spa",
		"DisplayMissingEpisodes":     true,
		"GroupedFolders":             []string{"00000000000000000000000000000001"},
		"SubtitleMode":               "Always",
		"DisplayCollectionsView":     true,
		"EnableLocalPassword":        true,
		"OrderedViews":               []string{"00000000000000000000000000000002"},
		"LatestItemsExcludes":        []string{"00000000000000000000000000000003"},
		"MyMediaExcludes":            []string{"00000000000000000000000000000004"},
		"HidePlayedInLatest":         true,
		"RememberAudioSelections":    false,
		"RememberSubtitleSelections": false,
		"EnableNextEpisodeAutoPlay":  false,
		"CastReceiverId":             "F007D354",
	}
}

func fullPolicyBody() map[string]any {
	return map[string]any{
		"IsAdministrator":                  false,
		"IsHidden":                         true,
		"EnableCollectionManagement":       true,
		"EnableSubtitleManagement":         true,
		"EnableLyricManagement":            true,
		"IsDisabled":                       false,
		"MaxParentalRating":                7,
		"BlockedTags":                      []string{"blocked-tag"},
		"AllowedTags":                      []string{"allowed-tag"},
		"EnableUserPreferenceAccess":       true,
		"AccessSchedules":                  []map[string]any{{"DayOfWeek": "Everyday", "StartHour": 8, "EndHour": 20}},
		"BlockUnratedItems":                []string{"Movie"},
		"EnableRemoteControlOfOtherUsers":  true,
		"EnableSharedDeviceControl":        false,
		"EnableRemoteAccess":               true,
		"EnableLiveTvManagement":           false,
		"EnableLiveTvAccess":               false,
		"EnableMediaPlayback":              true,
		"EnableAudioPlaybackTranscoding":   false,
		"EnableVideoPlaybackTranscoding":   false,
		"EnablePlaybackRemuxing":           false,
		"ForceRemoteSourceTranscoding":     true,
		"EnableContentDeletion":            true,
		"EnableContentDeletionFromFolders": []string{"folder-delete"},
		"EnableContentDownloading":         false,
		"EnableSyncTranscoding":            false,
		"EnableMediaConversion":            false,
		"EnabledDevices":                   []string{"device-allowed"},
		"EnableAllDevices":                 false,
		"EnabledChannels":                  []string{"channel-allowed"},
		"EnableAllChannels":                false,
		"EnabledFolders":                   []string{"folder-allowed"},
		"EnableAllFolders":                 false,
		"InvalidLoginAttemptCount":         2,
		"LoginAttemptsBeforeLockout":       5,
		"MaxActiveSessions":                3,
		"EnablePublicSharing":              false,
		"BlockedMediaFolders":              []string{"blocked-folder"},
		"BlockedChannels":                  []string{"blocked-channel"},
		"RemoteClientBitrateLimit":         1234,
		"AuthenticationProviderId":         "Jellyfin.Server.Implementations.Users.DefaultAuthenticationProvider",
		"PasswordResetProviderId":          "Jellyfin.Server.Implementations.Users.DefaultPasswordResetProvider",
		"SyncPlayAccess":                   "JoinGroups",
	}
}

func TestP11UserCreation(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	rec := e.request(http.MethodPost, "/Users/New", e.adminTok, `{"Name":"nopass"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("create passwordless user = %d body=%q", rec.Code, rec.Body.String())
	}
	dto := p11DecodeUser(t, rec.Body.Bytes())
	if dto.Name != "nopass" || dto.HasPassword || dto.HasConfiguredPassword {
		t.Fatalf("passwordless UserDto = %+v", dto)
	}
	if !dto.Policy.IsHidden || !dto.Configuration.PlayDefaultAudioTrack || dto.Configuration.CastReceiverId != "F007D354" {
		t.Fatalf("new-user defaults = %+v / %+v", dto.Policy, dto.Configuration)
	}
	rec = e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"nopass","Pw":""}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("passwordless login = %d body=%q", rec.Code, rec.Body.String())
	}

	rec = e.request(http.MethodPost, "/Users/New", e.adminTok, `{"Name":"emptypw","Password":""}`, "")
	if rec.Code != http.StatusOK || p11DecodeUser(t, rec.Body.Bytes()).HasPassword {
		t.Fatalf("empty password create = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Users/New", e.adminTok, `{"Name":"shortpw","Password":"ab"}`, "")
	if rec.Code != http.StatusOK || !p11DecodeUser(t, rec.Body.Bytes()).HasPassword {
		t.Fatalf("short password create = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"shortpw","Pw":"ab"}`, ""); rec.Code != http.StatusOK {
		t.Fatalf("short password login = %d", rec.Code)
	}
	rec = e.request(http.MethodPost, "/Users/New", e.adminTok, `{"Name":"  ","Password":"secret789"}`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("blank name = %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if rec := e.request(http.MethodPost, "/Users/New", e.viewerTo, `{"Name":"sneaky"}`, ""); rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("non-admin create = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestP11UserConfiguration(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	rec := e.request(http.MethodPost, "/Users/Configuration?userId="+e.viewer.ID, e.adminTok, p11JSON(t, fullConfigBody()), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin update config = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Users/"+e.viewer.ID, e.adminTok, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get user = %d", rec.Code)
	}
	got := p11DecodeUser(t, rec.Body.Bytes()).Configuration
	if got.AudioLanguagePreference != "jpn" || got.PlayDefaultAudioTrack || got.SubtitleLanguagePreference != "spa" ||
		!got.DisplayMissingEpisodes || len(got.GroupedFolders) != 1 || got.SubtitleMode != "Always" ||
		!got.DisplayCollectionsView || !got.EnableLocalPassword || len(got.OrderedViews) != 1 ||
		len(got.LatestItemsExcludes) != 1 || len(got.MyMediaExcludes) != 1 || !got.HidePlayedInLatest ||
		got.RememberAudioSelections || got.RememberSubtitleSelections || got.EnableNextEpisodeAutoPlay ||
		got.CastReceiverId != "F007D354" {
		t.Fatalf("configuration roundtrip = %+v", got)
	}

	rec = e.request(http.MethodPost, "/Users/Configuration", e.viewerTo, `{"SubtitleMode":"OnlyForced"}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("self partial config = %d body=%q", rec.Code, rec.Body.String())
	}
	var partial UserDto
	rec = e.request(http.MethodGet, "/Users/Me", e.viewerTo, "", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &partial); err != nil {
		t.Fatalf("decode Me: %v", err)
	}
	if partial.Configuration.SubtitleMode != "OnlyForced" || partial.Configuration.AudioLanguagePreference != "jpn" || len(partial.Configuration.OrderedViews) != 1 {
		t.Fatalf("partial config lost fields: %+v", partial.Configuration)
	}

	rec = e.request(http.MethodPost, "/Users/Configuration?userId="+e.admin.ID, e.viewerTo, `{"SubtitleMode":"Smart"}`, "")
	if rec.Code != http.StatusForbidden || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" ||
		strings.TrimSpace(rec.Body.String()) != `"User configuration update not allowed"` {
		t.Fatalf("cross-user config = %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Configuration", e.viewerTo, `{"SubtitleMode":"Smart"}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("legacy config route = %d", rec.Code)
	}
	rec = e.request(http.MethodPost, "/Users/Configuration", e.viewerTo, `{"SubtitleMode":"Never"}`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("invalid subtitle mode = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = e.request(http.MethodPost, "/Users/Configuration?userId=ffffffffffffffffffffffffffffffff", e.adminTok, `{}`, "")
	if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
		t.Fatalf("unknown config user = %d body=%q", rec.Code, rec.Body.String())
	}

	rec = e.request(http.MethodPost, "/Users/Configuration", e.adminTok, `{"CastReceiverId":"ABCD"}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("invalid cast id update = %d", rec.Code)
	}
	rec = e.request(http.MethodGet, "/Users/Me", e.adminTok, "", "")
	if p11DecodeUser(t, rec.Body.Bytes()).Configuration.CastReceiverId != "F007D354" {
		t.Fatal("invalid CastReceiverId was not ignored")
	}
	rec = e.request(http.MethodPost, "/Users/Configuration", e.adminTok, `{"CastReceiverId":"6F511C87"}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid cast id update = %d", rec.Code)
	}
	rec = e.request(http.MethodGet, "/Users/Me", e.adminTok, "", "")
	if p11DecodeUser(t, rec.Body.Bytes()).Configuration.CastReceiverId != "6F511C87" {
		t.Fatal("valid CastReceiverId did not persist")
	}

	// Disabling preference access blocks non-admin self updates but not admins.
	if rec := e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, `{"EnableUserPreferenceAccess":false}`, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("disable preference access = %d", rec.Code)
	}
	rec = e.request(http.MethodPost, "/Users/Configuration", e.viewerTo, `{"SubtitleMode":"Smart"}`, "")
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != `"User configuration update not allowed"` {
		t.Fatalf("preference-blocked self config = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := e.request(http.MethodPost, "/Users/Configuration?userId="+e.viewer.ID, e.adminTok, `{"SubtitleMode":"Smart"}`, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("admin config with preference disabled = %d", rec.Code)
	}
}

func TestP11LegacyUpdateUser(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	body := map[string]any{"Name": "viewer-renamed", "Configuration": map[string]any{"SubtitleMode": "Always", "AudioLanguagePreference": "spa"}}
	rec := e.request(http.MethodPost, "/Users?userId="+e.viewer.ID, e.adminTok, p11JSON(t, body), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /Users admin = %d body=%q", rec.Code, rec.Body.String())
	}
	u, err := e.st.GetUserByID(e.viewer.ID)
	if err != nil || u.Username != "viewer-renamed" || u.SubtitleMode != "Always" || u.AudioLang != "spa" {
		t.Fatalf("updated store user = %+v err=%v", u, err)
	}
	selfBody := `{"Name":"viewer-self","Configuration":{"SubtitleMode":"Smart"}}`
	rec = e.request(http.MethodPost, "/Users", e.viewerTo, selfBody, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /Users self = %d body=%q", rec.Code, rec.Body.String())
	}
	u, _ = e.st.GetUserByID(e.viewer.ID)
	if u.Username != "viewer-self" || u.SubtitleMode != "Smart" || u.AudioLang != "spa" {
		t.Fatalf("self update = %+v", u)
	}
	rec = e.request(http.MethodPost, "/Users?userId="+e.admin.ID, e.viewerTo, `{"Name":"hijack"}`, "")
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != `"User update not allowed."` {
		t.Fatalf("non-admin legacy update = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Users?userId=ffffffffffffffffffffffffffffffff", e.adminTok, `{"Name":"x"}`, "")
	if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
		t.Fatalf("unknown legacy target = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Users", e.adminTok, `{"Name":"bad\tname"}`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("invalid rename = %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Users", e.adminTok, `nope`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("malformed POST /Users = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestP11UserPolicyFull(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	rec := e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, p11JSON(t, fullPolicyBody()), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("full policy update = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Users/"+e.viewer.ID, e.adminTok, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get user = %d", rec.Code)
	}
	pol := p11DecodeUser(t, rec.Body.Bytes()).Policy
	if pol.IsAdministrator || !pol.IsHidden || !pol.EnableCollectionManagement || !pol.EnableSubtitleManagement ||
		!pol.EnableLyricManagement || pol.IsDisabled || pol.MaxParentalRating == nil || *pol.MaxParentalRating != 7 ||
		len(pol.BlockedTags) != 1 || pol.BlockedTags[0] != "blocked-tag" || len(pol.AllowedTags) != 1 ||
		!pol.EnableUserPreferenceAccess || len(pol.AccessSchedules) != 1 || pol.AccessSchedules[0].DayOfWeek != "Everyday" ||
		pol.AccessSchedules[0].UserId != e.viewer.ID || pol.AccessSchedules[0].Id != 1 ||
		len(pol.BlockUnratedItems) != 1 || !pol.EnableRemoteControlOfOtherUsers || pol.EnableSharedDeviceControl ||
		!pol.EnableRemoteAccess || pol.EnableLiveTvManagement || pol.EnableLiveTvAccess || !pol.EnableMediaPlayback ||
		pol.EnableAudioPlaybackTranscoding || pol.EnableVideoPlaybackTranscoding || pol.EnablePlaybackRemuxing ||
		!pol.ForceRemoteSourceTranscoding || !pol.EnableContentDeletion || len(pol.EnableContentDeletionFromFolders) != 1 ||
		pol.EnableContentDownloading || pol.EnableSyncTranscoding || pol.EnableMediaConversion ||
		len(pol.EnabledDevices) != 1 || pol.EnableAllDevices || len(pol.EnabledChannels) != 1 || pol.EnableAllChannels ||
		len(pol.EnabledFolders) != 1 || pol.EnableAllFolders || pol.InvalidLoginAttemptCount != 2 ||
		pol.LoginAttemptsBeforeLockout != 5 || pol.MaxActiveSessions != 3 || pol.EnablePublicSharing ||
		len(pol.BlockedMediaFolders) != 1 || len(pol.BlockedChannels) != 1 || pol.RemoteClientBitrateLimit != 1234 ||
		pol.SyncPlayAccess != "JoinGroups" {
		t.Fatalf("full policy roundtrip = %+v", pol)
	}

	// Last-administrator/self-disable protections use Jellyfin's JSON-string 403.
	demote := fullPolicyBody()
	demote["IsAdministrator"] = false
	rec = e.request(http.MethodPost, "/Users/"+e.admin.ID+"/Policy", e.adminTok, p11JSON(t, demote), "")
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != `"There must be at least one user in the system with administrative access."` {
		t.Fatalf("last admin demotion = %d body=%q", rec.Code, rec.Body.String())
	}
	disableAdmin := fullPolicyBody()
	disableAdmin["IsAdministrator"] = true
	disableAdmin["IsDisabled"] = true
	rec = e.request(http.MethodPost, "/Users/"+e.admin.ID+"/Policy", e.adminTok, p11JSON(t, disableAdmin), "")
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != `"Administrators cannot be disabled."` {
		t.Fatalf("disable admin = %d body=%q", rec.Code, rec.Body.String())
	}

	disableViewer := fullPolicyBody()
	disableViewer["IsDisabled"] = true
	rec = e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, p11JSON(t, disableViewer), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("disable viewer = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := e.request(http.MethodGet, "/Users/Me", e.viewerTo, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled viewer session = %d, want 401", rec.Code)
	}
	assertProductionError(t, e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":"viewer-pass"}`, ""), http.StatusForbidden)

	reenable := fullPolicyBody()
	reenable["IsDisabled"] = false
	reenable["AccessSchedules"] = []any{}
	reenable["EnableRemoteAccess"] = true
	rec = e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, p11JSON(t, reenable), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("re-enable viewer = %d body=%q", rec.Code, rec.Body.String())
	}
	reenableLogin := e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":"viewer-pass"}`, "")
	if reenableLogin.Code != http.StatusOK {
		t.Fatalf("re-enabled viewer login = %d", reenableLogin.Code)
	}
	var reenabledAuth AuthenticationResult
	if err := json.Unmarshal(reenableLogin.Body.Bytes(), &reenabledAuth); err != nil || reenabledAuth.AccessToken == "" {
		t.Fatalf("decode re-enabled viewer login: %v", err)
	}

	rec = e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", reenabledAuth.AccessToken, `{"IsAdministrator":true}`, "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("non-admin policy update = %d body=%q", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{
		`{"AccessSchedules":[{"DayOfWeek":"Funday","StartHour":8,"EndHour":20}]}`,
		`{"AccessSchedules":[{"DayOfWeek":"Everyday","StartHour":8,"EndHour":25}]}`,
		`{"SyncPlayAccess":"Bogus"}`,
		`{"BlockUnratedItems":["Bogus"]}`,
	} {
		rec = e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, bad, "")
		if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
			t.Fatalf("invalid policy %s = %d ct=%q", bad, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	rec = e.request(http.MethodPost, "/Users/ffffffffffffffffffffffffffffffff/Policy", e.adminTok, `{}`, "")
	if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
		t.Fatalf("unknown policy user = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestP11PasswordManagement(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	secondSession, err := e.st.CreateSession(e.viewer.ID, "Second", "Box", "viewer-device-2", "1.0", false, "")
	if err != nil {
		t.Fatalf("second viewer session: %v", err)
	}
	rec := e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Password", e.viewerTo, `{"CurrentPw":"wrong","NewPw":"newpass"}`, "")
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != `"Invalid user or password entered."` {
		t.Fatalf("wrong current password = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Users/Password?userId="+e.admin.ID, e.viewerTo, `{"CurrentPw":"x","NewPw":"hijack"}`, "")
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != `"User is not allowed to update the password."` {
		t.Fatalf("cross-user password = %d body=%q", rec.Code, rec.Body.String())
	}
	// CurrentPassword is an ignored legacy field; only CurrentPw authenticates.
	rec = e.request(http.MethodPost, "/Users/Password", e.viewerTo, `{"CurrentPassword":"viewer-pass","NewPw":"abc"}`, "")
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != `"Invalid user or password entered."` {
		t.Fatalf("ignored CurrentPassword = %d body=%q", rec.Code, rec.Body.String())
	}
	// Short new passwords are accepted; other sessions are revoked.
	rec = e.request(http.MethodPost, "/Users/Password", e.viewerTo, `{"CurrentPw":"viewer-pass","NewPw":"abc"}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("self password rotate = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := e.request(http.MethodGet, "/Users/Me", e.viewerTo, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("current session was revoked: %d", rec.Code)
	}
	if rec := e.request(http.MethodGet, "/Users/Me", secondSession.Token, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("other session survived password change: %d", rec.Code)
	}
	if rec := e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":"abc"}`, ""); rec.Code != http.StatusOK {
		t.Fatalf("short rotated password login = %d", rec.Code)
	}
	assertProductionError(t, e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":"viewer-pass"}`, ""), http.StatusUnauthorized)

	rec = e.request(http.MethodPost, "/Users/Password?userId="+e.viewer.ID, e.adminTok, `{"NewPw":"adminreset1"}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin password reset = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := e.request(http.MethodGet, "/Users/Me", e.viewerTo, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("viewer session survived admin reset: %d", rec.Code)
	}
	if rec := e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":"adminreset1"}`, ""); rec.Code != http.StatusOK {
		t.Fatalf("login after admin reset = %d", rec.Code)
	}
	// ResetPassword clears a non-admin password to passwordless.
	rec = e.request(http.MethodPost, "/Users/Password?userId="+e.viewer.ID, e.adminTok, `{"ResetPassword":true}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("reset flag = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":""}`, ""); rec.Code != http.StatusOK {
		t.Fatalf("empty password after reset = %d", rec.Code)
	}
	// Admins cannot have empty passwords.
	rec = e.request(http.MethodPost, "/Users/Password", e.adminTok, `{"NewPw":""}`, "")
	assertProductionError(t, rec, http.StatusBadRequest)
	rec = e.request(http.MethodPost, "/Users/Password?userId="+e.admin.ID, e.adminTok, `{"ResetPassword":true}`, "")
	assertProductionError(t, rec, http.StatusBadRequest)
	rec = e.request(http.MethodPost, "/Users/Password?userId=ffffffffffffffffffffffffffffffff", e.adminTok, `{"NewPw":"x"}`, "")
	if rec.Code != http.StatusNotFound || rec.Body.Len() != 0 {
		t.Fatalf("unknown password user = %d body=%q", rec.Code, rec.Body.String())
	}
	// EnableUserPreferenceAccess=false blocks a non-admin self password update.
	if rec := e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, `{"EnableUserPreferenceAccess":false}`, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("disable preference access = %d", rec.Code)
	}
	viewerLogin := e.request(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"viewer","Pw":""}`, "")
	var viewerAuth AuthenticationResult
	if err := json.Unmarshal(viewerLogin.Body.Bytes(), &viewerAuth); err != nil || viewerAuth.AccessToken == "" {
		t.Fatalf("decode viewer login: %v", err)
	}
	rec = e.request(http.MethodPost, "/Users/Password", viewerAuth.AccessToken, `{"CurrentPw":"","NewPw":"x"}`, "")
	if rec.Code != http.StatusForbidden || strings.TrimSpace(rec.Body.String()) != `"User is not allowed to update the password."` {
		t.Fatalf("preference-blocked password update = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestP11ForgotPasswordFlow(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	rec := e.request(http.MethodPost, "/Users/ForgotPassword", "", `{"EnteredUsername":"ghost"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("forgot unknown = %d body=%q", rec.Code, rec.Body.String())
	}
	var forgotten map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &forgotten); err != nil {
		t.Fatalf("decode forgot response: %v", err)
	}
	if forgotten["Action"] != "InNetworkRequired" || forgotten["PinFile"] != "" {
		t.Fatalf("unknown forgot response = %v", forgotten)
	}
	if _, present := forgotten["PinExpirationDate"]; present {
		t.Fatalf("InNetworkRequired should omit PinExpirationDate: %v", forgotten)
	}

	rec = e.request(http.MethodPost, "/Users/ForgotPassword", "", `{"EnteredUsername":"viewer"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("forgot local = %d body=%q", rec.Code, rec.Body.String())
	}
	var result ForgotPasswordResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode ForgotPasswordResult: %v", err)
	}
	if result.Action != "PinCode" || result.PinFile == "" || result.PinExpirationDate == nil {
		t.Fatalf("local forgot result = %+v", result)
	}
	if !strings.HasPrefix(result.PinFile, e.h.cfg.DataDir+string(os.PathSeparator)) {
		t.Fatalf("PinFile %q is outside DataDir %q", result.PinFile, e.h.cfg.DataDir)
	}
	raw, err := os.ReadFile(result.PinFile)
	if err != nil {
		t.Fatalf("read reset file: %v", err)
	}
	var reset store.PasswordResetFile
	if err := json.Unmarshal(raw, &reset); err != nil {
		t.Fatalf("decode reset file: %v", err)
	}
	pinRE := regexp.MustCompile(`^[0-9A-F]{2}(?:-[0-9A-F]{2}){3}$`)
	if !pinRE.MatchString(reset.Pin) || reset.UserName != "viewer" {
		t.Fatalf("reset file = %+v", reset)
	}
	info, err := os.Stat(result.PinFile)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("reset file permissions = %v err=%v", info.Mode().Perm(), err)
	}

	// Remote requests always receive InNetworkRequired.
	rec = e.request(http.MethodPost, "/Users/ForgotPassword", "", `{"EnteredUsername":"viewer"}`, "203.0.113.5:5555")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"InNetworkRequired"`) {
		t.Fatalf("remote forgot = %d body=%q", rec.Code, rec.Body.String())
	}

	assertProductionError(t, e.request(http.MethodPost, "/Users/ForgotPassword/Pin", "", `{"Pin":"00-00-00-00"}`, ""), http.StatusNotFound)
	rec = e.request(http.MethodPost, "/Users/ForgotPassword", "", `{}`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("forgot missing username = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = e.request(http.MethodPost, "/Users/ForgotPassword/Pin", "", `{}`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("pin missing = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}

	// Hyphens are ignored for matching; the submitted PIN becomes the password.
	noHyphenPin := strings.ReplaceAll(reset.Pin, "-", "")
	rec = e.request(http.MethodPost, "/Users/ForgotPassword/Pin", "", p11JSON(t, map[string]string{"Pin": noHyphenPin}), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("redeem pin = %d body=%q", rec.Code, rec.Body.String())
	}
	var redeemed PinRedeemResult
	if err := json.Unmarshal(rec.Body.Bytes(), &redeemed); err != nil || !redeemed.Success || len(redeemed.UsersReset) != 1 || redeemed.UsersReset[0] != "viewer" {
		t.Fatalf("redeem result = %+v err=%v", redeemed, err)
	}
	if _, err := os.Stat(result.PinFile); !os.IsNotExist(err) {
		t.Fatalf("reset file survived redemption: %v", err)
	}
	if rec := e.request(http.MethodPost, "/Users/AuthenticateByName", "", p11JSON(t, map[string]string{"Username": "viewer", "Pw": noHyphenPin}), ""); rec.Code != http.StatusOK {
		t.Fatalf("login with redeemed pin password = %d", rec.Code)
	}

	// Expired reset files are deleted and cannot be redeemed.
	rec = e.request(http.MethodPost, "/Users/ForgotPassword", "", `{"EnteredUsername":"viewer"}`, "")
	var expiredResult ForgotPasswordResult
	_ = json.Unmarshal(rec.Body.Bytes(), &expiredResult)
	raw, _ = os.ReadFile(expiredResult.PinFile)
	var expiredReset store.PasswordResetFile
	_ = json.Unmarshal(raw, &expiredReset)
	expiredReset.ExpirationDate = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	raw, _ = json.Marshal(expiredReset)
	if err := os.WriteFile(expiredResult.PinFile, raw, 0o600); err != nil {
		t.Fatalf("rewrite expired file: %v", err)
	}
	rec = e.request(http.MethodPost, "/Users/ForgotPassword/Pin", "", p11JSON(t, map[string]string{"Pin": expiredReset.Pin}), "")
	assertProductionError(t, rec, http.StatusNotFound)
	if _, err := os.Stat(expiredResult.PinFile); !os.IsNotExist(err) {
		t.Fatalf("expired reset file was not deleted: %v", err)
	}
	// No files left behind in DataDir.
	matches, _ := filepath.Glob(filepath.Join(e.h.cfg.DataDir, "passwordreset*.json"))
	if len(matches) != 0 {
		t.Fatalf("leftover reset files: %v", matches)
	}
}
