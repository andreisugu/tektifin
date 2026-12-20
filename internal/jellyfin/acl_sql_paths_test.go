package jellyfin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// sqlACLEnv seeds two libraries with facet-rich media plus a series with
// episodes, resume state, a played item and an upcoming episode, so every wired
// SQL list/facet path returns non-empty rows for a legacy viewer before deny-all
// is applied. This keeps the deny-all assertions non-vacuous: the rows exist and
// are visible until the folder policy removes them.
//
// Evidence scoping (official probe): deny-all assertions use media-scoped paths
// (e.g. /Items?includeItemTypes=Movie). Unfiltered /Items officially also
// projects virtual playlist roots ("Editor Rename"/"Playlists") outside
// folder-library scoping; Tektifin does not project those roots here, which is a
// separate parity gap intentionally not asserted. /Items/Suggestions and Similar
// are outside this patch (Suggestions reverted; Similar denied at the base item
// with a separate 404-vs-403 wire-shape gap), so they are not probed here.
type sqlACLEnv struct {
	*authzEnv
	libMovies string
	libTV     string
	movieA    string // "Alpha" in libMovies (Drama/StudioA/ActorA); resume seed
	movieB    string // "Beta"  in libMovies (Drama/StudioA); played seed for Recommendations
	series    string // "Show"  in libTV (SciFi/StudioTV/ActorTV)
	season    string
	ep1       string // watched by viewer -> NextUp yields ep2
	ep2       string
}

func newSQLACLEnv(t *testing.T) *sqlACLEnv {
	t.Helper()
	e := &sqlACLEnv{authzEnv: newAuthzEnv(t)}
	e.libMovies = store.DeterministicID("library:Movies")
	e.libTV = store.DeterministicID("library:TV")
	if err := e.st.SyncLibraries([]store.Library{
		{ID: e.libMovies, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: e.libTV, Name: "TV", CollectionType: "tvshows", Prefix: "TV"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	e.movieA = store.DeterministicID("movie:Alpha")
	e.movieB = store.DeterministicID("movie:Beta")
	e.series = store.DeterministicID("series:Show")
	e.season = store.DeterministicID("season:Show:S1")
	e.ep1 = store.DeterministicID("ep:Show:E1")
	e.ep2 = store.DeterministicID("ep:Show:E2")
	items := []*store.Item{
		{ID: e.movieA, LibraryID: e.libMovies, ParentID: e.libMovies, Kind: "Movie", Name: "Alpha", Year: 2020, OfficialRating: "PG",
			Genres: []string{"Drama"}, Studios: []string{"StudioA"}, People: []store.Person{{Name: "ActorA", Type: "Actor"}}},
		{ID: e.movieB, LibraryID: e.libMovies, ParentID: e.libMovies, Kind: "Movie", Name: "Beta", Year: 2021, OfficialRating: "PG",
			Genres: []string{"Drama"}, Studios: []string{"StudioA"}},
		{ID: e.series, LibraryID: e.libTV, ParentID: e.libTV, Kind: "Series", Name: "Show",
			Genres: []string{"SciFi"}, Studios: []string{"StudioTV"}, People: []store.Person{{Name: "ActorTV", Type: "Actor"}}},
		{ID: e.season, LibraryID: e.libTV, ParentID: e.series, SeriesID: e.series, Kind: "Season", Name: "Season 1", SeasonNum: 1},
		{ID: e.ep1, LibraryID: e.libTV, ParentID: e.season, SeriesID: e.series, SeasonID: e.season, Kind: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 10_000_000},
		{ID: e.ep2, LibraryID: e.libTV, ParentID: e.season, SeriesID: e.series, SeasonID: e.season, Kind: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 2400 * 10_000_000},
	}
	for _, it := range items {
		if err := e.st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Name, err)
		}
	}
	// Resume state: movieA partially played (position>0, played=false) by the viewer.
	pos := int64(300 * 10_000_000)
	if _, err := e.st.UpdateUserData(e.viewer.ID, e.movieA, &pos, nil, nil, nil, nil); err != nil {
		t.Fatalf("resume seed: %v", err)
	}
	// NextUp state: ep1 fully watched so ep2 is next.
	played := true
	if _, err := e.st.UpdateUserData(e.viewer.ID, e.ep1, nil, &played, nil, nil, nil); err != nil {
		t.Fatalf("nextup seed: %v", err)
	}
	// Recommendations state: movieB played with a last-played date so the
	// first played-item query returns it for a legacy viewer.
	lastPlayed := time.Now().UTC().Unix()
	if _, err := e.st.UpdateUserData(e.viewer.ID, e.movieB, nil, &played, nil, nil, &lastPlayed); err != nil {
		t.Fatalf("recommendations seed: %v", err)
	}
	// Upcoming state: a future episode on the TV series.
	if err := e.st.ReplaceUpcomingForSeries(e.series, "Show", []store.UpcomingEpisode{
		{SeriesID: e.series, SeriesName: "Show", SeasonNum: 1, EpisodeNum: 3, Name: "E3", AirDate: "2099-01-01"},
	}); err != nil {
		t.Fatalf("upcoming seed: %v", err)
	}
	return e
}

// applyFolderPolicy drives the real POST /Users/{id}/Policy route.
func (e *sqlACLEnv) applyFolderPolicy(t *testing.T, body string) {
	t.Helper()
	rec := e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, body, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("policy post = %d body=%q", rec.Code, rec.Body.String())
	}
}

