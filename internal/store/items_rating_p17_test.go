package store

import (
	"testing"
)

// TestUpsertItemParentalLevelOwnWins pins the own-wins with ancestor fallback
// derivation of parental_level on write (official 10.10.7
// InheritedParentalRatingValue, digest-pinned probe Q2):
//   - a Season/Episode with its OWN official_rating keeps its own RatingLevel,
//     even when lower than the series' (own-wins; the old max() behavior raised
//     direct-lower-rated children to the series level);
//   - an unrated Season/Episode derives the level from its series row inside
//     the single INSERT (no extra round trip);
//   - a missing series row falls back to 0 (propagation/backfill repairs later);
//   - re-upsert recomputes the level, so stale values do not survive a refresh.
func TestUpsertItemParentalLevelOwnWins(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Shows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatal(err)
	}
	serID := DeterministicID("series:Shows/Probe")
	seaID := DeterministicID("season:Shows/Probe:S1")
	epInheritID := DeterministicID("episode:Shows/Probe/S01E01.mkv")
	epOwnLowerID := DeterministicID("episode:Shows/Probe/S01E02.mkv")
	epOwnHigherID := DeterministicID("episode:Shows/Probe/S01E03.mkv")
	epOrphanID := DeterministicID("episode:Shows/Probe/S01E04.mkv")

	// Series row first: TV-14 (local level 7).
	if err := st.UpsertItem(&Item{ID: serID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Probe", OfficialRating: "TV-14"}); err != nil {
		t.Fatal(err)
	}

	mk := func(id, kind, rating string, seasonNum, epNum int) *Item {
		it := &Item{
			ID: id, LibraryID: libID, ParentID: serID, SeriesID: serID, Kind: kind,
			Name: id, SeasonNum: seasonNum, EpisodeNum: epNum, OfficialRating: rating,
		}
		if kind == "Episode" {
			it.ParentID = seaID
			it.SeasonID = seaID
		}
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", id, err)
		}
		return it
	}

	// Unrated season and episode inherit the series level at upsert time.
	mk(seaID, "Season", "", 1, 0)
	mk(epInheritID, "Episode", "", 1, 1)
	// Own-lower and own-higher rated episodes keep their own levels.
	mk(epOwnLowerID, "Episode", "TV-PG", 1, 2)
	mk(epOwnHigherID, "Episode", "NC-17", 1, 3)

	levelOf := func(id string) (int, string) {
		t.Helper()
		var lvl int
		var rating string
		if err := st.reader().QueryRow(`SELECT parental_level, official_rating FROM items WHERE id = ?`, id).Scan(&lvl, &rating); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		return lvl, rating
	}

	if lvl, rating := levelOf(seaID); lvl != RatingLevel("TV-14") || rating != "" {
		t.Fatalf("unrated season = level %d rating %q, want level %d rating empty", lvl, rating, RatingLevel("TV-14"))
	}
	if lvl, rating := levelOf(epInheritID); lvl != RatingLevel("TV-14") || rating != "" {
		t.Fatalf("unrated episode = level %d rating %q, want level %d rating empty", lvl, rating, RatingLevel("TV-14"))
	}
	if lvl, rating := levelOf(epOwnLowerID); lvl != RatingLevel("TV-PG") || rating != "TV-PG" {
		t.Fatalf("own-lower episode = level %d rating %q, want own level %d rating TV-PG (own-wins)", lvl, rating, RatingLevel("TV-PG"))
	}
	if lvl, rating := levelOf(epOwnHigherID); lvl != RatingLevel("NC-17") || rating != "NC-17" {
		t.Fatalf("own-higher episode = level %d rating %q, want own level %d rating NC-17", lvl, rating, RatingLevel("NC-17"))
	}

	// A child whose series row does not exist falls back to 0.
	orphan := &Item{
		ID: epOrphanID, LibraryID: libID, ParentID: libID, SeriesID: DeterministicID("series:Shows/Missing"),
		Kind: "Episode", Name: "Orphan", SeasonNum: 1, EpisodeNum: 4,
	}
	if err := st.UpsertItem(orphan); err != nil {
		t.Fatal(err)
	}
	if lvl, _ := levelOf(epOrphanID); lvl != 0 {
		t.Fatalf("orphan episode level = %d, want 0 (missing series row)", lvl)
	}

	// Re-upsert recomputes: an unrated child follows the series row's CURRENT
	// level, and a child that gained its own rating switches to its own level.
	if err := st.UpsertItem(&Item{ID: serID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Probe", OfficialRating: "TV-MA"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertItem(&Item{
		ID: epInheritID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID,
		Kind: "Episode", Name: "Inherit", SeasonNum: 1, EpisodeNum: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if lvl, _ := levelOf(epInheritID); lvl != RatingLevel("TV-MA") {
		t.Fatalf("re-upserted unrated episode level = %d, want recomputed %d", lvl, RatingLevel("TV-MA"))
	}
	// A non-Season/Episode kind never derives from the series row.
	mk(DeterministicID("movie:Shows/Probe Movie"), "Movie", "PG-13", 0, 0)
	if lvl, rating := levelOf(DeterministicID("movie:Shows/Probe Movie")); lvl != RatingLevel("PG-13") || rating != "PG-13" {
		t.Fatalf("movie = level %d rating %q, want own %d/PG-13", lvl, rating, RatingLevel("PG-13"))
	}
}

// TestBackfillInheritedParentalLevelsDirectOnly pins the startup backfill under
// the direct-only official_rating model (probe Q1): it raises the parental_level
// of UNRATED zero-level Season/Episode rows from their series row, never writes
// official_rating, and never touches rows that carry an own rating or a level.
func TestBackfillInheritedParentalLevelsDirectOnly(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Shows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatal(err)
	}
	serID := DeterministicID("series:Shows/Probe")
	if err := st.UpsertItem(&Item{ID: serID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Probe", OfficialRating: "TV-14"}); err != nil {
		t.Fatal(err)
	}

	unratedID := DeterministicID("episode:Shows/Probe/S01E01.mkv")
	ownRatedID := DeterministicID("episode:Shows/Probe/S01E02.mkv")
	leveledID := DeterministicID("episode:Shows/Probe/S01E03.mkv")
	for _, it := range []*Item{
		{ID: unratedID, LibraryID: libID, ParentID: serID, SeriesID: serID, Kind: "Episode", Name: "Unrated", SeasonNum: 1, EpisodeNum: 1},
		{ID: ownRatedID, LibraryID: libID, ParentID: serID, SeriesID: serID, Kind: "Episode", Name: "Own", OfficialRating: "TV-PG", SeasonNum: 1, EpisodeNum: 2},
		{ID: leveledID, LibraryID: libID, ParentID: serID, SeriesID: serID, Kind: "Episode", Name: "Leveled", SeasonNum: 1, EpisodeNum: 3},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate legacy rows: zero level on the unrated and own-rated children,
	// and a stale propagated rating string on the unrated one (the upgrade
	// scenario: propagated values are indistinguishable from direct ones and
	// must NOT be heuristic-cleared, but they also must not block the level
	// backfill of genuinely unrated rows).
	if _, err := st.db.Exec(`UPDATE items SET parental_level = 0 WHERE id IN (?, ?, ?)`, unratedID, ownRatedID, leveledID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE items SET parental_level = ? WHERE id = ?`, RatingLevel("PG"), leveledID); err != nil {
		t.Fatal(err)
	}

	if err := st.backfillInheritedParentalLevels(); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	levelOf := func(id string) (int, string) {
		t.Helper()
		var lvl int
		var rating string
		if err := st.reader().QueryRow(`SELECT parental_level, official_rating FROM items WHERE id = ?`, id).Scan(&lvl, &rating); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		return lvl, rating
	}

	// Unrated zero row: level raised from the series row, rating untouched.
	if lvl, rating := levelOf(unratedID); lvl != RatingLevel("TV-14") || rating != "" {
		t.Fatalf("unrated row = level %d rating %q, want level %d rating empty", lvl, rating, RatingLevel("TV-14"))
	}
	// Own-rated row: official_rating != '' excludes it from the backfill; its
	// zero level is the direct-rating backfill's job (backfillParentalLevels),
	// not the inherited one.
	if lvl, rating := levelOf(ownRatedID); lvl != 0 || rating != "TV-PG" {
		t.Fatalf("own-rated row = level %d rating %q, want level 0 rating TV-PG (untouched)", lvl, rating)
	}
	// Already-leveled row: parental_level = 0 condition excludes it.
	if lvl, _ := levelOf(leveledID); lvl != RatingLevel("PG") {
		t.Fatalf("leveled row level = %d, want untouched %d", lvl, RatingLevel("PG"))
	}
}

// ratingFilterFixture builds the probe-mirroring shape for filter tests: a
// TV-14 series with an unrated episode (inherits level 7) and an own-TV-PG
// episode (own level 5), an unrated control series with an unrated episode
// (level 0), and a directly-rated control movie.
type ratingFilterFixture struct {
	st        *Store
	serID     string
	unratedEp string
	ownEp     string
	ctrlSerID string
	ctrlEp    string
	movieID   string
}

func newRatingFilterFixture(t *testing.T) *ratingFilterFixture {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	libID := DeterministicID("library:Shows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatal(err)
	}
	f := &ratingFilterFixture{st: st}
	f.serID = DeterministicID("series:Shows/Probe")
	f.unratedEp = DeterministicID("episode:Shows/Probe/S01E01.mkv")
	f.ownEp = DeterministicID("episode:Shows/Probe/S01E02.mkv")
	f.ctrlSerID = DeterministicID("series:Shows/Plain")
	f.ctrlEp = DeterministicID("episode:Shows/Plain/S01E01.mkv")
	f.movieID = DeterministicID("movie:Shows/Probe Movie")
	for _, it := range []*Item{
		{ID: f.serID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Probe", OfficialRating: "TV-14"},
		{ID: f.unratedEp, LibraryID: libID, ParentID: f.serID, SeriesID: f.serID, Kind: "Episode", Name: "Unrated", SeasonNum: 1, EpisodeNum: 1},
		{ID: f.ownEp, LibraryID: libID, ParentID: f.serID, SeriesID: f.serID, Kind: "Episode", Name: "Own", OfficialRating: "TV-PG", SeasonNum: 1, EpisodeNum: 2},
		{ID: f.ctrlSerID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Plain"},
		{ID: f.ctrlEp, LibraryID: libID, ParentID: f.ctrlSerID, SeriesID: f.ctrlSerID, Kind: "Episode", Name: "Ctrl", SeasonNum: 1, EpisodeNum: 1},
		{ID: f.movieID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Probe Movie", OfficialRating: "PG-13"},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Name, err)
		}
	}
	if err := st.PropagateSeriesParentalRating(f.serID, "TV-14"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *ratingFilterFixture) queryIDs(t *testing.T, filter ItemFilter) map[string]bool {
	t.Helper()
	filter.Limit = 50
	items, _, err := f.st.QueryItems(filter)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	out := map[string]bool{}
	for _, it := range items {
		out[it.ID] = true
	}
	return out
}

// TestHasParentalRatingStandaloneVsDirect pins the dual semantics from the
// official probes (Q2c standalone inherited presence, Q4 post-filter direct
// presence): standalone true matches both the own-rated episode and the
// inheriting unrated sibling; direct true matches only the own-rated one.
func TestHasParentalRatingStandaloneVsDirect(t *testing.T) {
	f := newRatingFilterFixture(t)
	tru, fals := true, false

	// Standalone (no activator): inherited presence on parental_level.
	got := f.queryIDs(t, ItemFilter{IncludeKinds: []string{"Episode"}, HasParentalRating: &tru})
	if !got[f.unratedEp] || !got[f.ownEp] || got[f.ctrlEp] || len(got) != 2 {
		t.Fatalf("standalone true = %v, want {unrated, own} (inherited presence)", got)
	}
	got = f.queryIDs(t, ItemFilter{IncludeKinds: []string{"Episode"}, HasParentalRating: &fals})
	if got[f.unratedEp] || got[f.ownEp] || !got[f.ctrlEp] || len(got) != 1 {
		t.Fatalf("standalone false = %v, want {ctrl} only", got)
	}

	// Post-filter active: direct presence on official_rating.
	got = f.queryIDs(t, ItemFilter{IncludeKinds: []string{"Episode"}, HasParentalRating: &tru, PostFilterActive: true})
	if got[f.unratedEp] || !got[f.ownEp] || got[f.ctrlEp] || len(got) != 1 {
		t.Fatalf("direct true = %v, want {own} only (direct presence)", got)
	}
	got = f.queryIDs(t, ItemFilter{IncludeKinds: []string{"Episode"}, HasParentalRating: &fals, PostFilterActive: true})
	if !got[f.unratedEp] || got[f.ownEp] || !got[f.ctrlEp] || len(got) != 2 {
		t.Fatalf("direct false = %v, want {unrated, ctrl}", got)
	}

	// The control movie is directly rated, so both modes agree on it.
	for _, active := range []bool{false, true} {
		got = f.queryIDs(t, ItemFilter{IncludeKinds: []string{"Movie"}, HasParentalRating: &tru, PostFilterActive: active})
		if !got[f.movieID] || len(got) != 1 {
			t.Fatalf("movie true (active=%v) = %v, want {movie}", active, got)
		}
	}
}

// TestHasOfficialRatingDirectOnlyBothModes pins probe Q2b: hasOfficialRating is
// direct-only standalone AND post-filter active — PostFilterActive must not
// change its result set.
func TestHasOfficialRatingDirectOnlyBothModes(t *testing.T) {
	f := newRatingFilterFixture(t)
	tru, fals := true, false

	for _, active := range []bool{false, true} {
		got := f.queryIDs(t, ItemFilter{IncludeKinds: []string{"Episode"}, HasOfficialRating: &tru, PostFilterActive: active})
		if !got[f.ownEp] || got[f.unratedEp] || got[f.ctrlEp] || len(got) != 1 {
			t.Fatalf("hasOfficialRating=true (active=%v) = %v, want {own} only", active, got)
		}
		got = f.queryIDs(t, ItemFilter{IncludeKinds: []string{"Episode"}, HasOfficialRating: &fals, PostFilterActive: active})
		if got[f.ownEp] || !got[f.unratedEp] || !got[f.ctrlEp] || len(got) != 2 {
			t.Fatalf("hasOfficialRating=false (active=%v) = %v, want {unrated, ctrl}", active, got)
		}
	}
}
