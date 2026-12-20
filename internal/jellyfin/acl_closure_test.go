package jellyfin

// Every one of these endpoints resolved an item id from the URL and then answered
// from it, so a capped or library-restricted profile could read a mature title's
// name, art, ancestors, resume slot or recommendation seed just by knowing an id.
// The tests below drive the real Handler over httptest against a real SQLite store
// and assert 403 (or filtered output) for the restricted user while the admin keeps
// full access.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

type aclEnv struct {
	h        *Handler
	st       *store.Store
	admin    *store.User
	kid      *store.User
	tween    *store.User
	adminTok string
	kidTok   string
	tweenTok string
	showLib  string
	movieLib string

	grownSeries  *store.Item
	grownSeason  *store.Item
	grownEp      *store.Item
	familySeries *store.Item
	familySeason *store.Item
	familyEp     *store.Item
	grownMovie   *store.Item
	familyMovie  *store.Item
	themeSong    *store.Item
}

// newACLEnv seeds two libraries, two shows and two movies that differ only in
// their official rating, plus a restricted child (Shows library only, cap PG).
func newACLEnv(t *testing.T) *aclEnv {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	root := t.TempDir()
	media := filepath.Join(root, "media")
	if err := os.MkdirAll(filepath.Join(media, "Movies", "Film"), 0o750); err != nil {
		t.Fatalf("mkdir media: %v", err)
	}
	if err := os.WriteFile(filepath.Join(media, "Movies", "Film", "theme.mp3"), []byte("ID3AUDIO_THEME_PAYLOAD"), 0o640); err != nil {
		t.Fatalf("write theme: %v", err)
	}
	local, err := storage.NewLocalFS(media)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}

	showLib := store.DeterministicID("library:Shows")
	movieLib := store.DeterministicID("library:Movies")
	if err := st.SyncLibraries([]store.Library{
		{ID: showLib, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{ID: movieLib, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = filepath.Join(root, "data")
	serverID, _ := st.GetOrCreateServerID()
	fetcher := metadata.NewFetcher(filepath.Join(cfg.DataDir, "images"), nil)
	h := NewHandler(cfg, st, local, fetcher, nil, serverID)
	t.Cleanup(h.Close)

	e := &aclEnv{h: h, st: st, showLib: showLib, movieLib: movieLib}

	upsert := func(it *store.Item) *store.Item {
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Name, err)
		}
		got, err := st.GetItem(it.ID, "", false)
		if err != nil {
			t.Fatalf("reload %s: %v", it.Name, err)
		}
		return got
	}
	shared := []string{"Drama"}
	studio := []string{"Shared Studio"}

	serID := func(name string) string { return store.DeterministicID("series:" + name) }
	seaID := func(ser, s string) string { return store.DeterministicID("season:" + ser + ":" + s) }
	epID := func(rel string) string { return store.DeterministicID("episode:" + rel) }
	movID := func(rel string) string { return store.DeterministicID("movie:" + rel) }

	// --- Grown Show: TV-MA (level 9), in the child's library but above the cap ---
	e.grownSeries = upsert(&store.Item{
		ID: serID("Grown Show"), LibraryID: showLib, ParentID: showLib, Kind: "Series",
		Name: "Grown Show", OfficialRating: "TV-MA", Genres: shared, Studios: studio,
		RelPath: "Shows/Grown Show", ProviderIDs: map[string]string{"Imdb": "tt9000001"},
	})
	e.grownSeason = upsert(&store.Item{
		ID: seaID("Grown Show", "S1"), LibraryID: showLib, ParentID: e.grownSeries.ID, SeriesID: e.grownSeries.ID,
		Kind: "Season", Name: "Season 1", SeasonNum: 1,
	})
	e.grownEp = upsert(&store.Item{
		ID: epID("Shows/Grown Show/Season 01/S01E01.mkv"), LibraryID: showLib, ParentID: e.grownSeason.ID,
		SeriesID: e.grownSeries.ID, SeasonID: e.grownSeason.ID, Kind: "Episode", Name: "Grown Pilot",
		RelPath: "Shows/Grown Show/Season 01/S01E01.mkv", SeasonNum: 1, EpisodeNum: 1,
		OfficialRating: "TV-MA", Genres: shared, Studios: studio, RuntimeTicks: 1800 * 10_000_000,
	})

	// --- Family Show: TV-PG (level 5), allowed ---
	e.familySeries = upsert(&store.Item{
		ID: serID("Family Show"), LibraryID: showLib, ParentID: showLib, Kind: "Series",
		Name: "Family Show", OfficialRating: "TV-PG", Genres: shared, Studios: studio,
		RelPath: "Shows/Family Show",
	})
	e.familySeason = upsert(&store.Item{
		ID: seaID("Family Show", "S1"), LibraryID: showLib, ParentID: e.familySeries.ID, SeriesID: e.familySeries.ID,
		Kind: "Season", Name: "Season 1", SeasonNum: 1,
	})
	e.familyEp = upsert(&store.Item{
		ID: epID("Shows/Family Show/Season 01/S01E01.mkv"), LibraryID: showLib, ParentID: e.familySeason.ID,
		SeriesID: e.familySeries.ID, SeasonID: e.familySeason.ID, Kind: "Episode", Name: "Family Pilot",
		RelPath: "Shows/Family Show/Season 01/S01E01.mkv", SeasonNum: 1, EpisodeNum: 1,
		OfficialRating: "TV-PG", Genres: shared, Studios: studio, RuntimeTicks: 1500 * 10_000_000,
	})

	// --- Grown Film: R (level 9) in a library the child cannot see at all ---
	e.grownMovie = upsert(&store.Item{
		ID: movID("Movies/Grown Film/Grown Film.mkv"), LibraryID: movieLib, ParentID: movieLib, Kind: "Movie",
		Name: "Grown Film", OfficialRating: "R", Genres: shared, Studios: studio, Year: 2020,
		RelPath: "Movies/Grown Film/Grown Film.mkv", ProviderIDs: map[string]string{"Imdb": "tt9000002"},
	})
	// --- Family Film: PG (level 5), same facets as Grown Film so it is a natural
	// recommendation candidate, in the Movies library the child cannot see. ---
	e.familyMovie = upsert(&store.Item{
		ID: movID("Movies/Family Film/Family Film.mkv"), LibraryID: movieLib, ParentID: movieLib, Kind: "Movie",
		Name: "Family Film", OfficialRating: "PG", Genres: shared, Studios: studio, Year: 2020,
		RelPath: "Movies/Family Film/Family Film.mkv",
	})
	e.themeSong = upsert(&store.Item{
		ID: store.DeterministicID("theme:Movies/Film/theme.mp3"), LibraryID: movieLib, ParentID: movieLib,
		Kind: "ThemeSong", Name: "Theme", OfficialRating: "PG",
		RelPath: "Movies/Film/theme.mp3", Container: "mp3", Probed: true,
	})

	admin, err := st.CreateUser("parent", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	kid, err := st.CreateUser("kid", "kidpass1", false, "auto")
	if err != nil {
		t.Fatalf("create kid: %v", err)
	}
	tween, err := st.CreateUser("tween", "tweenpass", false, "auto")
	if err != nil {
		t.Fatalf("create tween: %v", err)
	}
	// The child sees only the Shows library, so library ACL can be tested alone.
	if err := st.UpdateUserPermissions(kid.ID, []string{showLib}, store.RatingLevel("PG")); err != nil {
		t.Fatalf("restrict kid: %v", err)
	}
	// The tween sees every library and is capped at PG, so the parental cap is the
	// only thing that can filter a mature title out.
	if err := st.UpdateUserPermissions(tween.ID, nil, store.RatingLevel("PG")); err != nil {
		t.Fatalf("cap tween: %v", err)
	}
	for _, ptr := range []struct {
		id  string
		dst **store.User
	}{{admin.ID, &e.admin}, {kid.ID, &e.kid}, {tween.ID, &e.tween}} {
		loaded, err := st.GetUserByID(ptr.id)
		if err != nil {
			t.Fatalf("reload user %s: %v", ptr.id, err)
		}
		*ptr.dst = loaded
	}

	e.adminTok = aclSession(t, st, e.admin, "acladmin")
	e.kidTok = aclSession(t, st, e.kid, "aclkid")
	e.tweenTok = aclSession(t, st, e.tween, "acltween")
	return e
}

func aclSession(t *testing.T, st *store.Store, u *store.User, deviceID string) string {
	t.Helper()
	sess, err := st.CreateSession(u.ID, "ACL", "Box", deviceID, "1.0", false, "")
	if err != nil {
		t.Fatalf("create session for %s: %v", u.Username, err)
	}
	return sess.Token
}

func (e *aclEnv) do(method, path, token, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// requireStatus asserts a status code and returns the recorder for body checks.
func (e *aclEnv) requireStatus(t *testing.T, rec *httptest.ResponseRecorder, want int, what string) *httptest.ResponseRecorder {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("%s = %d, want %d (body=%s)", what, rec.Code, want, truncateBody(rec.Body.String()))
	}
	return rec
}

func truncateBody(s string) string {
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}

// TestSimilarEnforcesItemAccessAndParentalCap covers GET /Items/{id}/Similar: the
// baseline item is caller input and the candidate list is a recommendation feed.
func TestSimilarEnforcesItemAccessAndParentalCap(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)

	rec := e.do(http.MethodGet, "/Items/"+e.grownMovie.ID+"/Similar", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid similar on a library it cannot see")

	rec = e.do(http.MethodGet, "/Items/"+e.grownSeries.ID+"/Similar", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid similar on a series above the cap")

	// Allowed baseline: only accessible, within-cap candidates come back.
	rec = e.do(http.MethodGet, "/Items/"+e.familySeries.ID+"/Similar", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusOK, "kid similar on an allowed series")
	var qr QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil {
		t.Fatalf("decode similar: %v", err)
	}
	for _, it := range qr.Items {
		if it.Id == e.grownSeries.ID || it.Id == e.grownMovie.ID {
			t.Fatalf("similar leaked a restricted title %q", it.Name)
		}
		if it.OfficialRating == "TV-MA" || it.OfficialRating == "R" {
			t.Fatalf("similar leaked a %s title above the cap", it.OfficialRating)
		}
	}

	// The admin keeps the full picture.
	rec = e.do(http.MethodGet, "/Items/"+e.familySeries.ID+"/Similar", e.adminTok, "")
	e.requireStatus(t, rec, http.StatusOK, "admin similar")
}

// TestMovieRecommendationsRespectParentalCap covers GET /Movies/Recommendations.
func TestMovieRecommendationsRespectParentalCap(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)
	// The tween may read every library, so only the cap can keep Grown Show out.
	if _, err := e.st.SetPlayed(e.tween.ID, e.familyEp.ID, true); err != nil {
		t.Fatalf("seed tween played: %v", err)
	}

	rec := e.do(http.MethodGet, "/Movies/Recommendations", e.tweenTok, "")
	e.requireStatus(t, rec, http.StatusOK, "tween recommendations")
	if strings.Contains(rec.Body.String(), "Grown Film") || strings.Contains(rec.Body.String(), "Grown Show") {
		t.Fatalf("recommendations leaked a restricted title: %s", truncateBody(rec.Body.String()))
	}

	adminRec := e.do(http.MethodGet, "/Movies/Recommendations", e.adminTok, "")
	e.requireStatus(t, adminRec, http.StatusOK, "admin recommendations")
}

// TestResumeRespectsParentalCap covers GET /Users/{id}/Items/Resume: a mature
// episode with stored progress must not resurface on a capped profile.
func TestResumeRespectsParentalCap(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)
	if _, err := e.st.SetPlayed(e.tween.ID, e.grownEp.ID, false); err != nil {
		t.Fatalf("seed grown progress: %v", err)
	}
	if _, err := e.st.UpdateProgress(e.tween.ID, e.grownEp.ID, 120*10_000_000, false); err != nil {
		t.Fatalf("seed resume: %v", err)
	}
	if _, err := e.st.UpdateProgress(e.tween.ID, e.familyEp.ID, 60*10_000_000, false); err != nil {
		t.Fatalf("seed family resume: %v", err)
	}

	rec := e.do(http.MethodGet, "/Users/"+e.tween.ID+"/Items/Resume", e.tweenTok, "")
	e.requireStatus(t, rec, http.StatusOK, "tween resume")
	var qr QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil {
		t.Fatalf("decode resume: %v", err)
	}
	for _, it := range qr.Items {
		if it.Id == e.grownEp.ID {
			t.Fatalf("resume leaked the mature episode %q", it.Name)
		}
	}
	if len(qr.Items) == 0 {
		t.Fatal("the allowed resume entry disappeared too")
	}
}

// TestNextUpEnforcesSeriesAccess covers /Shows/{seriesId}/NextUp: the pinned series
// is user input and must pass the same rule as its episodes.
func TestNextUpEnforcesSeriesAccess(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)
	if _, err := e.st.SetPlayed(e.kid.ID, e.grownEp.ID, true); err != nil {
		t.Fatalf("seed grown played: %v", err)
	}
	if _, err := e.st.SetPlayed(e.kid.ID, e.familyEp.ID, true); err != nil {
		t.Fatalf("seed family played: %v", err)
	}
	// A second season each, so NextUp has something to return.
	grownNext := &store.Item{
		ID: store.DeterministicID("episode:Shows/Grown Show/Season 01/S01E02.mkv"), LibraryID: e.showLib,
		ParentID: e.grownSeason.ID, SeriesID: e.grownSeries.ID, SeasonID: e.grownSeason.ID, Kind: "Episode",
		Name: "Grown Second", RelPath: "Shows/Grown Show/Season 01/S01E02.mkv", SeasonNum: 1, EpisodeNum: 2,
		OfficialRating: "TV-MA",
	}
	familyNext := &store.Item{
		ID: store.DeterministicID("episode:Shows/Family Show/Season 01/S01E02.mkv"), LibraryID: e.showLib,
		ParentID: e.familySeason.ID, SeriesID: e.familySeries.ID, SeasonID: e.familySeason.ID, Kind: "Episode",
		Name: "Family Second", RelPath: "Shows/Family Show/Season 01/S01E02.mkv", SeasonNum: 1, EpisodeNum: 2,
		OfficialRating: "TV-PG",
	}
	if err := e.st.UpsertItem(grownNext); err != nil {
		t.Fatalf("upsert grown next: %v", err)
	}
	if err := e.st.UpsertItem(familyNext); err != nil {
		t.Fatalf("upsert family next: %v", err)
	}

	rec := e.do(http.MethodGet, "/Shows/"+e.grownSeries.ID+"/NextUp", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid nextup on a capped series")

	rec = e.do(http.MethodGet, "/Shows/"+e.familySeries.ID+"/NextUp", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusOK, "kid nextup on an allowed series")
	if strings.Contains(rec.Body.String(), "Grown Second") {
		t.Fatalf("nextup leaked a restricted episode: %s", truncateBody(rec.Body.String()))
	}

	// The unscoped endpoint must not surface the mature series either.
	rec = e.do(http.MethodGet, "/Shows/NextUp", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusOK, "kid nextup")
	if strings.Contains(rec.Body.String(), "Grown Second") {
		t.Fatalf("unscoped nextup leaked a restricted episode: %s", truncateBody(rec.Body.String()))
	}
}

// TestPlaylistItemsFilterHiddenEntries covers the playlist read path: a playlist is
// a view over the library, not an ACL bypass.
func TestPlaylistItemsFilterHiddenEntries(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)
	pl, err := e.st.CreatePlaylist(e.kid.ID, "Mixed", []string{e.familyMovie.ID, e.grownMovie.ID, e.familyEp.ID})
	if err != nil {
		t.Fatalf("create playlist: %v", err)
	}

	rec := e.do(http.MethodGet, "/Playlists/"+pl.ID+"/Items", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusOK, "kid playlist items")
	if strings.Contains(rec.Body.String(), "Grown Film") {
		t.Fatalf("playlist leaked a restricted movie: %s", truncateBody(rec.Body.String()))
	}
	var qr QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil {
		t.Fatalf("decode playlist: %v", err)
	}
	if len(qr.Items) == 0 {
		t.Fatal("the allowed playlist entry disappeared too")
	}
}