func (e *sqlACLEnv) denyAll(t *testing.T) {
	t.Helper()
	e.applyFolderPolicy(t, `{"EnableAllFolders":false,"EnabledFolders":[]}`)
}

func (e *sqlACLEnv) allowlist(t *testing.T, libID string) {
	t.Helper()
	e.applyFolderPolicy(t, `{"EnableAllFolders":false,"EnabledFolders":["`+libID+`"]}`)
}

// get issues an authenticated GET as the viewer and requires 200.
func (e *sqlACLEnv) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := e.request(http.MethodGet, path, e.viewerTo, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d body=%q", path, rec.Code, rec.Body.String())
	}
	return rec
}

// getAdmin issues an authenticated GET as the admin and requires 200.
func (e *sqlACLEnv) getAdmin(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := e.request(http.MethodGet, path, e.adminTok, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GET %s = %d body=%q", path, rec.Code, rec.Body.String())
	}
	return rec
}

// probeResult is the parsed shape of one endpoint response: visible item/facet
// names plus the reported total (-1 when the endpoint has no total).
type probeResult struct {
	names []string
	total int
}

func parseQueryResult(t *testing.T, rec *httptest.ResponseRecorder) probeResult {
	t.Helper()
	var qr struct {
		Items            []map[string]any `json:"Items"`
		TotalRecordCount *int             `json:"TotalRecordCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil {
		t.Fatalf("decode query result: %v body=%q", err, rec.Body.String())
	}
	res := probeResult{total: -1}
	if qr.TotalRecordCount != nil {
		res.total = *qr.TotalRecordCount
	}
	for _, it := range qr.Items {
		if n, ok := it["Name"].(string); ok {
			res.names = append(res.names, n)
		}
	}
	return res
}

// parseArray parses a bare JSON array body (Latest) of objects with Name.
func parseArray(t *testing.T, rec *httptest.ResponseRecorder) probeResult {
	t.Helper()
	var arr []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &arr); err != nil {
		t.Fatalf("decode array: %v body=%q", err, rec.Body.String())
	}
	res := probeResult{total: -1}
	for _, it := range arr {
		if n, ok := it["Name"].(string); ok {
			res.names = append(res.names, n)
		}
	}
	return res
}

// parseFilters2 parses the Filters2 body ({Genres:[{Name}],Tags:[str]}).
func parseFilters2(t *testing.T, rec *httptest.ResponseRecorder) probeResult {
	t.Helper()
	var qf struct {
		Genres []map[string]any `json:"Genres"`
		Tags   []string         `json:"Tags"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &qf); err != nil {
		t.Fatalf("decode filters2: %v body=%q", err, rec.Body.String())
	}
	res := probeResult{total: -1}
	for _, g := range qf.Genres {
		if n, ok := g["Name"].(string); ok {
			res.names = append(res.names, n)
		}
	}
	res.names = append(res.names, qf.Tags...)
	return res
}

