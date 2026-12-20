package store

import (
	"testing"
)

// boolPtrP17 returns a pointer to b for tri-state filter construction.
func boolPtrP17(b bool) *bool { return &b }

// setupBoolFilterStoreP17 creates a store with items covering the width
// boundaries (0/1199/1200/3799/3800), misleading heights, subtitle presence,
// and folder kinds for the boolean filter tests.
func setupBoolFilterStoreP17(t *testing.T) (*Store, string, string, string) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	libID := DeterministicID("library:BoolLib")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "BoolLib", CollectionType: "mixed", Prefix: "BoolLib"}}); err != nil {
		t.Fatal(err)
	}

	user1, err := st.CreateUser("user1", "pass1", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	user2, err := st.CreateUser("user2", "pass2", false, "auto")
	if err != nil {
		t.Fatal(err)
	}

	// Width boundary movies. Each gets exactly one video stream.
	widths := []struct {
		name   string
		width  int
		height int
	}{
		{"ZeroWidth", 0, 2160},    // width=0 → NULL → matches neither polarity
		{"Width1199", 1199, 2160}, // below HD threshold; misleading height
		{"Width1200", 1200, 480},  // at HD threshold; misleading low height
		{"Width3799", 3799, 2160}, // below 4K threshold
		{"Width3800", 3800, 480},  // at 4K threshold; misleading low height
		{"NoVideoStream", 0, 0},   // no video stream at all → NULL
	}
	for _, w := range widths {
		id := DeterministicID("movie:BoolLib/" + w.name)
		it := &Item{ID: id, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: w.name}
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
		if w.name != "NoVideoStream" {
			if err := st.ReplaceMediaStreams(id, []MediaStream{
				{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: w.width, Height: w.height},
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Subtitle fixtures: movie with subs, movie without, episode with subs,
	// series with subtitle-having episodes (descendant must NOT count).
	subMovieID := DeterministicID("movie:BoolLib/SubMovie")
	noSubMovieID := DeterministicID("movie:BoolLib/NoSubMovie")
	subEpID := DeterministicID("episode:BoolLib/SubShow/S1E1")
	noSubEpID := DeterministicID("episode:BoolLib/SubShow/S1E2")
	seriesID := DeterministicID("series:BoolLib/SubShow")
	seasonID := DeterministicID("season:BoolLib/SubShow/S1")

	for _, it := range []*Item{
		{ID: subMovieID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "SubMovie"},
		{ID: noSubMovieID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "NoSubMovie"},
		{ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "SubShow"},
		{ID: seasonID, LibraryID: libID, ParentID: seriesID, SeriesID: seriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1},
		{ID: subEpID, LibraryID: libID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "SubEp", SeasonNum: 1, EpisodeNum: 1},
		{ID: noSubEpID, LibraryID: libID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "NoSubEp", SeasonNum: 1, EpisodeNum: 2},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.ReplaceMediaStreams(subMovieID, []MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080},
		{StreamIndex: 1, StreamType: "Subtitle", Codec: "subrip", Language: "eng"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceMediaStreams(noSubMovieID, []MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceMediaStreams(subEpID, []MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080},
		{StreamIndex: 1, StreamType: "Subtitle", Codec: "vtt", Language: "eng", IsExternal: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceMediaStreams(noSubEpID, []MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080},
	}); err != nil {
		t.Fatal(err)
	}

	// Played/favorite fixtures: two series with episodes, one movie.
	playedSeriesID := DeterministicID("series:BoolLib/PlayedShow")
	unplayedSeriesID := DeterministicID("series:BoolLib/UnplayedShow")
	playedMovieID := DeterministicID("movie:BoolLib/PlayedMovie")
	unplayedMovieID := DeterministicID("movie:BoolLib/UnplayedMovie")

	pEp1 := DeterministicID("episode:BoolLib/PlayedShow/S1E1")
	pEp2 := DeterministicID("episode:BoolLib/PlayedShow/S1E2")
	uEp1 := DeterministicID("episode:BoolLib/UnplayedShow/S1E1")

	for _, it := range []*Item{
		{ID: playedSeriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "PlayedShow"},
		{ID: unplayedSeriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "UnplayedShow"},
		{ID: playedMovieID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "PlayedMovie"},
		{ID: unplayedMovieID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "UnplayedMovie"},
		{ID: pEp1, LibraryID: libID, ParentID: playedSeriesID, SeriesID: playedSeriesID, Kind: "Episode", Name: "P1E1", SeasonNum: 1, EpisodeNum: 1},
		{ID: pEp2, LibraryID: libID, ParentID: playedSeriesID, SeriesID: playedSeriesID, Kind: "Episode", Name: "P1E2", SeasonNum: 1, EpisodeNum: 2},
		{ID: uEp1, LibraryID: libID, ParentID: unplayedSeriesID, SeriesID: unplayedSeriesID, Kind: "Episode", Name: "P2E1", SeasonNum: 1, EpisodeNum: 1},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// User1: all PlayedShow episodes played, PlayedMovie played, SubMovie favorited.
	for _, epID := range []string{pEp1, pEp2} {
		if _, err := st.UpdateUserData(user1.ID, epID, nil, boolPtrP17(true), nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.UpdateUserData(user1.ID, playedMovieID, nil, boolPtrP17(true), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetFavorite(user1.ID, subMovieID, true); err != nil {
		t.Fatal(err)
	}
	// User1: explicit is_favorite=0 on NoSubMovie (must still match isFavorite=false).
	if _, err := st.SetFavorite(user1.ID, noSubMovieID, false); err != nil {
		t.Fatal(err)
	}
	// User1: explicit played=0 on UnplayedMovie (must still match isPlayed=false).
	if _, err := st.UpdateUserData(user1.ID, unplayedMovieID, nil, boolPtrP17(false), nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	// User2: different state — UnplayedShow S1E1 played, UnplayedMovie favorited.
	if _, err := st.UpdateUserData(user2.ID, uEp1, nil, boolPtrP17(true), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetFavorite(user2.ID, unplayedMovieID, true); err != nil {
		t.Fatal(err)
	}

	return st, libID, user1.ID, user2.ID
}

// TestIsHDIs4KDualBoundP17 verifies the official width-only dual-bound logic:
// IsHD sets min=1200/max=1199, Is4K sets min=3800/max=3799 and overwrites the
// corresponding IsHD bound. Width 0 and missing video streams match neither.
func TestIsHDIs4KDualBoundP17(t *testing.T) {
	st, libID, _, _ := setupBoolFilterStoreP17(t)
	defer st.Close()
	lib := []string{libID}

	movieNames := func(items []*Item) map[string]bool {
		m := make(map[string]bool, len(items))
		for _, it := range items {
			m[it.Name] = true
		}
		return m
	}

	// isHd=true: width >= 1200. Width1200, Width3799, Width3800, SubMovie,
	// NoSubMovie all have width >= 1200. ZeroWidth (width=0→NULL),
	// Width1199, NoVideoStream must NOT match.
	got, _, err := st.QueryItems(ItemFilter{IsHD: boolPtrP17(true), IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	names := movieNames(got)
	for _, want := range []string{"Width1200", "Width3799", "Width3800", "SubMovie", "NoSubMovie"} {
		if !names[want] {
			t.Errorf("isHd=true: expected %s to match (width>=1200)", want)
		}
	}
	for _, unwanted := range []string{"ZeroWidth", "Width1199", "NoVideoStream"} {
		if names[unwanted] {
			t.Errorf("isHd=true: %s must NOT match (width NULL or <1200)", unwanted)
		}
	}

	// isHd=false: width <= 1199. Only Width1199 matches. ZeroWidth (NULL) and
	// NoVideoStream (NULL) must NOT match — NULL matches neither polarity.
	got, _, err = st.QueryItems(ItemFilter{IsHD: boolPtrP17(false), IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	names = movieNames(got)
	if !names["Width1199"] {
		t.Error("isHd=false: expected Width1199 to match (width<=1199)")
	}
	for _, unwanted := range []string{"ZeroWidth", "NoVideoStream", "Width1200", "Width3800"} {
		if names[unwanted] {
			t.Errorf("isHd=false: %s must NOT match", unwanted)
		}
	}

	// is4K=true: width >= 3800. Only Width3800 matches.
	got, _, err = st.QueryItems(ItemFilter{Is4K: boolPtrP17(true), IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	names = movieNames(got)
	if !names["Width3800"] {
		t.Error("is4K=true: expected Width3800 to match")
	}
	if names["Width3799"] {
		t.Error("is4K=true: Width3799 must NOT match (3799 < 3800)")
	}

	// is4K=false: width <= 3799. Width1199, Width1200, Width3799, SubMovie,
	// NoSubMovie match. ZeroWidth and NoVideoStream (NULL) must NOT match.
	got, _, err = st.QueryItems(ItemFilter{Is4K: boolPtrP17(false), IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	names = movieNames(got)
	for _, want := range []string{"Width1199", "Width1200", "Width3799", "SubMovie", "NoSubMovie"} {
		if !names[want] {
			t.Errorf("is4K=false: expected %s to match (width<=3799)", want)
		}
	}
	for _, unwanted := range []string{"ZeroWidth", "NoVideoStream", "Width3800"} {
		if names[unwanted] {
			t.Errorf("is4K=false: %s must NOT match", unwanted)
		}
	}

	// Dual-bound: isHd=true + is4K=false → min=1200 (from isHd), max=3799
	// (from is4K). Width1200 and Width3799 match; Width3800 (exceeds max) and
	// Width1199 (below min) don't.
	got, _, err = st.QueryItems(ItemFilter{
		IsHD: boolPtrP17(true), Is4K: boolPtrP17(false),
		IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	names = movieNames(got)
	for _, want := range []string{"Width1200", "Width3799", "SubMovie", "NoSubMovie"} {
		if !names[want] {
			t.Errorf("isHd=true+is4K=false: expected %s to match (1200<=width<=3799)", want)
		}
	}
	for _, unwanted := range []string{"Width1199", "Width3800", "ZeroWidth", "NoVideoStream"} {
		if names[unwanted] {
			t.Errorf("isHd=true+is4K=false: %s must NOT match", unwanted)
		}
	}

	// Dual-bound overwrite: isHd=true + is4K=true → is4K overwrites min to 3800.
	// Only Width3800 matches (min=3800, no max since neither set false).
	got, _, err = st.QueryItems(ItemFilter{
		IsHD: boolPtrP17(true), Is4K: boolPtrP17(true),
		IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	names = movieNames(got)
	if !names["Width3800"] {
		t.Error("isHd=true+is4K=true: expected Width3800 to match (is4K overwrites min to 3800)")
	}
	if names["Width1200"] || names["Width3799"] {
		t.Error("isHd=true+is4K=true: is4K overwrites isHd's min=1200 to 3800")
	}

	// Dual-bound overwrite: isHd=false + is4K=false → is4K overwrites max to 3799.
	got, _, err = st.QueryItems(ItemFilter{
		IsHD: boolPtrP17(false), Is4K: boolPtrP17(false),
		IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	names = movieNames(got)
	if names["Width3800"] {
		t.Error("isHd=false+is4K=false: Width3800 must NOT match (is4K overwrites max to 3799)")
	}
	if !names["Width3799"] {
		t.Error("isHd=false+is4K=false: expected Width3799 to match")
	}

	// No descendant matching: Series must not match isHd=true even though its
	// episodes have 1920-width streams.
	got, _, err = st.QueryItems(ItemFilter{IsHD: boolPtrP17(true), IncludeKinds: []string{"Series"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("isHd=true on Series: expected 0 (no descendant streams), got %d", len(got))
	}
	got, _, err = st.QueryItems(ItemFilter{IsHD: boolPtrP17(false), IncludeKinds: []string{"Series"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("isHd=false on Series: expected 0 (NULL matches neither), got %d", len(got))
	}
}

// TestHasSubtitlesVideoKindOnlyP17 verifies that hasSubtitles applies only to
// video kinds, uses item-only streams (no descendants), and that folders match
// neither polarity.
func TestHasSubtitlesVideoKindOnlyP17(t *testing.T) {
	st, libID, _, _ := setupBoolFilterStoreP17(t)
	defer st.Close()
	lib := []string{libID}

	names := func(items []*Item) map[string]bool {
		m := make(map[string]bool, len(items))
		for _, it := range items {
			m[it.Name] = true
		}
		return m
	}

	// hasSubtitles=true on Movies: only SubMovie has a subtitle stream.
	got, _, err := st.QueryItems(ItemFilter{HasSubtitles: boolPtrP17(true), IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	n := names(got)
	if !n["SubMovie"] {
		t.Error("hasSubtitles=true: expected SubMovie to match")
	}
	if n["NoSubMovie"] {
		t.Error("hasSubtitles=true: NoSubMovie must NOT match")
	}

	// hasSubtitles=false on Movies: NoSubMovie and all width-boundary movies
	// (which have no subtitle streams) match. SubMovie does not.
	got, _, err = st.QueryItems(ItemFilter{HasSubtitles: boolPtrP17(false), IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if !n["NoSubMovie"] {
		t.Error("hasSubtitles=false: expected NoSubMovie to match")
	}
	if n["SubMovie"] {
		t.Error("hasSubtitles=false: SubMovie must NOT match (has subtitles)")
	}

	// hasSubtitles=true on Episodes: only SubEp has a subtitle stream.
	got, _, err = st.QueryItems(ItemFilter{HasSubtitles: boolPtrP17(true), IncludeKinds: []string{"Episode"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if !n["SubEp"] {
		t.Error("hasSubtitles=true on Episode: expected SubEp to match")
	}
	if n["NoSubEp"] {
		t.Error("hasSubtitles=true on Episode: NoSubEp must NOT match")
	}

	// hasSubtitles=false on Episodes: NoSubEp matches, SubEp does not.
	got, _, err = st.QueryItems(ItemFilter{HasSubtitles: boolPtrP17(false), IncludeKinds: []string{"Episode"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if !n["NoSubEp"] {
		t.Error("hasSubtitles=false on Episode: expected NoSubEp to match")
	}
	if n["SubEp"] {
		t.Error("hasSubtitles=false on Episode: SubEp must NOT match")
	}

	// Folders match NEITHER polarity, even when descendants have subtitles.
	// SubShow series has SubEp with subtitles, but the Series itself must not
	// match hasSubtitles=true (not a Video kind) or hasSubtitles=false.
	got, _, err = st.QueryItems(ItemFilter{HasSubtitles: boolPtrP17(true), IncludeKinds: []string{"Series"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("hasSubtitles=true on Series: expected 0 (folders match neither), got %d", len(got))
	}
	got, _, err = st.QueryItems(ItemFilter{HasSubtitles: boolPtrP17(false), IncludeKinds: []string{"Series"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("hasSubtitles=false on Series: expected 0 (folders match neither), got %d", len(got))
	}

	// Same for Season.
	got, _, err = st.QueryItems(ItemFilter{HasSubtitles: boolPtrP17(true), IncludeKinds: []string{"Season"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("hasSubtitles=true on Season: expected 0, got %d", len(got))
	}
	got, _, err = st.QueryItems(ItemFilter{HasSubtitles: boolPtrP17(false), IncludeKinds: []string{"Season"}, AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("hasSubtitles=false on Season: expected 0, got %d", len(got))
	}
}

// TestIsFavoriteTriStateP17 verifies isFavorite tri-state semantics:
// true=has explicit favorite=1 row, false=NO favorite=1 row (missing and
// explicit 0 both included), with per-user isolation.
func TestIsFavoriteTriStateP17(t *testing.T) {
	st, libID, user1ID, user2ID := setupBoolFilterStoreP17(t)
	defer st.Close()
	lib := []string{libID}

	names := func(items []*Item) map[string]bool {
		m := make(map[string]bool, len(items))
		for _, it := range items {
			m[it.Name] = true
		}
		return m
	}

	// User1 favorited SubMovie and explicitly un-favorited NoSubMovie (row exists
	// with is_favorite=0). isFavorite=true must return ONLY SubMovie.
	got, _, err := st.QueryItems(ItemFilter{
		UserID: user1ID, IsFavorite: boolPtrP17(true),
		IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	n := names(got)
	if !n["SubMovie"] || len(n) != 1 {
		t.Errorf("user1 isFavorite=true: expected only SubMovie, got %v", n)
	}

	// User1 isFavorite=false: everything except SubMovie. NoSubMovie has an
	// explicit is_favorite=0 row and must still match (false = NO favorite=1 row).
	got, _, err = st.QueryItems(ItemFilter{
		UserID: user1ID, IsFavorite: boolPtrP17(false),
		IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if n["SubMovie"] {
		t.Error("user1 isFavorite=false: SubMovie must NOT match (has favorite=1)")
	}
	if !n["NoSubMovie"] {
		t.Error("user1 isFavorite=false: NoSubMovie must match (explicit 0, not 1)")
	}

	// User2 favorited UnplayedMovie. User2's isFavorite=true must return only
	// UnplayedMovie, not SubMovie (per-user isolation).
	got, _, err = st.QueryItems(ItemFilter{
		UserID: user2ID, IsFavorite: boolPtrP17(true),
		IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if !n["UnplayedMovie"] || len(n) != 1 {
		t.Errorf("user2 isFavorite=true: expected only UnplayedMovie, got %v", n)
	}
	if n["SubMovie"] {
		t.Error("user2 isFavorite=true: SubMovie must NOT match (user1's favorite, not user2's)")
	}

	// Nil IsFavorite: no filtering.
	_, total, err := st.QueryItems(ItemFilter{
		UserID: user1ID, IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 {
		t.Error("nil IsFavorite: expected unfiltered results")
	}
}

// TestIsPlayedTriStateAndSeriesAggregateP17 verifies isPlayed tri-state for
// ordinary queries and the Series-only episode-aggregate semantics.
func TestIsPlayedTriStateAndSeriesAggregateP17(t *testing.T) {
	st, libID, user1ID, user2ID := setupBoolFilterStoreP17(t)
	defer st.Close()
	lib := []string{libID}

	names := func(items []*Item) map[string]bool {
		m := make(map[string]bool, len(items))
		for _, it := range items {
			m[it.Name] = true
		}
		return m
	}

	// --- Ordinary (Movie) queries: own-row semantics ---

	// User1: PlayedMovie has played=1, UnplayedMovie has explicit played=0.
	// isPlayed=true returns only PlayedMovie.
	got, _, err := st.QueryItems(ItemFilter{
		UserID: user1ID, IsPlayed: boolPtrP17(true),
		IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	n := names(got)
	if !n["PlayedMovie"] || len(n) != 1 {
		t.Errorf("user1 isPlayed=true on Movie: expected only PlayedMovie, got %v", n)
	}

	// User1 isPlayed=false on Movie: everything without a played=1 row.
	// UnplayedMovie has explicit played=0 and must match. PlayedMovie must not.
	got, _, err = st.QueryItems(ItemFilter{
		UserID: user1ID, IsPlayed: boolPtrP17(false),
		IncludeKinds: []string{"Movie"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if n["PlayedMovie"] {
		t.Error("user1 isPlayed=false: PlayedMovie must NOT match (has played=1)")
	}
	if !n["UnplayedMovie"] {
		t.Error("user1 isPlayed=false: UnplayedMovie must match (explicit played=0)")
	}

	// --- Series-only aggregate semantics ---

	// User1: PlayedShow has all episodes played; UnplayedShow has none played.
	// Series-only isPlayed=true returns only PlayedShow (no unplayed episode).
	got, _, err = st.QueryItems(ItemFilter{
		UserID: user1ID, IsPlayed: boolPtrP17(true),
		IncludeKinds: []string{"Series"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if !n["PlayedShow"] || len(n) != 1 {
		t.Errorf("user1 Series-only isPlayed=true: expected only PlayedShow, got %v", n)
	}

	// Series-only isPlayed=false returns series with at least one unplayed
	// episode: UnplayedShow (no episodes played) and SubShow (subtitle fixture
	// series, no episodes played). PlayedShow must NOT match (all played).
	got, _, err = st.QueryItems(ItemFilter{
		UserID: user1ID, IsPlayed: boolPtrP17(false),
		IncludeKinds: []string{"Series"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if n["PlayedShow"] {
		t.Error("user1 Series-only isPlayed=false: PlayedShow must NOT match (all episodes played)")
	}
	if !n["UnplayedShow"] {
		t.Error("user1 Series-only isPlayed=false: UnplayedShow must match (has unplayed episode)")
	}

	// --- Mixed Movie,Series must NOT use aggregate semantics for series ---

	// User1: mixed query with isPlayed=true. PlayedMovie has played=1 (own row).
	// PlayedShow series does NOT have its own played=1 row (only its episodes do),
	// so under own-row semantics the series must NOT match.
	got, _, err = st.QueryItems(ItemFilter{
		UserID: user1ID, IsPlayed: boolPtrP17(true),
		IncludeKinds: []string{"Movie", "Series"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if !n["PlayedMovie"] {
		t.Error("user1 mixed isPlayed=true: expected PlayedMovie to match (own played=1)")
	}
	if n["PlayedShow"] {
		t.Error("user1 mixed isPlayed=true: PlayedShow must NOT match (mixed query uses own-row, not aggregate)")
	}

	// --- Per-user isolation ---

	// User2: played UnplayedShow's S1E1 (its only episode). Series-only
	// isPlayed=false for user2 must NOT return UnplayedShow (user2 played its
	// only episode) but MUST return PlayedShow and SubShow (user2 played none
	// of their episodes).
	got, _, err = st.QueryItems(ItemFilter{
		UserID: user2ID, IsPlayed: boolPtrP17(false),
		IncludeKinds: []string{"Series"}, AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	n = names(got)
	if n["UnplayedShow"] {
		t.Error("user2 Series-only isPlayed=false: UnplayedShow must NOT match (user2 played its only episode)")
	}
	if !n["PlayedShow"] {
		t.Error("user2 Series-only isPlayed=false: PlayedShow must match (user2 played none of its episodes)")
	}
}

// TestIsPlayedEmptySeriesVacuousP17 pins the digest-pinned Q3 items-width
// probe verdict: official 10.10.7 treats a Series with zero episodes as
// PLAYED (vacuous truth) — UserData.Played=true, UnplayedItemCount=0 — and it
// matches isPlayed=true, not isPlayed=false. The same aggregate rule is
// applied to empty Seasons for consistency (empty-Season UserData remains
// PROBE-NEEDED upstream). PlayedPercentage intentionally stays 0/omitted:
// the Q3 detail capture shows present-null while Tier 1 golden lists omit
// the key, so that detail-vs-list emission question is unresolved and the
// DTO shape is unchanged.
func TestIsPlayedEmptySeriesVacuousP17(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	libID := DeterministicID("library:EmptyLib")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "EmptyLib", CollectionType: "tvshows", Prefix: "EmptyLib"}}); err != nil {
		t.Fatal(err)
	}
	userID := ""
	u, err := st.CreateUser("emptyuser", "pass", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	userID = u.ID

	emptySeriesID := DeterministicID("series:EmptyLib/Empty Show")
	emptySeasonID := DeterministicID("season:EmptyLib/Empty Show/S1")
	controlSeriesID := DeterministicID("series:EmptyLib/Control Show")
	controlSeasonID := DeterministicID("season:EmptyLib/Control Show/S1")
	controlEpID := DeterministicID("episode:EmptyLib/Control Show/S1E1")
	for _, it := range []*Item{
		{ID: emptySeriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Empty Show"},
		{ID: emptySeasonID, LibraryID: libID, ParentID: emptySeriesID, SeriesID: emptySeriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1},
		{ID: controlSeriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Control Show"},
		{ID: controlSeasonID, LibraryID: libID, ParentID: controlSeriesID, SeriesID: controlSeriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1},
		{ID: controlEpID, LibraryID: libID, ParentID: controlSeasonID, SeriesID: controlSeriesID, SeasonID: controlSeasonID, Kind: "Episode", Name: "Control Ep", SeasonNum: 1, EpisodeNum: 1},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// Single-path hydration (GetUserData): empty series and empty season are
	// played (vacuous), with zero unplayed count.
	for _, id := range []string{emptySeriesID, emptySeasonID} {
		it, err := st.GetItem(id, "", false)
		if err != nil {
			t.Fatal(err)
		}
		ud, err := st.GetUserData(userID, it)
		if err != nil {
			t.Fatal(err)
		}
		if !ud.Played {
			t.Errorf("GetUserData(%s): empty folder must be Played=true (vacuous truth)", it.Name)
		}
		if ud.UnplayedItemCount != 0 {
			t.Errorf("GetUserData(%s): UnplayedItemCount = %d, want 0", it.Name, ud.UnplayedItemCount)
		}
	}
	// Control: a series with one unplayed episode is NOT played.
	controlItem, err := st.GetItem(controlSeriesID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	controlUD, err := st.GetUserData(userID, controlItem)
	if err != nil {
		t.Fatal(err)
	}
	if controlUD.Played {
		t.Error("GetUserData(Control Show): series with an unplayed episode must be Played=false")
	}
	if controlUD.UnplayedItemCount != 1 {
		t.Errorf("GetUserData(Control Show): UnplayedItemCount = %d, want 1", controlUD.UnplayedItemCount)
	}

	// Batch-path hydration via QueryItems with UserID set.
	got, _, err := st.QueryItems(ItemFilter{
		UserID: userID, IncludeKinds: []string{"Series"}, AllowedLibraryIDs: []string{libID},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range got {
		if it.UserData == nil {
			t.Fatalf("QueryItems batch hydration: %s has no UserData", it.Name)
		}
		want := it.ID == emptySeriesID
		if it.UserData.Played != want {
			t.Errorf("batch hydration %s: Played = %v, want %v", it.Name, it.UserData.Played, want)
		}
	}

	// Filter semantics: Series-only isPlayed=true includes the empty series
	// (vacuous truth) and excludes the control; isPlayed=false is the inverse.
	got, _, err = st.QueryItems(ItemFilter{
		UserID: userID, IsPlayed: boolPtrP17(true),
		IncludeKinds: []string{"Series"}, AllowedLibraryIDs: []string{libID},
	})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, it := range got {
		names[it.Name] = true
	}
	if !names["Empty Show"] {
		t.Errorf("Series-only isPlayed=true: empty series must match (vacuous truth), got %v", names)
	}
	if names["Control Show"] {
		t.Errorf("Series-only isPlayed=true: control series with unplayed episode must NOT match, got %v", names)
	}

	got, _, err = st.QueryItems(ItemFilter{
		UserID: userID, IsPlayed: boolPtrP17(false),
		IncludeKinds: []string{"Series"}, AllowedLibraryIDs: []string{libID},
	})
	if err != nil {
		t.Fatal(err)
	}
	names = map[string]bool{}
	for _, it := range got {
		names[it.Name] = true
	}
	if names["Empty Show"] {
		t.Errorf("Series-only isPlayed=false: empty series must NOT match, got %v", names)
	}
	if !names["Control Show"] {
		t.Errorf("Series-only isPlayed=false: control series must match, got %v", names)
	}
}
