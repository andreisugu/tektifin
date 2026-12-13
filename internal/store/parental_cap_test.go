package store

// The four "feed" queries below are reached from browse endpoints where the item
// ids come from the caller or from history, so each one has to honour the parental
// cap in SQL rather than trusting the handler to filter afterwards.

import (
	"testing"
	"time"
)

// capFixture is one library holding a PG and an R title that share every facet, so
// only the parental filter can tell them apart.
type capFixture struct {
	st     *Store
	userID string
	libID  string
	pgID   string
	rID    string
	pgEp   string
	rEp    string
	pgSer  string
	rSer   string
}

func newCapFixture(t *testing.T) *capFixture {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	u, err := st.CreateUser("capped", "secret123", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	libID := DeterministicID("library:Shows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	f := &capFixture{st: st, userID: u.ID, libID: libID}
	mk := func(it *Item) {
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Name, err)
		}
	}
	shared := []string{"Drama"}
	studio := []string{"Shared"}

	f.pgSer = DeterministicID("series:Shows/PG Show")
	f.rSer = DeterministicID("series:Shows/R Show")
	mk(&Item{ID: f.pgSer, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "PG Show",
		OfficialRating: "TV-PG", Genres: shared, Studios: studio, Year: 2020, Rating: 7})
	mk(&Item{ID: f.rSer, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "R Show",
		OfficialRating: "TV-MA", Genres: shared, Studios: studio, Year: 2020, Rating: 9})

	pgSeason := DeterministicID("season:Shows/PG Show:S1")
	rSeason := DeterministicID("season:Shows/R Show:S1")
	mk(&Item{ID: pgSeason, LibraryID: libID, ParentID: f.pgSer, SeriesID: f.pgSer, Kind: "Season",
		Name: "Season 1", SeasonNum: 1, OfficialRating: "TV-PG"})
	mk(&Item{ID: rSeason, LibraryID: libID, ParentID: f.rSer, SeriesID: f.rSer, Kind: "Season",
		Name: "Season 1", SeasonNum: 1, OfficialRating: "TV-MA"})

	f.pgEp = DeterministicID("episode:Shows/PG Show/S01E01.mkv")
	f.rEp = DeterministicID("episode:Shows/R Show/S01E01.mkv")
	mk(&Item{ID: f.pgEp, LibraryID: libID, ParentID: pgSeason, SeriesID: f.pgSer, SeasonID: pgSeason,
		Kind: "Episode", Name: "PG Pilot", RelPath: "Shows/PG Show/S01E01.mkv", SeasonNum: 1, EpisodeNum: 1,
		OfficialRating: "TV-PG", RuntimeTicks: 1500 * 10_000_000})
	mk(&Item{ID: f.rEp, LibraryID: libID, ParentID: rSeason, SeriesID: f.rSer, SeasonID: rSeason,
		Kind: "Episode", Name: "R Pilot", RelPath: "Shows/R Show/S01E01.mkv", SeasonNum: 1, EpisodeNum: 1,
		OfficialRating: "TV-MA", RuntimeTicks: 1500 * 10_000_000})
	// A next episode each, so NextUp has a candidate.
	mk(&Item{ID: DeterministicID("episode:Shows/PG Show/S01E02.mkv"), LibraryID: libID, ParentID: pgSeason,
		SeriesID: f.pgSer, SeasonID: pgSeason, Kind: "Episode", Name: "PG Second",
		RelPath: "Shows/PG Show/S01E02.mkv", SeasonNum: 1, EpisodeNum: 2, OfficialRating: "TV-PG"})
	mk(&Item{ID: DeterministicID("episode:Shows/R Show/S01E02.mkv"), LibraryID: libID, ParentID: rSeason,
		SeriesID: f.rSer, SeasonID: rSeason, Kind: "Episode", Name: "R Second",
		RelPath: "Shows/R Show/S01E02.mkv", SeasonNum: 1, EpisodeNum: 2, OfficialRating: "TV-MA"})

	for _, id := range []string{f.pgEp, f.rEp} {
		if _, err := st.UpdateProgress(f.userID, id, 300*10_000_000, false); err != nil {
			t.Fatalf("seed progress on %s: %v", id, err)
		}
	}
	// Both series appear in the upcoming calendar, so the cap has something to drop.
	air := time.Now().UTC().AddDate(0, 0, 5).Format("2006-01-02")
	if err := st.ReplaceUpcomingForSeries(f.pgSer, "PG Show", []UpcomingEpisode{
		{SeasonNum: 2, EpisodeNum: 1, Name: "PG Later", AirDate: air},
	}); err != nil {
		t.Fatalf("seed PG upcoming: %v", err)
	}
	if err := st.ReplaceUpcomingForSeries(f.rSer, "R Show", []UpcomingEpisode{
		{SeasonNum: 2, EpisodeNum: 1, Name: "R Later", AirDate: air},
	}); err != nil {
		t.Fatalf("seed R upcoming: %v", err)
	}
	return f
}

