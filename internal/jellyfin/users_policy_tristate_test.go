package jellyfin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

// trusteeEnv seeds two libraries with one item each on top of the shared
// authzEnv (admin + viewer + handler + in-memory store) so folder-policy ACL
// can be proven through the real HTTP routes.
type trusteeEnv struct {
	*authzEnv
	libA  string // "Movies" library
	libB  string // "Music" library
	itemA string // movie in libA
	itemB string // song in libB
}

func newTrusteeEnv(t *testing.T) *trusteeEnv {
	t.Helper()
	e := &trusteeEnv{authzEnv: newAuthzEnv(t)}
	e.libA = store.DeterministicID("library:Movies")
	e.libB = store.DeterministicID("library:Music")
	if err := e.st.SyncLibraries([]store.Library{
		{ID: e.libA, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: e.libB, Name: "Music", CollectionType: "music", Prefix: "Music"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	e.itemA = store.DeterministicID("movie:Movies/Film.mkv")
	e.itemB = store.DeterministicID("song:Music/theme.mp3")
	for _, it := range []*store.Item{
		{ID: e.itemA, LibraryID: e.libA, ParentID: e.libA, Kind: "Movie", Name: "Film", RelPath: "Movies/Film.mkv", Container: "mkv", Year: 2024},
		{ID: e.itemB, LibraryID: e.libB, ParentID: e.libB, Kind: "Audio", Name: "Theme", RelPath: "Music/theme.mp3", Container: "mp3"},
	} {
		if err := e.st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Name, err)
		}
	}
	return e
}

// postPolicy sends a raw policy JSON body to the real POST /Users/{id}/Policy route.
func (e *trusteeEnv) postPolicy(t *testing.T, targetID, body string) *httptest.ResponseRecorder {
	t.Helper()
	return e.request(http.MethodPost, "/Users/"+targetID+"/Policy", e.adminTok, body, "")
}

// getPolicyDTO fetches GET /Users/{id} and returns the decoded Policy.
func (e *trusteeEnv) getPolicyDTO(t *testing.T, targetID string) UserPolicy {
	t.Helper()
	rec := e.request(http.MethodGet, "/Users/"+targetID, e.adminTok, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get user = %d body=%q", rec.Code, rec.Body.String())
	}
	return p11DecodeUser(t, rec.Body.Bytes()).Policy
}

// virtualFolderNames returns the library names visible to the viewer via the
// real GET /Library/VirtualFolders route (which filters by CanAccessLibrary).
func (e *trusteeEnv) virtualFolderNames(t *testing.T) []string {
	t.Helper()
	rec := e.request(http.MethodGet, "/Library/VirtualFolders", e.viewerTo, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("virtual folders = %d body=%q", rec.Code, rec.Body.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode virtual folders: %v", err)
	}
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, r["Name"].(string))
	}
	return names
}

// rec12PolicyBody mirrors official probe5 record 12: the full viewer policy with
// EnableAllFolders=false and EnabledFolders=[] (explicit deny-all).
func rec12PolicyBody() string {
	return `{"IsAdministrator":false,"IsHidden":true,"EnableCollectionManagement":false,` +
		`"EnableSubtitleManagement":false,"EnableLyricManagement":false,"IsDisabled":false,` +
		`"BlockedTags":[],"AllowedTags":[],"EnableUserPreferenceAccess":true,"AccessSchedules":[],` +
		`"BlockUnratedItems":[],"EnableRemoteControlOfOtherUsers":false,"EnableSharedDeviceControl":true,` +
		`"EnableRemoteAccess":true,"EnableLiveTvManagement":true,"EnableLiveTvAccess":true,` +
		`"EnableMediaPlayback":true,"EnableAudioPlaybackTranscoding":true,"EnableVideoPlaybackTranscoding":true,` +
		`"EnablePlaybackRemuxing":true,"ForceRemoteSourceTranscoding":false,"EnableContentDeletion":false,` +
		`"EnableContentDeletionFromFolders":[],"EnableContentDownloading":true,"EnableSyncTranscoding":true,` +
		`"EnableMediaConversion":true,"EnabledDevices":[],"EnableAllDevices":true,"EnabledChannels":[],` +
		`"EnableAllChannels":true,"EnabledFolders":[],"EnableAllFolders":false,"InvalidLoginAttemptCount":0,` +
		`"LoginAttemptsBeforeLockout":-1,"MaxActiveSessions":0,"EnablePublicSharing":true,` +
		`"BlockedMediaFolders":[],"BlockedChannels":[],"RemoteClientBitrateLimit":0,` +
		`"AuthenticationProviderId":"Jellyfin.Server.Implementations.Users.DefaultAuthenticationProvider",` +
		`"PasswordResetProviderId":"Jellyfin.Server.Implementations.Users.DefaultPasswordResetProvider",` +
		`"SyncPlayAccess":"CreateAndJoinGroups","MaxParentalRating":5}`
}

