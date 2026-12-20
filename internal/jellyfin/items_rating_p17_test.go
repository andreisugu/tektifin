package jellyfin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// ratingP17Fixture mirrors the official 10.10.7 rating-probe library shape
// (/tmp/p17-rating-probe-evidence/README.md): a TV-14 series whose children
// mostly carry no own rating, one own-lower-rated episode (the probe Q2
// own-wins shape), an unrated control series, a series whose rating string is
// unrecognized by the local RatingLevel scale (direct rating present, level 0),
// and a directly-rated control movie.
type ratingP17Fixture struct {
	h     *Handler
	st    *store.Store
	token string

	probeSeriesID string
	probeSeasonID string
	rpe1ID        string // unrated, inherits TV-14
	rpe2ID        string // own TV-PG (own-wins)
	rpe3ID        string // unrated, inherits TV-14
	rpe4ID        string // unrated, inherits TV-14
	plainSeriesID string // unrated control series
	plainEpID     string // unrated control episode
	oddSeriesID   string // own rating "XYZ": direct present, level 0
	oddEpID       string
	movieID       string // control movie PG-13
}

// setupRatingP17Test builds the fixture with the scanner's natural upsert
// order (series row first, then season/episodes) plus the propagation call the
// scanner makes after applying tvshow.nfo.
func setupRatingP17Test(t *testing.T) *ratingP17Fixture {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()

	cfg := config.DefaultConfig()
	dav, err := storage.NewClient("http://127.0.0.1:1/Media", "u", "p", "http://127.0.0.1:1", "0123456789abcdef0123456789abcdef", 0)
	if err != nil {
		t.Fatal(err)
	}
	fetcher := metadata.NewFetcher(t.TempDir(), nil)
	h := NewHandler(cfg, st, dav, fetcher, nil, serverID)
	t.Cleanup(h.Close)

	adminUser, _ := st.CreateUser("admin", "secret123", true, "auto")
	adminSession, _ := st.CreateSession(adminUser.ID, "TestClient", "TestDevice", "tid", "1.0", false, "")

	showsLib := store.DeterministicID("library:RatingShows")
	moviesLib := store.DeterministicID("library:RatingMovies")
	if err := st.SyncLibraries([]store.Library{
		{ID: showsLib, Name: "RatingShows", CollectionType: "tvshows", Prefix: "RatingShows"},
		{ID: moviesLib, Name: "RatingMovies", CollectionType: "movies", Prefix: "RatingMovies"},
	}); err != nil {
		t.Fatal(err)
	}

	f := &ratingP17Fixture{h: h, st: st, token: adminSession.Token}
	upsert := func(it *store.Item) {
		t.Helper()
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Name, err)
		}
	}

	// --- Rating Probe Show: TV-14 series, three unrated episodes + one own-TV-PG.
	f.probeSeriesID = store.DeterministicID("series:RatingShows/Probe")
	f.probeSeasonID = store.DeterministicID("season:RatingShows/Probe:S1")
	upsert(&store.Item{ID: f.probeSeriesID, LibraryID: showsLib, ParentID: showsLib, Kind: "Series", Name: "Rating Probe Show", OfficialRating: "TV-14"})
	upsert(&store.Item{ID: f.probeSeasonID, LibraryID: showsLib, ParentID: f.probeSeriesID, SeriesID: f.probeSeriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1})
	ep := func(id, name string, num int, rating string) {
		upsert(&store.Item{
			ID: id, LibraryID: showsLib, ParentID: f.probeSeasonID, SeriesID: f.probeSeriesID, SeasonID: f.probeSeasonID,
			Kind: "Episode", Name: name, SeasonNum: 1, EpisodeNum: num, OfficialRating: rating,
		})
	}
	f.rpe1ID = store.DeterministicID("episode:RatingShows/Probe/S01E01.mkv")
	f.rpe2ID = store.DeterministicID("episode:RatingShows/Probe/S01E02.mkv")
	f.rpe3ID = store.DeterministicID("episode:RatingShows/Probe/S01E03.mkv")
	f.rpe4ID = store.DeterministicID("episode:RatingShows/Probe/S01E04.mkv")
	ep(f.rpe1ID, "RPE1", 1, "")
	ep(f.rpe2ID, "RPE2", 2, "TV-PG")
	ep(f.rpe3ID, "RPE3", 3, "")
	ep(f.rpe4ID, "RPE4", 4, "")
	// The scanner's post-tvshow.nfo propagation call (level-only since P17).
	if err := st.PropagateSeriesParentalRating(f.probeSeriesID, "TV-14"); err != nil {
		t.Fatal(err)
	}

	// --- Plain Show: fully unrated control series.
	f.plainSeriesID = store.DeterministicID("series:RatingShows/Plain")
	plainSeasonID := store.DeterministicID("season:RatingShows/Plain:S1")
	upsert(&store.Item{ID: f.plainSeriesID, LibraryID: showsLib, ParentID: showsLib, Kind: "Series", Name: "Plain Show"})
	upsert(&store.Item{ID: plainSeasonID, LibraryID: showsLib, ParentID: f.plainSeriesID, SeriesID: f.plainSeriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1})
	f.plainEpID = store.DeterministicID("episode:RatingShows/Plain/S01E01.mkv")
	upsert(&store.Item{
		ID: f.plainEpID, LibraryID: showsLib, ParentID: plainSeasonID, SeriesID: f.plainSeriesID, SeasonID: plainSeasonID,
		Kind: "Episode", Name: "PLE1", SeasonNum: 1, EpisodeNum: 1,
	})

	// --- Odd Show: own rating string the local scale does not recognize, so the
	// direct rating is present while parental_level stays 0. This is what makes
	// the isPlayed post-filter activator nuance observable on Series queries.
	f.oddSeriesID = store.DeterministicID("series:RatingShows/Odd")
	oddSeasonID := store.DeterministicID("season:RatingShows/Odd:S1")
	upsert(&store.Item{ID: f.oddSeriesID, LibraryID: showsLib, ParentID: showsLib, Kind: "Series", Name: "Odd Show", OfficialRating: "XYZ"})
	upsert(&store.Item{ID: oddSeasonID, LibraryID: showsLib, ParentID: f.oddSeriesID, SeriesID: f.oddSeriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1})
	f.oddEpID = store.DeterministicID("episode:RatingShows/Odd/S01E01.mkv")
	upsert(&store.Item{
		ID: f.oddEpID, LibraryID: showsLib, ParentID: oddSeasonID, SeriesID: f.oddSeriesID, SeasonID: oddSeasonID,
		Kind: "Episode", Name: "OLE1", SeasonNum: 1, EpisodeNum: 1,
	})

	// --- Control movie with a direct rating.
	f.movieID = store.DeterministicID("movie:RatingMovies/Probe Movie")
	upsert(&store.Item{ID: f.movieID, LibraryID: moviesLib, ParentID: moviesLib, Kind: "Movie", Name: "Rating Probe Movie", OfficialRating: "PG-13"})

	return f
}

