package store

import (
	"testing"
)

// boolPtr returns a pointer to b for tri-state filter construction.
func boolPtr(b bool) *bool { return &b }

// TestQueryItemsMetadataPresenceTriStateP17 verifies the official 10.10.7
// tri-state semantics for hasOverview, hasOfficialRating, hasImdbId, hasTmdbId
// and hasTvdbId: nil=unfiltered, true=attribute present, false=attribute absent.
// The fixture mirrors the official probe: one movie (overview, rating, Imdb+Tmdb,
// no Tvdb) and two series (overviews, ratings, Imdb+Tmdb+Tvdb), plus a bare item
// with no metadata at all to exercise the false polarity.
func TestQueryItemsMetadataPresenceTriStateP17(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Mix")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Mix", CollectionType: "mixed", Prefix: "Mix"}}); err != nil {
		t.Fatal(err)
	}

	// Mirror of the official probe fixture plus a bare item for false-polarity.
	movID := DeterministicID("movie:Probe")
	serAID := DeterministicID("series:ProbeA")
	serBID := DeterministicID("series:ProbeB")
	bareID := DeterministicID("movie:Bare")

	for _, it := range []*Item{
		{
			ID: movID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Probe Movie",
			Overview: "Movie overview.", OfficialRating: "PG-13",
			ProviderIDs: map[string]string{"Imdb": "tt0000001", "Tmdb": "101"},
		},
		{
			ID: serAID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Probe Series A",
			Overview: "Series A overview.", OfficialRating: "TV-14",
			ProviderIDs: map[string]string{"Imdb": "tt0000002", "Tmdb": "102", "Tvdb": "201"},
		},
		{
			ID: serBID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Probe Series B",
			Overview: "Series B overview.", OfficialRating: "TV-MA",
			ProviderIDs: map[string]string{"Imdb": "tt0000003", "Tmdb": "103", "Tvdb": "202"},
		},
		{
			ID: bareID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Bare",
		},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	lib := []string{libID}

	// --- hasOverview ---
	// true: movie + 2 series have overviews; bare does not. Expect 3.
	got, total, err := st.QueryItems(ItemFilter{HasOverview: boolPtr(true), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(got) != 3 {
		t.Fatalf("hasOverview=true: expected 3, got total=%d len=%d", total, len(got))
	}
	// false: only bare lacks an overview. Expect 1.
	got, total, err = st.QueryItems(ItemFilter{HasOverview: boolPtr(false), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(got) != 1 || got[0].ID != bareID {
		t.Fatalf("hasOverview=false: expected only Bare, got total=%d len=%d", total, len(got))
	}
	// absent: all 4.
	got, total, err = st.QueryItems(ItemFilter{AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("hasOverview absent: expected 4, got %d", total)
	}
	// Complement: true + false = total.
	_, tTrue, _ := st.QueryItems(ItemFilter{HasOverview: boolPtr(true), AllowedLibraryIDs: lib})
	_, tFalse, _ := st.QueryItems(ItemFilter{HasOverview: boolPtr(false), AllowedLibraryIDs: lib})
	if tTrue+tFalse != 4 {
		t.Fatalf("hasOverview complement: %d+%d != 4", tTrue, tFalse)
	}

	// --- hasOfficialRating ---
	// true: movie + 2 series have ratings; bare does not. Expect 3.
	got, total, err = st.QueryItems(ItemFilter{HasOfficialRating: boolPtr(true), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(got) != 3 {
		t.Fatalf("hasOfficialRating=true: expected 3, got total=%d len=%d", total, len(got))
	}
	// false: only bare. Expect 1.
	got, total, err = st.QueryItems(ItemFilter{HasOfficialRating: boolPtr(false), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != bareID {
		t.Fatalf("hasOfficialRating=false: expected only Bare, got total=%d", total)
	}
	_, tTrue, _ = st.QueryItems(ItemFilter{HasOfficialRating: boolPtr(true), AllowedLibraryIDs: lib})
	_, tFalse, _ = st.QueryItems(ItemFilter{HasOfficialRating: boolPtr(false), AllowedLibraryIDs: lib})
	if tTrue+tFalse != 4 {
		t.Fatalf("hasOfficialRating complement: %d+%d != 4", tTrue, tFalse)
	}

	// --- hasImdbId ---
	// true: movie + 2 series have Imdb; bare does not. Expect 3.
	got, total, err = st.QueryItems(ItemFilter{HasImdbID: boolPtr(true), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(got) != 3 {
		t.Fatalf("hasImdbId=true: expected 3, got total=%d len=%d", total, len(got))
	}
	// false: only bare. Expect 1.
	got, total, err = st.QueryItems(ItemFilter{HasImdbID: boolPtr(false), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != bareID {
		t.Fatalf("hasImdbId=false: expected only Bare, got total=%d", total)
	}
	_, tTrue, _ = st.QueryItems(ItemFilter{HasImdbID: boolPtr(true), AllowedLibraryIDs: lib})
	_, tFalse, _ = st.QueryItems(ItemFilter{HasImdbID: boolPtr(false), AllowedLibraryIDs: lib})
	if tTrue+tFalse != 4 {
		t.Fatalf("hasImdbId complement: %d+%d != 4", tTrue, tFalse)
	}

	// --- hasTmdbId ---
	// true: movie + 2 series have Tmdb; bare does not. Expect 3.
	got, total, err = st.QueryItems(ItemFilter{HasTmdbID: boolPtr(true), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("hasTmdbId=true: expected 3, got %d", total)
	}
	// false: only bare. Expect 1.
	got, total, err = st.QueryItems(ItemFilter{HasTmdbID: boolPtr(false), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != bareID {
		t.Fatalf("hasTmdbId=false: expected only Bare, got total=%d", total)
	}

	// --- hasTvdbId ---
	// true: only the 2 series have Tvdb; movie and bare do not. Expect 2.
	got, total, err = st.QueryItems(ItemFilter{HasTvdbID: boolPtr(true), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(got) != 2 {
		t.Fatalf("hasTvdbId=true: expected 2 series, got total=%d len=%d", total, len(got))
	}
	for _, it := range got {
		if it.Kind != "Series" {
			t.Fatalf("hasTvdbId=true: unexpected non-series %s", it.ID)
		}
	}
	// false: movie + bare lack Tvdb. Expect 2.
	got, total, err = st.QueryItems(ItemFilter{HasTvdbID: boolPtr(false), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(got) != 2 {
		t.Fatalf("hasTvdbId=false: expected movie+bare, got total=%d len=%d", total, len(got))
	}
	for _, it := range got {
		if it.ID == serAID || it.ID == serBID {
			t.Fatalf("hasTvdbId=false: series %s should have Tvdb", it.ID)
		}
	}
	_, tTrue, _ = st.QueryItems(ItemFilter{HasTvdbID: boolPtr(true), AllowedLibraryIDs: lib})
	_, tFalse, _ = st.QueryItems(ItemFilter{HasTvdbID: boolPtr(false), AllowedLibraryIDs: lib})
	if tTrue+tFalse != 4 {
		t.Fatalf("hasTvdbId complement: %d+%d != 4", tTrue, tFalse)
	}
}

// TestQueryItemsMetadataPresenceCombinedP17 verifies that tri-state filters
// compose with AND semantics and with existing filters, paging and ACL scope.
func TestQueryItemsMetadataPresenceCombinedP17(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Mix")
	otherLibID := DeterministicID("library:Other")
	if err := st.SyncLibraries([]Library{
		{ID: libID, Name: "Mix", CollectionType: "mixed", Prefix: "Mix"},
		{ID: otherLibID, Name: "Other", CollectionType: "movies", Prefix: "Other"},
	}); err != nil {
		t.Fatal(err)
	}

	movID := DeterministicID("movie:Probe")
	serID := DeterministicID("series:Probe")
	bareID := DeterministicID("movie:Bare")
	otherID := DeterministicID("movie:Other")

	for _, it := range []*Item{
		{
			ID: movID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Probe Movie",
			Overview: "Movie overview.", OfficialRating: "PG-13",
			ProviderIDs: map[string]string{"Imdb": "tt1", "Tmdb": "1"},
		},
		{
			ID: serID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Probe Series",
			Overview: "Series overview.", OfficialRating: "TV-14",
			ProviderIDs: map[string]string{"Imdb": "tt2", "Tmdb": "2", "Tvdb": "3"},
		},
		{ID: bareID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Bare"},
		{
			ID: otherID, LibraryID: otherLibID, ParentID: otherLibID, Kind: "Movie", Name: "Other Lib Movie",
			Overview: "Other overview.",
		},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	lib := []string{libID}

	// hasOverview=true + hasTvdbId=true: only the series has both.
	got, total, err := st.QueryItems(ItemFilter{
		HasOverview: boolPtr(true), HasTvdbID: boolPtr(true),
		AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != serID {
		t.Fatalf("hasOverview+hasTvdbId=true: expected only series, got total=%d", total)
	}

	// hasOverview=true + hasTvdbId=false: movie has overview but no Tvdb.
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: boolPtr(true), HasTvdbID: boolPtr(false),
		AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != movID {
		t.Fatalf("hasOverview=true+hasTvdbId=false: expected only movie, got total=%d", total)
	}

	// hasOverview=false + hasImdbId=false: only bare has neither.
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: boolPtr(false), HasImdbID: boolPtr(false),
		AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != bareID {
		t.Fatalf("hasOverview=false+hasImdbId=false: expected only bare, got total=%d", total)
	}

	// Combined with includeItemTypes: hasOverview=true + kind=Movie.
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: boolPtr(true), IncludeKinds: []string{"Movie"},
		AllowedLibraryIDs: lib,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != movID {
		t.Fatalf("hasOverview=true+kind=Movie: expected only movie, got total=%d", total)
	}

	// ACL scoping: other library's item must not leak through.
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: boolPtr(true), AllowedLibraryIDs: []string{otherLibID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != otherID {
		t.Fatalf("ACL scope: expected only other-lib movie, got total=%d", total)
	}

	// Paging: hasOverview=true&limit=1 returns 1 item, total reflects full match.
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: boolPtr(true), AllowedLibraryIDs: lib, Limit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(got) != 1 {
		t.Fatalf("paging: expected total=2 len=1, got total=%d len=%d", total, len(got))
	}

	// SkipTotalCount: total equals page length.
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: boolPtr(true), AllowedLibraryIDs: lib, SkipTotalCount: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != len(got) {
		t.Fatalf("SkipTotalCount: expected total=%d, got %d", len(got), total)
	}
}

// TestQueryItemsProviderIDJsonEdgeCasesP17 verifies provider-ID presence
// filters against empty JSON objects, unrelated provider keys, and the
// false polarity on items with partial provider coverage.
func TestQueryItemsProviderIDJsonEdgeCasesP17(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:M")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "M", CollectionType: "movies", Prefix: "M"}}); err != nil {
		t.Fatal(err)
	}

	emptyID := DeterministicID("movie:M/Empty")
	anilistID := DeterministicID("movie:M/Anilist")
	imdbOnlyID := DeterministicID("movie:M/ImdbOnly")
	allID := DeterministicID("movie:M/All")

	for _, it := range []*Item{
		{ID: emptyID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Empty", ProviderIDs: map[string]string{}},
		{ID: anilistID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Anilist", ProviderIDs: map[string]string{"AniList": "12345"}},
		{ID: imdbOnlyID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "ImdbOnly", ProviderIDs: map[string]string{"Imdb": "tt1"}},
		{ID: allID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "All", ProviderIDs: map[string]string{"Imdb": "tt2", "Tmdb": "2", "Tvdb": "3"}},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	lib := []string{libID}

	// hasImdbId=true: imdbOnly + all. Expect 2.
	got, total, err := st.QueryItems(ItemFilter{HasImdbID: boolPtr(true), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("hasImdbId=true: expected 2, got %d", total)
	}

	// hasImdbId=false: empty + anilist (no Imdb key). Expect 2.
	got, total, err = st.QueryItems(ItemFilter{HasImdbID: boolPtr(false), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("hasImdbId=false: expected 2 (empty+anilist), got %d", total)
	}
	for _, it := range got {
		if it.ID == imdbOnlyID || it.ID == allID {
			t.Fatalf("hasImdbId=false: item %s has Imdb but was returned", it.ID)
		}
	}

	// hasTmdbId=true: only all. Expect 1.
	got, total, err = st.QueryItems(ItemFilter{HasTmdbID: boolPtr(true), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != allID {
		t.Fatalf("hasTmdbId=true: expected only All, got total=%d", total)
	}

	// hasTmdbId=false: empty + anilist + imdbOnly. Expect 3.
	got, total, err = st.QueryItems(ItemFilter{HasTmdbID: boolPtr(false), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("hasTmdbId=false: expected 3, got %d", total)
	}

	// hasTvdbId=true: only all. Expect 1.
	got, total, err = st.QueryItems(ItemFilter{HasTvdbID: boolPtr(true), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != allID {
		t.Fatalf("hasTvdbId=true: expected only All, got total=%d", total)
	}

	// hasTvdbId=false: empty + anilist + imdbOnly. Expect 3.
	got, total, err = st.QueryItems(ItemFilter{HasTvdbID: boolPtr(false), AllowedLibraryIDs: lib})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("hasTvdbId=false: expected 3, got %d", total)
	}

	// Complement checks for every provider filter.
	for _, tc := range []struct {
		name  string
		field func(*ItemFilter, *bool)
	}{
		{"Imdb", func(f *ItemFilter, v *bool) { f.HasImdbID = v }},
		{"Tmdb", func(f *ItemFilter, v *bool) { f.HasTmdbID = v }},
		{"Tvdb", func(f *ItemFilter, v *bool) { f.HasTvdbID = v }},
	} {
		fTrue := ItemFilter{AllowedLibraryIDs: lib}
		tc.field(&fTrue, boolPtr(true))
		_, tT, _ := st.QueryItems(fTrue)
		fFalse := ItemFilter{AllowedLibraryIDs: lib}
		tc.field(&fFalse, boolPtr(false))
		_, tF, _ := st.QueryItems(fFalse)
		if tT+tF != 4 {
			t.Fatalf("has%sId complement: %d+%d != 4", tc.name, tT, tF)
		}
	}
}
