package store

import (
	"testing"
)

// TestQueryItemsMetadataPresenceP17 verifies the hasOverview, hasOfficialRating,
// hasImdbId, hasTmdbId and hasTvdbId filters added for GET /Items parity.
// Each filter must include only items carrying the attribute and must compose
// with the existing ACL/library scoping and paging semantics.
func TestQueryItemsMetadataPresenceP17(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Shows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatal(err)
	}

	// Series A: full metadata (overview, rating, Imdb+Tvdb).
	serA := DeterministicID("series:Shows/Alpha")
	// Series B: no overview, no rating, no provider IDs.
	serB := DeterministicID("series:Shows/Beta")
	// Series C: overview + rating, Tmdb only.
	serC := DeterministicID("series:Shows/Gamma")
	// Movie D: overview only, Imdb only.
	movD := DeterministicID("movie:Movies/Delta")

	items := []*Item{
		{
			ID: serA, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Alpha",
			Overview: "A crime drama.", OfficialRating: "TV-14",
			ProviderIDs: map[string]string{"Imdb": "tt0000001", "Tvdb": "100001"},
		},
		{
			ID: serB, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Beta",
		},
		{
			ID: serC, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Gamma",
			Overview: "A sci-fi show.", OfficialRating: "TV-MA",
			ProviderIDs: map[string]string{"Tmdb": "200002"},
		},
		{
			ID: movD, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Delta",
			Overview:    "A movie.",
			ProviderIDs: map[string]string{"Imdb": "tt0000004"},
		},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	trueVal := true

	// hasOverview=true returns only items with a non-empty overview.
	got, total, err := st.QueryItems(ItemFilter{HasOverview: &trueVal, AllowedLibraryIDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(got) != 3 {
		t.Fatalf("hasOverview: expected 3, got total=%d len=%d", total, len(got))
	}
	for _, it := range got {
		if it.ID == serB {
			t.Fatal("hasOverview: Beta has no overview but was returned")
		}
	}

	// hasOfficialRating=true returns only items with a non-empty official rating.
	got, total, err = st.QueryItems(ItemFilter{HasOfficialRating: &trueVal, AllowedLibraryIDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(got) != 2 {
		t.Fatalf("hasOfficialRating: expected 2, got total=%d len=%d", total, len(got))
	}
	for _, it := range got {
		if it.ID != serA && it.ID != serC {
			t.Fatalf("hasOfficialRating: unexpected item %s", it.ID)
		}
	}

	// hasImdbId=true returns only items with an Imdb provider ID.
	got, total, err = st.QueryItems(ItemFilter{HasImdbID: &trueVal, AllowedLibraryIDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(got) != 2 {
		t.Fatalf("hasImdbId: expected 2, got total=%d len=%d", total, len(got))
	}
	for _, it := range got {
		if it.ID != serA && it.ID != movD {
			t.Fatalf("hasImdbId: unexpected item %s", it.ID)
		}
	}

	// hasTmdbId=true returns only items with a Tmdb provider ID.
	got, total, err = st.QueryItems(ItemFilter{HasTmdbID: &trueVal, AllowedLibraryIDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(got) != 1 || got[0].ID != serC {
		t.Fatalf("hasTmdbId: expected only Gamma, got total=%d items=%v", total, got)
	}

	// hasTvdbId=true returns only items with a Tvdb provider ID.
	got, total, err = st.QueryItems(ItemFilter{HasTvdbID: &trueVal, AllowedLibraryIDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(got) != 1 || got[0].ID != serA {
		t.Fatalf("hasTvdbId: expected only Alpha, got total=%d items=%v", total, len(got))
	}

	// Combined: hasOverview + hasImdbId returns items with both.
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: &trueVal, HasImdbID: &trueVal,
		AllowedLibraryIDs: []string{libID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(got) != 2 {
		t.Fatalf("hasOverview+hasImdbId: expected 2, got total=%d len=%d", total, len(got))
	}
	for _, it := range got {
		if it.ID != serA && it.ID != movD {
			t.Fatalf("hasOverview+hasImdbId: unexpected item %s", it.ID)
		}
	}

	// ACL scoping: a filter with no AllowedLibraryIDs still returns everything,
	// but a restricted library list must exclude items outside it.
	otherLib := DeterministicID("library:Other")
	if err := st.SyncLibraries([]Library{
		{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{ID: otherLib, Name: "Other", CollectionType: "movies", Prefix: "Other"},
	}); err != nil {
		t.Fatal(err)
	}
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: &trueVal, AllowedLibraryIDs: []string{otherLib},
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(got) != 0 {
		t.Fatalf("ACL scope: expected 0 items in other library, got total=%d len=%d", total, len(got))
	}

	// Paging: limit=1 returns 1 item with total reflecting the full match count.
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: &trueVal, AllowedLibraryIDs: []string{libID}, Limit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(got) != 1 {
		t.Fatalf("paging: expected total=3 len=1, got total=%d len=%d", total, len(got))
	}

	// SkipTotalCount: total equals page length, no COUNT(*) scan.
	got, total, err = st.QueryItems(ItemFilter{
		HasOverview: &trueVal, AllowedLibraryIDs: []string{libID}, SkipTotalCount: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != len(got) {
		t.Fatalf("SkipTotalCount: expected total=%d (page length), got %d", len(got), total)
	}

	// Nil pointer (param absent) must not filter anything.
	got, total, err = st.QueryItems(ItemFilter{AllowedLibraryIDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("no filter: expected 4, got %d", total)
	}
}

// TestQueryItemsProviderIDJsonEdgeCasesP17 verifies that provider-ID presence
// filters behave correctly when provider_ids_json is empty, missing keys, or
// carries unrelated providers.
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

	trueVal := true

	// Item with empty provider IDs map (serializes to '{}').
	emptyID := DeterministicID("movie:M/Empty")
	// Item with only AniList (no Imdb/Tmdb/Tvdb).
	anilistID := DeterministicID("movie:M/Anilist")
	// Item with all three.
	allID := DeterministicID("movie:M/All")

	for _, it := range []*Item{
		{ID: emptyID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Empty", ProviderIDs: map[string]string{}},
		{ID: anilistID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Anilist", ProviderIDs: map[string]string{"AniList": "12345"}},
		{ID: allID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "All", ProviderIDs: map[string]string{"Imdb": "tt1", "Tmdb": "2", "Tvdb": "3"}},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// hasImdbId=true must match only the item with an Imdb key.
	got, total, err := st.QueryItems(ItemFilter{HasImdbID: &trueVal, AllowedLibraryIDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != allID {
		t.Fatalf("hasImdbId edge: expected only All, got total=%d", total)
	}

	// hasTmdbId=true must match only the item with a Tmdb key.
	got, total, err = st.QueryItems(ItemFilter{HasTmdbID: &trueVal, AllowedLibraryIDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != allID {
		t.Fatalf("hasTmdbId edge: expected only All, got total=%d", total)
	}

	// hasTvdbId=true must match only the item with a Tvdb key.
	got, total, err = st.QueryItems(ItemFilter{HasTvdbID: &trueVal, AllowedLibraryIDs: []string{libID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != allID {
		t.Fatalf("hasTvdbId edge: expected only All, got total=%d", total)
	}

	// An item with only AniList must not match any of the three filters.
	got, total, err = st.QueryItems(ItemFilter{
		HasImdbID: &trueVal, HasTmdbID: &trueVal, HasTvdbID: &trueVal,
		AllowedLibraryIDs: []string{libID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || got[0].ID != allID {
		t.Fatalf("all three: expected only All, got total=%d", total)
	}
}
