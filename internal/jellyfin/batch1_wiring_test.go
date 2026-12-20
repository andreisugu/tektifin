package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/store"
)

// batch1Fixture is the small library Batch 1A (internal/store) and Batch 1B
// (internal/jellyfin) are glued together against: two movies with distinct
// genres/studios/tags/ratings, one series and one episode.
type batch1Fixture struct {
	h         *Handler
	st        *store.Store
	admin     *store.User
	kid       *store.User
	adminTok  string
	kidTok    string
	libMovies string
	libShows  string
	movie1    string
	movie2    string
	series    string
	episode   string
}

func newBatch1Fixture(t *testing.T) *batch1Fixture {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(config.DefaultConfig(), st, nil, metadata.NewFetcher(t.TempDir(), nil), nil, serverID)

	f := &batch1Fixture{h: h, st: st}
	f.admin, err = st.CreateUser("parent", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	f.kid, err = st.CreateUser("kid", "secret456", false, "auto")
	if err != nil {
		t.Fatalf("create kid: %v", err)
	}

	f.libMovies = store.DeterministicID("library:Movies")
	f.libShows = store.DeterministicID("library:Shows")
	if err := st.SyncLibraries([]store.Library{
		{ID: f.libMovies, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: f.libShows, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	// The kid only sees Shows, which is what the library ACL assertions rely on.
	if err := st.UpdateUserPermissions(f.kid.ID, []string{f.libShows}, 0); err != nil {
		t.Fatalf("restrict kid libraries: %v", err)
	}
	f.kid, err = st.GetUserByID(f.kid.ID)
	if err != nil {
		t.Fatalf("reload kid: %v", err)
	}

	f.movie1 = store.DeterministicID("movie:Movies/Alpha/Alpha.mkv")
	f.movie2 = store.DeterministicID("movie:Movies/Zulu/Zulu.mkv")
	f.series = store.DeterministicID("series:Shows/Show")
	f.episode = store.DeterministicID("episode:Shows/Show/S01E01.mkv")
	_ = st.UpsertItem(&store.Item{
		ID: f.movie1, LibraryID: f.libMovies, ParentID: f.libMovies, Kind: "Movie", Name: "Alpha",
		RelPath: "Movies/Alpha/Alpha.mkv", Container: "mkv", SizeBytes: 1000, Year: 2020,
		Genres: []string{"Action", "Sci-Fi"}, Studios: []string{"Warner"}, Tags: []string{"imax"},
		OfficialRating: "PG-13",
	})
	_ = st.UpsertItem(&store.Item{
		ID: f.movie2, LibraryID: f.libMovies, ParentID: f.libMovies, Kind: "Movie", Name: "Zulu",
		RelPath: "Movies/Zulu/Zulu.mkv", Container: "mkv", SizeBytes: 1000, Year: 2021,
		Genres: []string{"Drama"}, Studios: []string{"A24"}, OfficialRating: "R",
	})
	_ = st.UpsertItem(&store.Item{
		ID: f.series, LibraryID: f.libShows, ParentID: f.libShows, Kind: "Series", Name: "Show",
		Genres: []string{"Action"}, Studios: []string{"HBO"}, OfficialRating: "TV-14",
	})
	_ = st.UpsertItem(&store.Item{
		ID: f.episode, LibraryID: f.libShows, ParentID: f.series, SeriesID: f.series, Kind: "Episode",
		Name: "Pilot", RelPath: "Shows/Show/S01E01.mkv", Container: "mkv", SeasonNum: 1, EpisodeNum: 1,
		Genres: []string{"Action"}, Studios: []string{"HBO"},
	})

	f.adminTok = f.session(t, f.admin)
	f.kidTok = f.session(t, f.kid)
	return f
}

func (f *batch1Fixture) session(t *testing.T, u *store.User) string {
	t.Helper()
	sess, err := f.st.CreateSession(u.ID, "Test", "TestDevice", "dev-"+u.ID[:8], "1.0", false, "")
	if err != nil {
		t.Fatalf("create session for %s: %v", u.Username, err)
	}
	return sess.Token
}

func (f *batch1Fixture) do(method, path, token, body string) *httptest.ResponseRecorder {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, path, nil)
	} else {
		r = httptest.NewRequest(method, path, bytes.NewBufferString(body))
	}
	if token != "" {
		r.Header.Set("X-Emby-Token", token)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, r)
	return rec
}

func (f *batch1Fixture) query(t *testing.T, path string) QueryResult {
	t.Helper()
	rec := f.do(http.MethodGet, path, f.adminTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	var qr QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil {
		t.Fatalf("decode %s: %v (%s)", path, err, rec.Body.String())
	}
	return qr
}

func itemIDs(qr QueryResult) []string {
	ids := make([]string, 0, len(qr.Items))
	for _, it := range qr.Items {
		ids = append(ids, it.Id)
	}
	return ids
}

// TestBatch1UserDataPost covers P0-1: both POST shapes persist playback state,
// the state survives a follow-up GET, and the library ACL is enforced.
func TestBatch1UserDataPost(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	usersPath := "/Users/" + f.admin.ID + "/Items/" + f.movie1 + "/UserData"

	body := `{"PlaybackPositionTicks":1234560000,"Played":true,"IsFavorite":true,"PlayCount":2,"LastPlayedDate":"2026-01-02T03:04:05Z"}`
	rec := f.do(http.MethodPost, "/UserItems/"+f.movie1+"/UserData", f.adminTok, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /UserItems/{id}/UserData: %d %s", rec.Code, rec.Body.String())
	}
	var dto UserItemDataDto
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatalf("decode userdata: %v", err)
	}
	if dto.PlaybackPositionTicks != 1234560000 || !dto.Played || !dto.IsFavorite || dto.PlayCount != 2 {
		t.Fatalf("userdata not persisted: %+v", dto)
	}
	if dto.LastPlayedDate == nil || !strings.HasPrefix(*dto.LastPlayedDate, "2026-01-02T03:04:05") {
		t.Fatalf("LastPlayedDate not parsed: %+v", dto.LastPlayedDate)
	}

	// Persistence across a subsequent GET through the read route.
	rec = f.do(http.MethodGet, "/UserItems/"+f.movie1+"/UserData", f.adminTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /UserItems/{id}/UserData: %d %s", rec.Code, rec.Body.String())
	}
	var readUserData UserItemDataDto
	if err := json.Unmarshal(rec.Body.Bytes(), &readUserData); err != nil {
		t.Fatalf("decode userdata read: %v", err)
	}
	if readUserData.PlaybackPositionTicks != 1234560000 || !readUserData.Played || readUserData.PlayCount != 2 || !readUserData.IsFavorite {
		t.Fatalf("state did not persist: %+v", readUserData)
	}

	// 5-segment shape with partial fields leaves untouched values alone.
	rec = f.do(http.MethodPost, usersPath, f.adminTok, `{"IsFavorite":false,"Played":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /Users/{uid}/Items/{id}/UserData: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatalf("decode userdata 5-seg: %v", err)
	}
	if dto.IsFavorite || dto.Played {
		t.Fatalf("expected favorite/played cleared: %+v", dto)
	}
	if dto.PlaybackPositionTicks != 1234560000 || dto.PlayCount != 2 {
		t.Fatalf("partial update clobbered untouched fields: %+v", dto)
	}

	// Unknown item -> 404, foreign library -> 403.
	if rec = f.do(http.MethodPost, "/UserItems/deadbeefdeadbeefdeadbeefdeadbeef/UserData", f.adminTok, `{"Played":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing item, got %d", rec.Code)
	}
	if rec = f.do(http.MethodPost, "/UserItems/"+f.movie1+"/UserData", f.kidTok, `{"Played":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for a Movie outside the kid's libraries, got %d", rec.Code)
	}
	if rec = f.do(http.MethodPost, usersPath, f.kidTok, `{"Played":true}`); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for updating another user's data, got %d", rec.Code)
	}
	// The kid may still update an item inside an allowed library.
	if rec = f.do(http.MethodPost, "/UserItems/"+f.series+"/UserData", f.kidTok, `{"Played":true}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for an allowed library, got %d %s", rec.Code, rec.Body.String())
	}
}

// TestBatch1GenreIDFilter covers P0-3: genreIds must filter, and an
// unresolvable genreIds must never fall back to the unfiltered library.
func TestBatch1GenreIDFilter(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	actionID := store.DeterministicID("genre:action")
	dramaID := store.DeterministicID("genre:drama")
	base := "/Users/" + f.admin.ID + "/Items?includeItemTypes=Movie"

	qr := f.query(t, base+"&genreIds="+actionID)
	if ids := itemIDs(qr); len(ids) != 1 || ids[0] != f.movie1 {
		t.Fatalf("genreIds=Action returned %v", ids)
	}
	if qr.TotalRecordCount != 1 {
		t.Fatalf("expected TotalRecordCount 1, got %d", qr.TotalRecordCount)
	}

	// Pipe-separated IDs resolve per token, unknown tokens are dropped.
	qr = f.query(t, base+"&genreIds="+dramaID+"|deadbeefdeadbeefdeadbeefdeadbeef")
	if ids := itemIDs(qr); len(ids) != 1 || ids[0] != f.movie2 {
		t.Fatalf("genreIds=Drama|bogus returned %v", ids)
	}

	// The P0-3 bug: an unknown genre card used to return the whole library.
	qr = f.query(t, base+"&genreIds=deadbeefdeadbeefdeadbeefdeadbeef")
	if len(qr.Items) != 0 || qr.TotalRecordCount != 0 {
		t.Fatalf("unknown genreIds must return an empty page, got %d items (total %d)", len(qr.Items), qr.TotalRecordCount)
	}

	// Explicit names still work alongside IDs, and never short-circuit to empty.
	qr = f.query(t, base+"&genres=Action|Sci-Fi")
	if ids := itemIDs(qr); len(ids) != 1 || ids[0] != f.movie1 {
		t.Fatalf("genres=Action|Sci-Fi returned %v", ids)
	}
	qr = f.query(t, base+"&genres=Action,Drama")
	if len(qr.Items) != 2 {
		t.Fatalf("genres=Action,Drama returned %d items", len(qr.Items))
	}
	qr = f.query(t, base+"&genreIds=deadbeefdeadbeefdeadbeefdeadbeef&genres=Drama")
	if ids := itemIDs(qr); len(ids) != 1 || ids[0] != f.movie2 {
		t.Fatalf("unknown genreIds plus explicit name returned %v", ids)
	}
}

// TestBatch1StudioTagsRatingsExcludes covers the remaining P1-12 filters.
func TestBatch1StudioTagsRatingsExcludes(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	base := "/Users/" + f.admin.ID + "/Items?includeItemTypes=Movie"
	warnerID := store.DeterministicID("studio:warner")

	qr := f.query(t, base+"&studioIds="+warnerID)
	if ids := itemIDs(qr); len(ids) != 1 || ids[0] != f.movie1 {
		t.Fatalf("studioIds=Warner returned %v", ids)
	}
	qr = f.query(t, base+"&studioIds=deadbeefdeadbeefdeadbeefdeadbeef")
	if len(qr.Items) != 0 {
		t.Fatalf("unknown studioIds must return an empty page, got %v", itemIDs(qr))
	}
	qr = f.query(t, base+"&studios=A24")
	if ids := itemIDs(qr); len(ids) != 1 || ids[0] != f.movie2 {
		t.Fatalf("studios=A24 returned %v", ids)
	}

	qr = f.query(t, base+"&tags=imax")
	if ids := itemIDs(qr); len(ids) != 1 || ids[0] != f.movie1 {
		t.Fatalf("tags=imax returned %v", ids)
	}
	qr = f.query(t, base+"&officialRatings=PG-13|R")
	if len(qr.Items) != 2 {
		t.Fatalf("officialRatings=PG-13|R returned %v", itemIDs(qr))
	}

	// excludeItemIds drops the item; excludeItemTypes drops the whole kind.
	qr = f.query(t, base+"&excludeItemIds="+f.movie1)
	if ids := itemIDs(qr); len(ids) != 1 || ids[0] != f.movie2 {
		t.Fatalf("excludeItemIds returned %v", ids)
	}
	qr = f.query(t, "/Users/"+f.admin.ID+"/Items?recursive=true&excludeItemTypes=Episode")
	for _, it := range qr.Items {
		if it.Type == "Episode" {
			t.Fatalf("excludeItemTypes=Episode leaked %s", it.Id)
		}
	}
	if len(qr.Items) == 0 {
		t.Fatal("excludeItemTypes=Episode unexpectedly emptied the library")
	}
}

// TestBatch1TotalCountAndSort covers enableTotalRecordCount=false and sortBy.
func TestBatch1TotalCountAndSort(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	base := "/Users/" + f.admin.ID + "/Items?includeItemTypes=Movie"

	qr := f.query(t, base)
	if qr.TotalRecordCount != 2 {
		t.Fatalf("expected TotalRecordCount 2, got %d", qr.TotalRecordCount)
	}
	// Jellyfin reports TotalRecordCount = len(items) when the count is disabled.
	qr = f.query(t, base+"&enableTotalRecordCount=false&limit=1")
	if len(qr.Items) != 1 {
		t.Fatalf("expected a single paged item, got %d", len(qr.Items))
	}
	if qr.TotalRecordCount != len(qr.Items) {
		t.Fatalf("enableTotalRecordCount=false must report %d, got %d", len(qr.Items), qr.TotalRecordCount)
	}

	// sortBy wiring: the HTTP order must match the store order for the same filter.
	qr = f.query(t, base+"&sortBy=DateLastContentAdded&sortOrder=Descending")
	if len(qr.Items) != 2 {
		t.Fatalf("expected 2 sorted items, got %d", len(qr.Items))
	}
	want, _, err := f.st.QueryItems(store.ItemFilter{
		UserID: f.admin.ID, IncludeKinds: []string{"Movie"}, SortBy: "DateLastContentAdded",
		SortOrder: "Descending", Limit: 100, AllowedLibraryIDs: f.admin.EnabledLibraries,
	})
	if err != nil {
		t.Fatalf("store query: %v", err)
	}
	got := itemIDs(qr)
	for i, it := range want {
		if got[i] != it.ID {
			t.Fatalf("sortBy=DateLastContentAdded order mismatch: http=%v store=%v", got, func() []string {
				out := make([]string, 0, len(want))
				for _, w := range want {
					out = append(out, w.ID)
				}
				return out
			}())
		}
	}

	// Paging is honoured alongside the sort.
	qr = f.query(t, base+"&sortBy=DateLastContentAdded&sortOrder=Descending&startIndex=1&limit=1")
	if len(qr.Items) != 1 || qr.StartIndex != 1 {
		t.Fatalf("paged sort returned %d items with StartIndex %d", len(qr.Items), qr.StartIndex)
	}
}

// TestBatch1BoxSetCount covers P0-6: /Items/Counts must report real collections.
func TestBatch1BoxSetCount(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)

	rec := f.do(http.MethodGet, "/Items/Counts", f.adminTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Items/Counts: %d %s", rec.Code, rec.Body.String())
	}
	var counts map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &counts); err != nil {
		t.Fatalf("decode counts: %v", err)
	}
	if n, _ := counts["BoxSetCount"].(float64); n != 0 {
		t.Fatalf("expected BoxSetCount 0 before any collection, got %v", counts["BoxSetCount"])
	}

	rec = f.do(http.MethodPost, "/Collections?Name=Duo&Ids="+f.movie1+","+f.movie2, f.adminTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /Collections: %d %s", rec.Code, rec.Body.String())
	}

	rec = f.do(http.MethodGet, "/Items/Counts", f.adminTok, "")
	var after map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode counts: %v", err)
	}
	if n, _ := after["BoxSetCount"].(float64); n != 1 {
		t.Fatalf("expected BoxSetCount 1 after creating a collection, got %v", after["BoxSetCount"])
	}
	if n, _ := after["MovieCount"].(float64); n != 2 {
		t.Fatalf("expected MovieCount 2, got %v", after["MovieCount"])
	}
}