func idsOfItems(items []*Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// TestResumeItemsHonoursMaxRating pins the Continue Watching cap.
func TestResumeItemsHonoursMaxRating(t *testing.T) {
	f := newCapFixture(t)

	items, total, err := f.st.ResumeItems(f.userID, "", nil, 20, 0)
	if err != nil {
		t.Fatalf("ResumeItems uncapped: %v", err)
	}
	if !containsID(idsOfItems(items), f.rEp) || total != 2 {
		t.Fatalf("uncapped resume lost an entry: %v total=%d", idsOfItems(items), total)
	}

	items, total, err = f.st.ResumeItems(f.userID, "", nil, 20, RatingLevel("PG"))
	if err != nil {
		t.Fatalf("ResumeItems capped: %v", err)
	}
	if containsID(idsOfItems(items), f.rEp) {
		t.Fatalf("capped resume leaked the TV-MA episode: %v", idsOfItems(items))
	}
	if !containsID(idsOfItems(items), f.pgEp) {
		t.Fatalf("capped resume dropped the TV-PG episode: %v", idsOfItems(items))
	}
	if total != 1 {
		t.Fatalf("capped resume total = %d, want 1", total)
	}
}

// TestNextUpItemsHonoursMaxRating pins the Next Up cap, both when it infers series
// from history and when a series is pinned by the caller.
func TestNextUpItemsHonoursMaxRating(t *testing.T) {
	f := newCapFixture(t)
	for _, id := range []string{f.pgEp, f.rEp} {
		if _, err := f.st.SetPlayed(f.userID, id, true); err != nil {
			t.Fatalf("mark %s played: %v", id, err)
		}
	}

	items, _, err := f.st.NextUpItems(f.userID, "", "", nil, 20, true, 0)
	if err != nil {
		t.Fatalf("NextUpItems uncapped: %v", err)
	}
	if len(items) == 0 {
		t.Fatal("uncapped NextUp returned nothing")
	}

	for _, seriesID := range []string{"", f.rSer} {
		items, _, err = f.st.NextUpItems(f.userID, "", seriesID, nil, 20, true, RatingLevel("PG"))
		if err != nil {
			t.Fatalf("NextUpItems capped (series=%q): %v", seriesID, err)
		}
		for _, it := range items {
			if it.OfficialRating == "TV-MA" {
				t.Fatalf("capped NextUp leaked %q (series=%q)", it.Name, seriesID)
			}
			if it.SeriesID == f.rSer {
				t.Fatalf("capped NextUp leaked a TV-MA series row (series=%q)", seriesID)
			}
		}
	}

	items, _, err = f.st.NextUpItems(f.userID, "", f.pgSer, nil, 20, true, RatingLevel("PG"))
	if err != nil {
		t.Fatalf("NextUpItems capped on the PG series: %v", err)
	}
	if len(items) != 1 || items[0].Name != "PG Second" {
		t.Fatalf("capped NextUp on the allowed series = %v", idsOfItems(items))
	}
}

// TestSimilarItemsHonoursMaxRating pins the recommendation cap.
func TestSimilarItemsHonoursMaxRating(t *testing.T) {
	f := newCapFixture(t)
	base, err := f.st.GetItem(f.pgSer, "", false)
	if err != nil {
		t.Fatalf("load base: %v", err)
	}

	cands, err := f.st.SimilarItems(f.userID, base, nil, 10, 0)
	if err != nil {
		t.Fatalf("SimilarItems uncapped: %v", err)
	}
	if !containsID(idsOfItems(cands), f.rSer) {
		t.Fatalf("uncapped similar lost the candidate: %v", idsOfItems(cands))
	}

	cands, err = f.st.SimilarItems(f.userID, base, nil, 10, RatingLevel("PG"))
	if err != nil {
		t.Fatalf("SimilarItems capped: %v", err)
	}
	if containsID(idsOfItems(cands), f.rSer) {
		t.Fatalf("capped similar leaked the TV-MA series: %v", idsOfItems(cands))
	}
}

// TestListUpcomingEpisodesHonoursMaxRating pins the calendar cap.
func TestListUpcomingEpisodesHonoursMaxRating(t *testing.T) {
	f := newCapFixture(t)

	ups, err := f.st.ListUpcomingEpisodes(nil, 30, 0)
	if err != nil {
		t.Fatalf("ListUpcomingEpisodes uncapped: %v", err)
	}
	if len(ups) != 2 {
		t.Fatalf("uncapped upcoming = %d rows, want 2", len(ups))
	}

	ups, err = f.st.ListUpcomingEpisodes(nil, 30, RatingLevel("PG"))
	if err != nil {
		t.Fatalf("ListUpcomingEpisodes capped: %v", err)
	}
	for _, up := range ups {
		if up.Name == "R Later" {
			t.Fatalf("capped upcoming leaked the TV-MA series: %+v", ups)
		}
	}
	if len(ups) != 1 || ups[0].Name != "PG Later" {
		t.Fatalf("capped upcoming = %+v", ups)
	}
}