// TestUpcomingRespectsParentalCap covers GET /Shows/Upcoming.
func TestUpcomingRespectsParentalCap(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)
	air := time.Now().UTC().AddDate(0, 0, 7).Format("2006-01-02")
	if err := e.st.ReplaceUpcomingForSeries(e.grownSeries.ID, e.grownSeries.Name, []store.UpcomingEpisode{
		{SeriesName: e.grownSeries.Name, SeasonNum: 2, EpisodeNum: 1, Name: "Grown Later", AirDate: air},
	}); err != nil {
		t.Fatalf("seed grown upcoming: %v", err)
	}
	if err := e.st.ReplaceUpcomingForSeries(e.familySeries.ID, e.familySeries.Name, []store.UpcomingEpisode{
		{SeriesName: e.familySeries.Name, SeasonNum: 2, EpisodeNum: 1, Name: "Family Later", AirDate: air},
	}); err != nil {
		t.Fatalf("seed family upcoming: %v", err)
	}

	rec := e.do(http.MethodGet, "/Shows/Upcoming", e.tweenTok, "")
	e.requireStatus(t, rec, http.StatusOK, "tween upcoming")
	if strings.Contains(rec.Body.String(), "Grown Later") {
		t.Fatalf("upcoming leaked a mature series: %s", truncateBody(rec.Body.String()))
	}
	if !strings.Contains(rec.Body.String(), "Family Later") {
		t.Fatalf("upcoming dropped the allowed series: %s", truncateBody(rec.Body.String()))
	}
}