// getItemsRawMapsP17 issues an authenticated GET /Items and returns the raw
// item objects so key PRESENCE (not just value) can be asserted — the official
// probe Q1 verdict is that unset OfficialRating keys are absent, not null.
func getItemsRawMapsP17(t *testing.T, h *Handler, token, rawQuery string) (int, []map[string]any) {
	t.Helper()
	url := "/Items"
	if rawQuery != "" {
		url += "?" + rawQuery
	}
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Emby-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return rec.Code, nil
	}
	var body struct {
		Items []map[string]any `json:"Items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET %s: unmarshal: %v", url, err)
	}
	return rec.Code, body.Items
}

// TestRatingP17ChildDTPOmitsOfficialRating pins probe Q1/S5: after propagation
// stopped copying official_rating onto children, child DTOs OMIT the
// OfficialRating key entirely (BaseItemDto.OfficialRating is omitempty) while
// directly-rated items carry their own value.
func TestRatingP17ChildDTPOmitsOfficialRating(t *testing.T) {
	f := setupRatingP17Test(t)

	code, items := getItemsRawMapsP17(t, f.h, f.token, "includeItemTypes=Episode&recursive=true")
	if code != http.StatusOK {
		t.Fatalf("episode list = %d", code)
	}
	byName := map[string]map[string]any{}
	for _, it := range items {
		name, _ := it["Name"].(string)
		byName[name] = it
	}
	for _, name := range []string{"RPE1", "RPE3", "RPE4", "PLE1", "OLE1"} {
		it, ok := byName[name]
		if !ok {
			t.Fatalf("episode %s missing from list", name)
		}
		if _, present := it["OfficialRating"]; present {
			t.Fatalf("unrated episode %s emitted OfficialRating=%v, want key absent (probe Q1)", name, it["OfficialRating"])
		}
	}
	if it := byName["RPE2"]; it == nil {
		t.Fatal("own-rated episode RPE2 missing from list")
	} else if v, present := it["OfficialRating"]; !present || v != "TV-PG" {
		t.Fatalf("own-rated episode RPE2 OfficialRating = %v (present=%v), want \"TV-PG\"", v, present)
	}

	code, items = getItemsRawMapsP17(t, f.h, f.token, "includeItemTypes=Series&recursive=true")
	if code != http.StatusOK {
		t.Fatalf("series list = %d", code)
	}
	seriesByName := map[string]map[string]any{}
	for _, it := range items {
		name, _ := it["Name"].(string)
		seriesByName[name] = it
	}
	if v, present := seriesByName["Rating Probe Show"]["OfficialRating"]; !present || v != "TV-14" {
		t.Fatalf("rated series OfficialRating = %v (present=%v), want \"TV-14\"", v, present)
	}
	if _, present := seriesByName["Plain Show"]["OfficialRating"]; present {
		t.Fatal("unrated series emitted an OfficialRating key, want absent")
	}

	code, items = getItemsRawMapsP17(t, f.h, f.token, "includeItemTypes=Movie&recursive=true")
	if code != http.StatusOK {
		t.Fatalf("movie list = %d", code)
	}
	if len(items) != 1 {
		t.Fatalf("movie list = %d items, want 1", len(items))
	}
	if v, present := items[0]["OfficialRating"]; !present || v != "PG-13" {
		t.Fatalf("control movie OfficialRating = %v (present=%v), want \"PG-13\"", v, present)
	}
}