// TestBatch1PlaylistUpdateAndMove covers P1-14: rename/overview and reorder.
func TestBatch1PlaylistUpdateAndMove(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)

	rec := f.do(http.MethodPost, "/Playlists?Name=Favorites&Ids="+f.movie1+","+f.movie2, f.adminTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /Playlists: %d %s", rec.Code, rec.Body.String())
	}
	var created struct{ Id string }
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Id == "" {
		t.Fatalf("decode playlist id: %v (%s)", err, rec.Body.String())
	}
	playlistID := created.Id

	rec = f.do(http.MethodPost, "/Playlists/"+playlistID, f.adminTok, `{"Name":"Rewatch","Overview":"Weekend queue"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /Playlists/{id}: %d %s", rec.Code, rec.Body.String())
	}
	pl, err := f.st.GetPlaylist(playlistID)
	if err != nil {
		t.Fatalf("reload playlist: %v", err)
	}
	if pl.Name != "Rewatch" || pl.Overview != "" {
		t.Fatalf("playlist not updated per official UpdatePlaylistDto: %+v", pl)
	}

	// Reorder: move the second entry to the front.
	rec = f.do(http.MethodPost, "/Playlists/"+playlistID+"/Items/"+f.movie2+"/Move/0", f.adminTok, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /Playlists/{id}/Items/{itemId}/Move/{newIndex}: %d %s", rec.Code, rec.Body.String())
	}
	qr := f.query(t, "/Playlists/"+playlistID+"/Items")
	if ids := itemIDs(qr); len(ids) != 2 || ids[0] != f.movie2 || ids[1] != f.movie1 {
		t.Fatalf("move did not reorder: %v", ids)
	}

	// Bad index -> 400, unknown playlist -> 404, foreign owner -> 403.
	if rec = f.do(http.MethodPost, "/Playlists/"+playlistID+"/Items/"+f.movie1+"/Move/abc", f.adminTok, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a non-numeric index, got %d", rec.Code)
	}
	if rec = f.do(http.MethodPost, "/Playlists/deadbeefdeadbeefdeadbeefdeadbeef", f.adminTok, `{"Name":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for a missing playlist, got %d", rec.Code)
	}
	if rec = f.do(http.MethodPost, "/Playlists/"+playlistID, f.kidTok, `{"Name":"Hijacked"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for an invisible private playlist, got %d", rec.Code)
	}
	if rec = f.do(http.MethodPost, "/Playlists/"+playlistID+"/Items/"+f.movie1+"/Move/0", f.kidTok, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for move on an invisible private playlist, got %d", rec.Code)
	}
}