// TestPolicyRouteRec12DenyAll reproduces official probe5 record 12 through the
// real HTTP policy route and proves the explicit empty folder list denies every
// library. This is the regression test: it intentionally uses only identifiers
// that exist on the parent commit (the UserPolicy DTO field, CanAccessLibrary,
// and the existing routes), so on the parent — where the patch collapses rec12
// to EnabledLibraries=[] that the store reads as "all libraries" — it compiles
// and then FAILS at runtime (DTO reports EnableAllFolders=true, CanAccessLibrary
// grants every library, VirtualFolders lists all, item reads return 200).
func TestPolicyRouteRec12DenyAll(t *testing.T) {
	e := newTrusteeEnv(t)

	// Sanity: before the patch the legacy viewer sees both libraries and the item.
	if names := e.virtualFolderNames(t); len(names) != 2 {
		t.Fatalf("legacy viewer virtual folders = %v, want both libraries", names)
	}
	if rec := e.request(http.MethodGet, "/Items/"+e.itemA, e.viewerTo, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("legacy viewer item read = %d, want 200", rec.Code)
	}

	// rec12: admin POSTs the full policy with EnableAllFolders=false, EnabledFolders=[].
	rec := e.postPolicy(t, e.viewer.ID, rec12PolicyBody())
	if rec.Code != http.StatusNoContent {
		t.Fatalf("rec12 policy post = %d body=%q", rec.Code, rec.Body.String())
	}

	// The DTO round-trip must report the explicit deny-all truthfully.
	pol := e.getPolicyDTO(t, e.viewer.ID)
	if pol.EnableAllFolders {
		t.Error("DTO EnableAllFolders = true after rec12, want false (deny-all)")
	}
	if len(pol.EnabledFolders) != 0 {
		t.Errorf("DTO EnabledFolders = %v after rec12, want empty", pol.EnabledFolders)
	}

	// rec33/34/38/39 semantics: deny-all means zero access to every library.
	got, err := e.st.GetUserByID(e.viewer.ID)
	if err != nil {
		t.Fatalf("reload viewer: %v", err)
	}
	if got.CanAccessLibrary(e.libA) || got.CanAccessLibrary(e.libB) {
		t.Error("deny-all CanAccessLibrary granted a library, want false for all")
	}
	if names := e.virtualFolderNames(t); len(names) != 0 {
		t.Errorf("deny-all viewer virtual folders = %v, want none", names)
	}
	if rec := e.request(http.MethodGet, "/Items/"+e.itemA, e.viewerTo, "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("deny-all viewer item A read = %d, want 403", rec.Code)
	}
	if rec := e.request(http.MethodGet, "/Items/"+e.itemB, e.viewerTo, "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("deny-all viewer item B read = %d, want 403", rec.Code)
	}
}