// parseSearchHints parses the Search/Hints body ({SearchHints:[{Name}],TotalRecordCount}).
func parseSearchHints(t *testing.T, rec *httptest.ResponseRecorder) probeResult {
	t.Helper()
	var sr struct {
		SearchHints      []map[string]any `json:"SearchHints"`
		TotalRecordCount int              `json:"TotalRecordCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &sr); err != nil {
		t.Fatalf("decode search hints: %v body=%q", err, rec.Body.String())
	}
	res := probeResult{total: sr.TotalRecordCount}
	for _, h := range sr.SearchHints {
		if n, ok := h["Name"].(string); ok {
			res.names = append(res.names, n)
		}
	}
	return res
}

// parseRecommendations parses the Movies/Recommendations body: a bare array of
// category objects each with an "Items" array and "BaselineItemName". Empty
// deny-all result is a bare [].
func parseRecommendations(t *testing.T, rec *httptest.ResponseRecorder) probeResult {
	t.Helper()
	var arr []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &arr); err != nil {
		t.Fatalf("decode recommendations: %v body=%q", err, rec.Body.String())
	}
	res := probeResult{total: len(arr)}
	for _, cat := range arr {
		if b, ok := cat["BaselineItemName"].(string); ok && b != "" {
			res.names = append(res.names, "baseline:"+b)
		}
		if items, ok := cat["Items"].([]any); ok {
			for _, raw := range items {
				if m, ok := raw.(map[string]any); ok {
					if n, ok := m["Name"].(string); ok {
						res.names = append(res.names, n)
					}
				}
			}
		}
	}
	return res
}

// endpointProbe is one wired SQL list/facet path under test.
type endpointProbe struct {
	name  string
	path  string
	parse func(t *testing.T, rec *httptest.ResponseRecorder) probeResult
}

// viewerProbes returns the viewer-self SQL list/facet call sites wired to
// EffectiveLibraryIDs. /Items uses includeItemTypes=Movie so the assertion is
// media-scoped and does not conflate the separate virtual-playlist projection
// gap. Suggestions and Similar are intentionally excluded (outside this patch).
func viewerProbes(e *sqlACLEnv) []endpointProbe {
	return []endpointProbe{
		{name: "ItemsQuery(Movie)", path: "/Items?Recursive=true&includeItemTypes=Movie", parse: parseQueryResult},
		{name: "Latest", path: "/Items/Latest", parse: parseArray},
		{name: "Resume", path: "/UserItems/Resume", parse: parseQueryResult},
		{name: "NextUp", path: "/Shows/NextUp", parse: parseQueryResult},
		{name: "Upcoming", path: "/Shows/Upcoming", parse: parseQueryResult},
		{name: "Filters2", path: "/Items/Filters2", parse: parseFilters2},
		{name: "Genres", path: "/Genres", parse: parseQueryResult},
		{name: "Persons", path: "/Persons", parse: parseQueryResult},
		{name: "Studios", path: "/Studios", parse: parseQueryResult},
		{name: "SearchHints", path: "/Search/Hints", parse: parseSearchHints},
		{name: "Recommendations", path: "/Movies/Recommendations", parse: parseRecommendations},
	}
}

// adminTargetProbes returns the facet/search paths the official probe confirmed
// via admin targeting (?userId=), which exercise targetUser.EffectiveLibraryIDs().
func adminTargetProbes(e *sqlACLEnv) []endpointProbe {
	uid := e.viewer.ID
	return []endpointProbe{
		{name: "Genres", path: "/Genres?userId=" + uid, parse: parseQueryResult},
		{name: "Persons", path: "/Persons?userId=" + uid, parse: parseQueryResult},
		{name: "Studios", path: "/Studios?userId=" + uid, parse: parseQueryResult},
		{name: "SearchHints", path: "/Search/Hints?userId=" + uid, parse: parseSearchHints},
	}
}

func namesContain(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// TestDenyAllSQLPathsEmpty proves that after explicit deny-all
// (EnableAllFolders=false, EnabledFolders=[]) through the real policy route,
// every wired viewer-self SQL list/facet path returns zero media rows/facets,
// while the same paths are non-empty for the legacy viewer beforehand.
func TestDenyAllSQLPathsEmpty(t *testing.T) {
	t.Parallel()
	e := newSQLACLEnv(t)
	probes := viewerProbes(e)

	for _, p := range probes {
		res := p.parse(t, e.get(t, p.path))
		if len(res.names) == 0 {
			t.Errorf("legacy %s: expected non-empty (seed data invisible?), got %+v", p.name, res)
		}
	}

	e.denyAll(t)

	for _, p := range probes {
		res := p.parse(t, e.get(t, p.path))
		if len(res.names) != 0 {
			t.Errorf("deny-all %s: expected zero rows/facets, got names=%v total=%d", p.name, res.names, res.total)
		}
		if res.total > 0 {
			t.Errorf("deny-all %s: TotalRecordCount = %d, want 0", p.name, res.total)
		}
	}
}

// TestDenyAllAdminTargetFacetsEmpty proves the admin-target facet/search paths
// (which wire targetUser.EffectiveLibraryIDs()) return zero for a deny-all
// target, matching the confirmed official admin-target results.
func TestDenyAllAdminTargetFacetsEmpty(t *testing.T) {
	t.Parallel()
	e := newSQLACLEnv(t)
	probes := adminTargetProbes(e)

	// Legacy target: admin targeting the viewer sees the viewer's rows.
	for _, p := range probes {
		res := p.parse(t, e.getAdmin(t, p.path))
		if len(res.names) == 0 {
			t.Errorf("legacy admin-target %s: expected non-empty, got %+v", p.name, res)
		}
	}

	e.denyAll(t)

	for _, p := range probes {
		res := p.parse(t, e.getAdmin(t, p.path))
		if len(res.names) != 0 {
			t.Errorf("deny-all admin-target %s: expected zero, got names=%v total=%d", p.name, res.names, res.total)
		}
		if res.total > 0 {
			t.Errorf("deny-all admin-target %s: TotalRecordCount = %d, want 0", p.name, res.total)
		}
	}
}

// TestAllowlistSQLPathsScoped proves a nonempty allowlist still returns only the
// allowed library's rows across representative wired SQL paths.
func TestAllowlistSQLPathsScoped(t *testing.T) {
	t.Parallel()
	e := newSQLACLEnv(t)
	e.allowlist(t, e.libMovies)

	res := parseQueryResult(t, e.get(t, "/Items?Recursive=true&includeItemTypes=Movie"))
	if !namesContain(res.names, "Alpha") || !namesContain(res.names, "Beta") {
		t.Errorf("allowlist Items: expected Alpha+Beta, got %v", res.names)
	}
	if namesContain(res.names, "Show") || namesContain(res.names, "E1") || namesContain(res.names, "E2") {
		t.Errorf("allowlist Items: leaked libTV rows: %v", res.names)
	}

	for _, p := range []endpointProbe{
		{name: "Genres", path: "/Genres", parse: parseQueryResult},
		{name: "Studios", path: "/Studios", parse: parseQueryResult},
		{name: "Persons", path: "/Persons", parse: parseQueryResult},
	} {
		res := p.parse(t, e.get(t, p.path))
		if namesContain(res.names, "SciFi") || namesContain(res.names, "StudioTV") || namesContain(res.names, "ActorTV") {
			t.Errorf("allowlist %s: leaked libTV facet: %v", p.name, res.names)
		}
	}
	genres := parseQueryResult(t, e.get(t, "/Genres"))
	if !namesContain(genres.names, "Drama") {
		t.Errorf("allowlist Genres: expected Drama, got %v", genres.names)
	}
}

// TestLegacySQLPathsUnchanged proves the legacy nil folder state (never
// recorded) preserves the historical empty-means-all behavior across the wired
// SQL paths: all libraries' rows remain visible.
func TestLegacySQLPathsUnchanged(t *testing.T) {
	t.Parallel()
	e := newSQLACLEnv(t)
	got, err := e.st.GetUserByID(e.viewer.ID)
	if err != nil {
		t.Fatalf("reload viewer: %v", err)
	}
	if got.Policy.EnableAllFolders != nil {
		t.Fatalf("legacy viewer has explicit flag %v, want nil", *got.Policy.EnableAllFolders)
	}
	res := parseQueryResult(t, e.get(t, "/Items?Recursive=true&includeItemTypes=Movie"))
	if !namesContain(res.names, "Alpha") || !namesContain(res.names, "Beta") {
		t.Errorf("legacy Items: expected Alpha+Beta, got %v", res.names)
	}
	genres := parseQueryResult(t, e.get(t, "/Genres"))
	if !namesContain(genres.names, "Drama") || !namesContain(genres.names, "SciFi") {
		t.Errorf("legacy Genres: expected Drama+SciFi, got %v", genres.names)
	}
}

// TestAttachNowPlayingDenyAll proves the attachNowPlaying hydration path
// (playback_p17.go, internal defense-in-depth) does not hydrate denied media:
// a legacy viewer's now-playing item projects, but after deny-all the same
// ActiveStream yields no NowPlayingItem and an empty full-items queue.
func TestAttachNowPlayingDenyAll(t *testing.T) {
	t.Parallel()
	e := newSQLACLEnv(t)
	now := time.Now().UTC().Unix()
	e.h.ActiveSessions().Update(ActiveStream{
		SessionKey:                 e.viewerTo,
		UserID:                     e.viewer.ID,
		Username:                   e.viewer.Username,
		ItemID:                     e.movieA,
		ItemName:                   "Alpha",
		NowPlayingQueueFullItemIDs: []string{e.movieA},
		StartedAt:                  now,
		UpdatedAt:                  now,
	})

	parseFirstSession := func(rec *httptest.ResponseRecorder) (nowPlayingName string, hasNowPlaying bool, fullQueue int) {
		t.Helper()
		var sessions []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &sessions); err != nil {
			t.Fatalf("decode sessions: %v body=%q", err, rec.Body.String())
		}
		if len(sessions) == 0 {
			t.Fatalf("no sessions in body=%q", rec.Body.String())
		}
		first := sessions[0]
		fullQueue = 0
		if q, ok := first["NowPlayingQueueFullItems"].([]any); ok {
			fullQueue = len(q)
		}
		if npi, ok := first["NowPlayingItem"].(map[string]any); ok {
			hasNowPlaying = true
			nowPlayingName, _ = npi["Name"].(string)
		}
		return nowPlayingName, hasNowPlaying, fullQueue
	}

	// Legacy control: the now-playing item hydrates.
	name, has, full := parseFirstSession(e.get(t, "/Sessions"))
	if !has || name != "Alpha" || full == 0 {
		t.Errorf("legacy attachNowPlaying: has=%v name=%q fullQueue=%d, want hydrated Alpha", has, name, full)
	}

	// Deny-all: the same ActiveStream must not hydrate denied media.
	e.denyAll(t)
	name, has, full = parseFirstSession(e.get(t, "/Sessions"))
	if has || full != 0 {
		t.Errorf("deny-all attachNowPlaying: has=%v name=%q fullQueue=%d, want no hydration", has, name, full)
	}
}

// TestDenyAllSentinelNotPersistedOrSerialized re-proves the no-match filter used
// for deny-all never reaches persistence or a DTO after the SQL wiring.
func TestDenyAllSentinelNotPersistedOrSerialized(t *testing.T) {
	t.Parallel()
	e := newSQLACLEnv(t)
	e.denyAll(t)
	got, err := e.st.GetUserByID(e.viewer.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	for _, id := range got.EnabledLibraries {
		if id == store.DenyAllLibrariesID {
			t.Fatalf("sentinel persisted in EnabledLibraries: %v", got.EnabledLibraries)
		}
	}
	rec := e.request(http.MethodGet, "/Users/"+e.viewer.ID, e.adminTok, "", "")
	if rec.Code == http.StatusOK {
		var dto struct {
			Policy struct {
				EnabledFolders []string `json:"EnabledFolders"`
			} `json:"Policy"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &dto); err == nil {
			for _, id := range dto.Policy.EnabledFolders {
				if id == store.DenyAllLibrariesID {
					t.Fatalf("sentinel serialized in DTO EnabledFolders: %v", dto.Policy.EnabledFolders)
				}
			}
		}
	}
}