// TestAncestorsEnforcesItemAndLibraryAccess covers GET /Items/{id}/Ancestors.
func TestAncestorsEnforcesItemAndLibraryAccess(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)

	rec := e.do(http.MethodGet, "/Items/"+e.grownEp.ID+"/Ancestors", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid ancestors of a capped episode")

	rec = e.do(http.MethodGet, "/Items/"+e.grownMovie.ID+"/Ancestors", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid ancestors of a movie in a hidden library")

	rec = e.do(http.MethodGet, "/Items/"+e.familyEp.ID+"/Ancestors", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusOK, "kid ancestors of an allowed episode")
	if strings.Contains(rec.Body.String(), "Grown Show") {
		t.Fatalf("ancestors leaked a restricted series: %s", truncateBody(rec.Body.String()))
	}

	rec = e.do(http.MethodGet, "/Items/"+e.grownEp.ID+"/Ancestors", e.adminTok, "")
	e.requireStatus(t, rec, http.StatusOK, "admin ancestors")
}

// TestVirtualFoldersHideRestrictedLibraries covers GET /Library/VirtualFolders.
func TestVirtualFoldersHideRestrictedLibraries(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)

	rec := e.do(http.MethodGet, "/Library/VirtualFolders", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusOK, "kid virtual folders")
	if strings.Contains(rec.Body.String(), "Movies") {
		t.Fatalf("virtual folders exposed a hidden library: %s", truncateBody(rec.Body.String()))
	}
	if !strings.Contains(rec.Body.String(), "Shows") {
		t.Fatalf("virtual folders dropped the allowed library: %s", truncateBody(rec.Body.String()))
	}

	rec = e.do(http.MethodGet, "/Library/VirtualFolders", e.adminTok, "")
	e.requireStatus(t, rec, http.StatusOK, "admin virtual folders")
	if !strings.Contains(rec.Body.String(), "Movies") {
		t.Fatalf("admin lost a library: %s", truncateBody(rec.Body.String()))
	}
}

