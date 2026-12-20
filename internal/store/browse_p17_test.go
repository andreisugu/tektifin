package store

import (
	"testing"
)

// TestBrowseP17ListGenresFilters tests the extended ListGenres with searchTerm,
// name filters, sorting, and pagination.
func TestBrowseP17ListGenresFilters(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Test")
	_ = st.SyncLibraries([]Library{{ID: libID, Name: "Test", CollectionType: "movies", Prefix: "Test"}})

	// Create items with various genres
	items := []*Item{
		{ID: DeterministicID("movie:A"), LibraryID: libID, Kind: "Movie", Name: "Alpha", Genres: []string{"Action", "Drama"}},
		{ID: DeterministicID("movie:B"), LibraryID: libID, Kind: "Movie", Name: "Beta", Genres: []string{"Comedy", "Drama"}},
		{ID: DeterministicID("movie:C"), LibraryID: libID, Kind: "Movie", Name: "Gamma", Genres: []string{"Action", "Horror"}},
		{ID: DeterministicID("movie:D"), LibraryID: libID, Kind: "Movie", Name: "Delta", Genres: []string{"Sci-Fi"}},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// Test 1: Basic list (should return all distinct genres sorted)
	genres, err := st.ListGenres("")
	if err != nil {
		t.Fatal(err)
	}
	// Should have: Action, Comedy, Drama, Horror, Sci-Fi (sorted case-insensitively)
	if len(genres) != 5 {
		t.Fatalf("expected 5 genres, got %d: %v", len(genres), genres)
	}

	// Test 2: searchTerm filter
	filtered, err := st.ListGenresFiltered("", GenreFilter{
		SearchTerm: "act",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filtered[0] != "Action" {
		t.Fatalf("searchTerm 'act' should match only 'Action', got %v", filtered)
	}

	// Test 3: nameStartsWith filter
	startsWith, err := st.ListGenresFiltered("", GenreFilter{
		NameStartsWith: "D",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Should match: Drama (D-r), but not Action, Comedy, Horror, Sci-Fi
	foundDrama := false
	for _, g := range startsWith {
		if g == "Drama" {
			foundDrama = true
		}
	}
	if !foundDrama {
		t.Fatalf("nameStartsWith 'D' should include 'Drama', got %v", startsWith)
	}

	// Test 4: Pagination with startIndex and limit
	paged, total, err := st.ListGenresPaged("", GenreFilter{
		StartIndex: 1,
		Limit:      2,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if total != 5 {
		t.Fatalf("expected total 5, got %d", total)
	}
	if len(paged) != 2 {
		t.Fatalf("expected 2 items on page, got %d: %v", len(paged), paged)
	}

	// Test 5: Sorting descending
	desc, _, err := st.ListGenresPaged("", GenreFilter{
		SortOrder: "Descending",
		Limit:     10,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(desc) != 5 {
		t.Fatalf("expected 5 genres, got %d", len(desc))
	}
	// First should be the last alphabetically (Sci-Fi > Horror > Drama > Comedy > Action)
	if desc[0] != "Sci-Fi" {
		t.Fatalf("descending sort should start with 'Sci-Fi', got %v", desc)
	}
}

// TestBrowseP17ListStudiosFilters tests the extended ListStudios.
func TestBrowseP17ListStudiosFilters(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Test")
	_ = st.SyncLibraries([]Library{{ID: libID, Name: "Test", CollectionType: "movies", Prefix: "Test"}})

	items := []*Item{
		{ID: DeterministicID("movie:A"), LibraryID: libID, Kind: "Movie", Name: "Alpha", Studios: []string{"Warner Bros", "Paramount"}},
		{ID: DeterministicID("movie:B"), LibraryID: libID, Kind: "Movie", Name: "Beta", Studios: []string{"Universal", "Warner Bros"}},
		{ID: DeterministicID("movie:C"), LibraryID: libID, Kind: "Movie", Name: "Gamma", Studios: []string{"Disney"}},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// Test searchTerm
	filtered, err := st.ListStudiosFiltered("", StudioFilter{
		SearchTerm: "warner",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filtered[0] != "Warner Bros" {
		t.Fatalf("searchTerm 'warner' should match only 'Warner Bros', got %v", filtered)
	}

	// Test pagination
	paged, total, err := st.ListStudiosPaged("", StudioFilter{
		StartIndex: 0,
		Limit:      2,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 { // Disney, Paramount, Universal, Warner Bros
		t.Fatalf("expected total 4, got %d", total)
	}
	if len(paged) != 2 {
		t.Fatalf("expected 2 items, got %d", len(paged))
	}
}

// TestBrowseP17ListPeopleExtended tests the extended ListPeople with
// personTypes, excludePersonTypes, appearsInItemId, and pagination.
func TestBrowseP17ListPeopleExtended(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Test")
	_ = st.SyncLibraries([]Library{{ID: libID, Name: "Test", CollectionType: "movies", Prefix: "Test"}})

	movieID := DeterministicID("movie:A")
	items := []*Item{
		{
			ID: movieID, LibraryID: libID, Kind: "Movie", Name: "Alpha",
			People: []Person{
				{Name: "Alice Actor", Role: "Lead", Type: "Actor"},
				{Name: "Bob Director", Role: "", Type: "Director"},
			},
		},
		{
			ID: DeterministicID("movie:B"), LibraryID: libID, Kind: "Movie", Name: "Beta",
			People: []Person{
				{Name: "Charlie Actor", Role: "Supporting", Type: "Actor"},
				{Name: "Dave Director", Role: "", Type: "Director"},
			},
		},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// Test 1: Filter by personTypes=Actor
	actors, err := st.ListPeopleFiltered(PersonFilter{
		PersonTypes: []string{"Actor"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(actors) != 2 {
		t.Fatalf("expected 2 actors, got %d: %v", len(actors), actors)
	}
	for _, p := range actors {
		if p.Type != "Actor" {
			t.Fatalf("expected only Actors, got %s", p.Type)
		}
	}

	// Test 2: Filter by excludePersonTypes=Director
	nonDirectors, err := st.ListPeopleFiltered(PersonFilter{
		ExcludePersonTypes: []string{"Director"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(nonDirectors) != 2 {
		t.Fatalf("expected 2 non-directors, got %d", len(nonDirectors))
	}

	// Test 3: appearsInItemId filter
	inMovie, err := st.ListPeopleFiltered(PersonFilter{
		AppearsInItemID: movieID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(inMovie) != 2 {
		t.Fatalf("expected 2 people in movie A, got %d", len(inMovie))
	}

	// Test 4: Pagination
	paged, total, err := st.ListPeoplePaged(PersonFilter{
		StartIndex: 0,
		Limit:      2,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if total != 4 {
		t.Fatalf("expected total 4 people, got %d", total)
	}
	if len(paged) != 2 {
		t.Fatalf("expected 2 people on page, got %d", len(paged))
	}

	// Test 5: searchTerm still works
	searched, err := st.ListPeopleFiltered(PersonFilter{
		SearchTerm: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(searched) != 1 || searched[0].Name != "Alice Actor" {
		t.Fatalf("expected Alice Actor, got %v", searched)
	}
}

// TestBrowseP17QueryItemsForSearchHints tests QueryItems with the additional
// filters needed for Search/Hints.
func TestBrowseP17QueryItemsForSearchHints(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Test")
	_ = st.SyncLibraries([]Library{{ID: libID, Name: "Test", CollectionType: "tvshows", Prefix: "Test"}})

	seriesID := DeterministicID("series:Show1")
	items := []*Item{
		{ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Breaking Bad", Year: 2008},
		{ID: DeterministicID("movie:A"), LibraryID: libID, Kind: "Movie", Name: "The Dark Knight", Year: 2008},
		{ID: DeterministicID("episode:A"), LibraryID: libID, ParentID: seriesID, SeriesID: seriesID, Kind: "Episode", Name: "Pilot", SeasonNum: 1, EpisodeNum: 1},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// Test 1: Search with parentId filter
	_, total, err := st.QueryItems(ItemFilter{
		SearchTerm: "breaking",
		ParentID:   libID,
		Limit:      10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total < 1 {
		t.Fatalf("expected at least 1 result for 'breaking', got %d", total)
	}

	// Test 2: isMovie filter (using IncludeKinds)
	movies, _, err := st.QueryItems(ItemFilter{
		IncludeKinds: []string{"Movie"},
		Limit:        10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(movies) != 1 || movies[0].Kind != "Movie" {
		t.Fatalf("expected 1 movie, got %d", len(movies))
	}

	// Test 3: isSeries filter
	series, _, err := st.QueryItems(ItemFilter{
		IncludeKinds: []string{"Series"},
		Limit:        10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || series[0].Kind != "Series" {
		t.Fatalf("expected 1 series, got %d", len(series))
	}

	// Test 4: Pagination with StartIndex
	paged, total, err := st.QueryItems(ItemFilter{
		StartIndex: 0,
		Limit:      1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if total < 3 {
		t.Fatalf("expected total >= 3, got %d", total)
	}
	if len(paged) != 1 {
		t.Fatalf("expected 1 item on page, got %d", len(paged))
	}
}