// TestPolicyRouteRec12HydratedState asserts the new-API hydrated representation
// of the rec12 deny-all (explicit false flag, empty raw list, no-match query
// filter). These identifiers only exist after the tri-state fix.
func TestPolicyRouteRec12HydratedState(t *testing.T) {
	e := newTrusteeEnv(t)
	if rec := e.postPolicy(t, e.viewer.ID, rec12PolicyBody()); rec.Code != http.StatusNoContent {
		t.Fatalf("rec12 policy post = %d body=%q", rec.Code, rec.Body.String())
	}
	got, err := e.st.GetUserByID(e.viewer.ID)
	if err != nil {
		t.Fatalf("reload viewer: %v", err)
	}
	if got.Policy.EnableAllFolders == nil || *got.Policy.EnableAllFolders {
		t.Fatalf("hydrated EnableAllFolders = %v, want explicit false", got.Policy.EnableAllFolders)
	}
	if len(got.EnabledLibraries) != 0 {
		t.Fatalf("hydrated EnabledLibraries = %v, want empty", got.EnabledLibraries)
	}
	eff := got.EffectiveLibraryIDs()
	if len(eff) != 1 || eff[0] != store.DenyAllLibrariesID {
		t.Errorf("deny-all EffectiveLibraryIDs = %v, want [%s]", eff, store.DenyAllLibrariesID)
	}
}

// TestPolicyRouteLegacyKeepsAll proves that omitted/legacy folder state (the
// flag never recorded) keeps its documented empty-means-all behavior.
func TestPolicyRouteLegacyKeepsAll(t *testing.T) {
	e := newTrusteeEnv(t)

	// An unrelated policy patch that does not mention folders must not change
	// library access or introduce an explicit folder mode.
	rec := e.postPolicy(t, e.viewer.ID, `{"MaxParentalRating":5,"IsHidden":true}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("unrelated policy post = %d body=%q", rec.Code, rec.Body.String())
	}
	got, _ := e.st.GetUserByID(e.viewer.ID)
	if got.Policy.EnableAllFolders != nil {
		t.Fatalf("legacy viewer gained explicit flag %v after unrelated patch", *got.Policy.EnableAllFolders)
	}
	if !got.CanAccessLibrary(e.libA) || !got.CanAccessLibrary(e.libB) {
		t.Error("legacy viewer lost empty-means-all after unrelated patch")
	}
	if names := e.virtualFolderNames(t); len(names) != 2 {
		t.Errorf("legacy viewer virtual folders = %v, want both", names)
	}
	pol := e.getPolicyDTO(t, e.viewer.ID)
	if !pol.EnableAllFolders {
		t.Error("legacy DTO EnableAllFolders = false, want true (empty means all)")
	}
}

// TestPolicyRouteNonemptyAllowlist proves an explicit nonempty allowlist still
// works and round-trips truthfully.
func TestPolicyRouteNonemptyAllowlist(t *testing.T) {
	e := newTrusteeEnv(t)

	rec := e.postPolicy(t, e.viewer.ID, `{"EnableAllFolders":false,"EnabledFolders":["`+e.libA+`"]}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("allowlist policy post = %d body=%q", rec.Code, rec.Body.String())
	}
	pol := e.getPolicyDTO(t, e.viewer.ID)
	if pol.EnableAllFolders {
		t.Error("allowlist DTO EnableAllFolders = true, want false")
	}
	if len(pol.EnabledFolders) != 1 || store.NormalizeID(pol.EnabledFolders[0]) != store.NormalizeID(e.libA) {
		t.Errorf("allowlist DTO EnabledFolders = %v, want [%s]", pol.EnabledFolders, e.libA)
	}
	got, _ := e.st.GetUserByID(e.viewer.ID)
	if !got.CanAccessLibrary(e.libA) || got.CanAccessLibrary(e.libB) {
		t.Error("allowlist membership not enforced")
	}
	names := e.virtualFolderNames(t)
	if len(names) != 1 || names[0] != "Movies" {
		t.Errorf("allowlist viewer virtual folders = %v, want [Movies]", names)
	}
	if rec := e.request(http.MethodGet, "/Items/"+e.itemA, e.viewerTo, "", ""); rec.Code != http.StatusOK {
		t.Errorf("allowlist viewer item A read = %d, want 200", rec.Code)
	}
	if rec := e.request(http.MethodGet, "/Items/"+e.itemB, e.viewerTo, "", ""); rec.Code != http.StatusForbidden {
		t.Errorf("allowlist viewer item B read = %d, want 403", rec.Code)
	}
}