// TestPlayedToggleEnforcesItemAccess covers POST /Users/{id}/PlayedItems/{itemId}.
func TestPlayedToggleEnforcesItemAccess(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)

	rec := e.do(http.MethodPost, "/Users/"+e.kid.ID+"/PlayedItems/"+e.grownMovie.ID, e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid marking a hidden movie played")

	rec = e.do(http.MethodPost, "/Users/"+e.kid.ID+"/PlayedItems/"+e.grownEp.ID, e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid marking a capped episode played")

	// No user_data row may have been written by the denied calls.
	if ud, err := e.st.GetUserData(e.kid.ID, e.grownEp); err != nil || ud.Played {
		t.Fatalf("denied played-toggle still wrote user_data: %+v err=%v", ud, err)
	}

	rec = e.do(http.MethodPost, "/Users/"+e.kid.ID+"/PlayedItems/"+e.familyEp.ID, e.kidTok, "")
	e.requireStatus(t, rec, http.StatusOK, "kid marking an allowed episode played")

	rec = e.do(http.MethodPost, "/Users/"+e.kid.ID+"/PlayedItems/missing-item", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusNotFound, "played toggle on a missing item")
}

// TestFavoriteToggleEnforcesItemAccess covers POST /Users/{id}/FavoriteItems/{itemId}.
func TestFavoriteToggleEnforcesItemAccess(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)

	rec := e.do(http.MethodPost, "/Users/"+e.kid.ID+"/FavoriteItems/"+e.grownMovie.ID, e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid favoriting a hidden movie")

	rec = e.do(http.MethodPost, "/Users/"+e.kid.ID+"/FavoriteItems/"+e.familyEp.ID, e.kidTok, "")
	e.requireStatus(t, rec, http.StatusOK, "kid favoriting an allowed episode")

	rec = e.do(http.MethodPost, "/Users/"+e.kid.ID+"/FavoriteItems/missing-item", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusNotFound, "favorite toggle on a missing item")
}

// TestRemoteSubtitleHandlersEnforceItemAccess covers the search and download routes:
// the download writes a file into the item's folder, so it must be scoped hardest.
func TestRemoteSubtitleHandlersEnforceItemAccess(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)

	rec := e.do(http.MethodGet, "/Items/"+e.grownMovie.ID+"/RemoteSearch/Subtitles/eng", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid remote subtitle search on a hidden movie")

	rec = e.do(http.MethodGet, "/Items/"+e.grownSeries.ID+"/RemoteSearch/Subtitles/eng", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid remote subtitle search on a capped series")

	// The download is refused before any token is decoded: a garbage token would
	// otherwise surface as a 502 and confirm the handler reached the network path.
	rec = e.do(http.MethodPost, "/Items/"+e.grownMovie.ID+"/RemoteSearch/Subtitles/bogus-token", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid remote subtitle download on a hidden movie")

	rec = e.do(http.MethodPost, "/Items/"+e.grownEp.ID+"/RemoteSearch/Subtitles/bogus-token", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusForbidden, "kid remote subtitle download on a capped episode")

	// An allowed item with no IMDb id answers 200 with an empty list, no network hop.
	rec = e.do(http.MethodGet, "/Items/"+e.familyEp.ID+"/RemoteSearch/Subtitles/eng", e.kidTok, "")
	e.requireStatus(t, rec, http.StatusOK, "kid remote subtitle search on an allowed episode")
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("expected an empty subtitle list, got %s", truncateBody(rec.Body.String()))
	}
}

// TestSeriesRatingEditPropagates covers POST /Items/{id}: editing a Series'
// rating must reach the Seasons and Episodes the parental cap reads. Under the
// official 10.10.7 model (digest-pinned probes Q1-Q3) only the numeric level
// propagates and only to UNRATED children: a child with its own direct rating
// keeps it (own-wins, probe Q2), so the own-TV-PG episode stays visible to the
// PG-capped child while the unrated season inherits the new TV-MA level.
func TestSeriesRatingEditPropagates(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)

	// Family Show starts at TV-PG: the child can play it.
	rec := e.do(http.MethodGet, "/Items/"+e.familyEp.ID+"/PlaybackInfo", e.kidTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("precondition: kid PlaybackInfo on a TV-PG episode = %d (body=%s)", rec.Code, truncateBody(rec.Body.String()))
	}

	rec = e.do(http.MethodPost, "/Items/"+e.familySeries.ID, e.adminTok, `{"OfficialRating":"TV-MA"}`)
	e.requireStatus(t, rec, http.StatusNoContent, "admin editing the series rating")

	// The unrated Season inherits the new level, so a PG-capped query sees it no more.
	got, total, err := e.st.QueryItems(store.ItemFilter{
		SeriesID:          e.familySeries.ID,
		IncludeKinds:      []string{"Season"},
		MaxParentalRating: store.RatingLevel("PG"),
		Limit:             10,
	})
	if err != nil {
		t.Fatalf("query Season under the PG cap: %v", err)
	}
	if total != 0 || len(got) != 0 {
		t.Fatalf("re-rated unrated Season still passes the PG cap: %d rows", len(got))
	}

	// Own-wins (probe Q2): the episode carries its OWN direct TV-PG rating, so
	// it keeps its own level and remains visible to the PG-capped child even
	// though the series was re-rated TV-MA. The rating string is never copied
	// onto it either (direct-only, probe Q1).
	got, total, err = e.st.QueryItems(store.ItemFilter{
		SeriesID:          e.familySeries.ID,
		IncludeKinds:      []string{"Episode"},
		MaxParentalRating: store.RatingLevel("PG"),
		Limit:             10,
	})
	if err != nil {
		t.Fatalf("query Episode under the PG cap: %v", err)
	}
	if total != 1 || len(got) != 1 || got[0].ID != e.familyEp.ID {
		t.Fatalf("own-wins violated: PG-capped episode query returned %d rows (total %d), want only the own-TV-PG episode", len(got), total)
	}
	if got[0].OfficialRating != "TV-PG" {
		t.Fatalf("own episode rating rewritten to %q, want its direct TV-PG", got[0].OfficialRating)
	}

	// The child keeps access to the own-rated episode (canAccessItem is
	// own-wins with series fallback; the official detail-GET 404 for this
	// shape is an accepted, unproven-mechanism divergence - probe S3).
	rec = e.do(http.MethodGet, "/Items/"+e.familyEp.ID+"/PlaybackInfo", e.kidTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("kid lost the own-TV-PG episode after the series re-rate: %d (body=%s)", rec.Code, truncateBody(rec.Body.String()))
	}
}

// TestAudioStreamSkipsGzip pins that theme/audio streams are never re-compressed.
func TestAudioStreamSkipsGzip(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)

	req := httptest.NewRequest(http.MethodGet, "/Audio/"+e.themeSong.ID+"/stream", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("X-Emby-Token", e.adminTok)
	if compressibleRequest(req) {
		t.Fatalf("/audio/ requests must not be gzip-wrapped: %v", gzipSkippedPathFragments)
	}

	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("audio stream = %d (body=%s)", rec.Code, truncateBody(rec.Body.String()))
	}
	if enc := rec.Header().Get("Content-Encoding"); strings.Contains(strings.ToLower(enc), "gzip") {
		t.Fatalf("audio stream was gzip-encoded (Content-Encoding=%q)", enc)
	}
	if rec.Body.String() != "ID3AUDIO_THEME_PAYLOAD" {
		t.Fatalf("audio body was rewritten: %q", rec.Body.String())
	}
}

// TestWSSessionsSnapshotUsesSessionOwner pins that each pushed session row carries
// its own user and a NowPlayingItem for whoever is actually streaming.
func TestWSSessionsSnapshotUsesSessionOwner(t *testing.T) {
	t.Parallel()
	e := newACLEnv(t)
	e.h.active.Update(ActiveStream{
		SessionKey:    e.kidTok,
		UserID:        e.kid.ID,
		Username:      e.kid.Username,
		Client:        "ACL",
		Device:        "KidBox",
		ItemID:        e.familyEp.ID,
		ItemName:      e.familyEp.Name,
		PositionTicks: p17Ticks(42 * 10_000_000),
		RuntimeTicks:  e.familyEp.RuntimeTicks,
	})

	snapshot := e.h.wsSessionsSnapshot(e.admin.ID, true)
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	var rows []SessionInfoDto
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("snapshot was empty")
	}

	var kidRow *SessionInfoDto
	for i := range rows {
		if rows[i].UserId == e.kid.ID {
			kidRow = &rows[i]
		}
		if rows[i].UserId == e.admin.ID && rows[i].Id == e.kidTok[:32] {
			t.Fatalf("the kid's session was reported as the calling admin's")
		}
	}
	if kidRow == nil {
		t.Fatalf("no row carried the kid's user id: %s", truncateBody(string(raw)))
	}
	if kidRow.UserName != e.kid.Username {
		t.Fatalf("kid row carries user %q, want %q", kidRow.UserName, e.kid.Username)
	}
	if kidRow.NowPlayingItem == nil || kidRow.NowPlayingItem.Id != e.familyEp.ID {
		t.Fatalf("kid row has no NowPlayingItem: %s", truncateBody(string(raw)))
	}
	if kidRow.PlayState == nil || p17TicksValue(kidRow.PlayState.PositionTicks) != 42*10_000_000 {
		t.Fatalf("kid row has no PlayState: %s", truncateBody(string(raw)))
	}
}