// TestPolicyRouteEnableAllTrue proves EnableAllFolders=true restores full access
// and clears any prior allowlist.
func TestPolicyRouteEnableAllTrue(t *testing.T) {
	e := newTrusteeEnv(t)

	// First restrict to libA, then restore all.
	if rec := e.postPolicy(t, e.viewer.ID, `{"EnableAllFolders":false,"EnabledFolders":["`+e.libA+`"]}`); rec.Code != http.StatusNoContent {
		t.Fatalf("restrict = %d", rec.Code)
	}
	rec := e.postPolicy(t, e.viewer.ID, `{"EnableAllFolders":true}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("enable all = %d body=%q", rec.Code, rec.Body.String())
	}
	got, _ := e.st.GetUserByID(e.viewer.ID)
	if got.Policy.EnableAllFolders == nil || !*got.Policy.EnableAllFolders {
		t.Fatalf("hydrated EnableAllFolders = %v, want explicit true", got.Policy.EnableAllFolders)
	}
	if len(got.EnabledLibraries) != 0 {
		t.Errorf("EnabledLibraries after EnableAllFolders=true = %v, want empty", got.EnabledLibraries)
	}
	if !got.CanAccessLibrary(e.libA) || !got.CanAccessLibrary(e.libB) {
		t.Error("EnableAllFolders=true did not restore full access")
	}
	if names := e.virtualFolderNames(t); len(names) != 2 {
		t.Errorf("viewer virtual folders after restore = %v, want both", names)
	}
	pol := e.getPolicyDTO(t, e.viewer.ID)
	if !pol.EnableAllFolders || len(pol.EnabledFolders) != 0 {
		t.Errorf("DTO after restore = EnableAllFolders=%v EnabledFolders=%v, want true/[]", pol.EnableAllFolders, pol.EnabledFolders)
	}
}

// TestUserDtoRoundTripTriState proves the user DTO preserves all three folder
// states across a write-then-read round-trip through the real routes.
func TestUserDtoRoundTripTriState(t *testing.T) {
	e := newTrusteeEnv(t)

	states := []struct {
		name        string
		body        string
		wantAll     bool
		wantFolders int
	}{
		{name: "all", body: `{"EnableAllFolders":true}`, wantAll: true, wantFolders: 0},
		{name: "allowlist", body: `{"EnableAllFolders":false,"EnabledFolders":["` + e.libA + `"]}`, wantAll: false, wantFolders: 1},
		{name: "deny-all", body: rec12PolicyBody(), wantAll: false, wantFolders: 0},
	}
	for _, st := range states {
		t.Run(st.name, func(t *testing.T) {
			if rec := e.postPolicy(t, e.viewer.ID, st.body); rec.Code != http.StatusNoContent {
				t.Fatalf("post = %d body=%q", rec.Code, rec.Body.String())
			}
			pol := e.getPolicyDTO(t, e.viewer.ID)
			if pol.EnableAllFolders != st.wantAll {
				t.Errorf("EnableAllFolders = %v, want %v", pol.EnableAllFolders, st.wantAll)
			}
			if len(pol.EnabledFolders) != st.wantFolders {
				t.Errorf("EnabledFolders len = %d, want %d (%v)", len(pol.EnabledFolders), st.wantFolders, pol.EnabledFolders)
			}
			// Re-reading the raw DTO JSON must not contain a sentinel leak.
			rec := e.request(http.MethodGet, "/Users/"+e.viewer.ID, e.adminTok, "", "")
			if strings.Contains(rec.Body.String(), store.DenyAllLibrariesID) {
				t.Error("DTO leaked the deny-all sentinel")
			}
		})
	}
}
