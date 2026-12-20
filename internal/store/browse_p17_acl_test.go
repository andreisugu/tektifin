package store

import (
	"testing"
)

// setupBrowseP17ACLScope creates a store with two libraries: an allowed one and
// a hidden one. Items in the hidden library carry unique facet values so we can
// prove they leak (or don't) through the paged facet/people queries.
func setupBrowseP17ACLScope(t *testing.T) (*Store, string, string) {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}

	allowedLib := DeterministicID("library:Allowed")
	hiddenLib := DeterministicID("library:Hidden")
	_ = st.SyncLibraries([]Library{
		{ID: allowedLib, Name: "Allowed", CollectionType: "movies", Prefix: "Allowed"},
		{ID: hiddenLib, Name: "Hidden", CollectionType: "movies", Prefix: "Hidden"},
	})

	// Allowed library: G-rated movie with common facets.
	_ = st.UpsertItem(&Item{
		ID: DeterministicID("movie:AllowedA"), LibraryID: allowedLib, Kind: "Movie",
		Name: "Allowed Movie", OfficialRating: "G",
		Genres:  []string{"Drama"},
		Studios: []string{"Allowed Studio"},
		People: []Person{
			{Name: "Allowed Actor", Type: "Actor"},
		},
	})

	// Hidden library: R-rated movie with secret facets that must never leak.
	_ = st.UpsertItem(&Item{
		ID: DeterministicID("movie:HiddenA"), LibraryID: hiddenLib, Kind: "Movie",
		Name: "Hidden Movie", OfficialRating: "R",
		Genres:  []string{"SecretGenre"},
		Studios: []string{"SecretStudio"},
		People: []Person{
			{Name: "Secret Person", Type: "Actor"},
		},
	})

	// Allowed library but above a PG cap: R-rated movie in the allowed library.
	_ = st.UpsertItem(&Item{
		ID: DeterministicID("movie:AllowedR"), LibraryID: allowedLib, Kind: "Movie",
		Name: "Allowed R Movie", OfficialRating: "R",
		Genres:  []string{"AdultGenre"},
		Studios: []string{"AdultStudio"},
		People: []Person{
			{Name: "Adult Person", Type: "Actor"},
		},
	})

	return st, allowedLib, hiddenLib
}

func genreNames(genres []string) map[string]bool {
	m := make(map[string]bool, len(genres))
	for _, g := range genres {
		m[g] = true
	}
	return m
}

func studioNames(studios []string) map[string]bool {
	m := make(map[string]bool, len(studios))
	for _, s := range studios {
		m[s] = true
	}
	return m
}

func personNames(people []Person) map[string]bool {
	m := make(map[string]bool, len(people))
	for _, p := range people {
		m[p.Name] = true
	}
	return m
}

// TestBrowseP17ACLGenresAllowedLibraries proves ListGenresPaged restricts facets
// to AllowedLibraryIDs: a hidden library's unique genre must not appear.
func TestBrowseP17ACLGenresAllowedLibraries(t *testing.T) {
	st, allowedLib, _ := setupBrowseP17ACLScope(t)
	defer st.Close()

	// No restriction: all genres visible.
	all, _, err := st.ListGenresPaged("", GenreFilter{}, false)
	if err != nil {
		t.Fatal(err)
	}
	allSet := genreNames(all)
	if !allSet["SecretGenre"] {
		t.Fatal("unrestricted query should include SecretGenre from hidden library")
	}

	// Restricted to allowed library only: SecretGenre must be gone.
	restricted, _, err := st.ListGenresPaged("", GenreFilter{
		AllowedLibraryIDs: []string{allowedLib},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	restrictedSet := genreNames(restricted)
	if restrictedSet["SecretGenre"] {
		t.Fatal("restricted query leaked SecretGenre from hidden library")
	}
	if !restrictedSet["Drama"] {
		t.Fatal("restricted query should still include Drama from allowed library")
	}
	// AdultGenre is in the allowed library, so it survives a library-only filter.
	if !restrictedSet["AdultGenre"] {
		t.Fatal("library-only filter should still include AdultGenre from allowed library")
	}
}

// TestBrowseP17ACLGenresParentalCap proves ListGenresPaged respects
// MaxParentalRating: an R-rated item's unique genre must not appear under a PG cap.
func TestBrowseP17ACLGenresParentalCap(t *testing.T) {
	st, allowedLib, _ := setupBrowseP17ACLScope(t)
	defer st.Close()

	// PG cap (level 5): R-rated items (level 9) must be excluded.
	capped, _, err := st.ListGenresPaged("", GenreFilter{
		AllowedLibraryIDs: []string{allowedLib},
		MaxParentalRating: 5,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	cappedSet := genreNames(capped)
	if cappedSet["AdultGenre"] {
		t.Fatal("PG-capped query leaked AdultGenre from R-rated item")
	}
	if cappedSet["SecretGenre"] {
		t.Fatal("PG-capped query leaked SecretGenre from hidden R-rated item")
	}
	if !cappedSet["Drama"] {
		t.Fatal("PG-capped query should still include Drama from G-rated item")
	}
}

// TestBrowseP17ACLGenresParentIDCannotBypass proves that an explicit parentId
// pointing at a hidden library does not bypass AllowedLibraryIDs: the AND of
// library IN (allowed) and library = parentId yields zero rows.
func TestBrowseP17ACLGenresParentIDCannotBypass(t *testing.T) {
	st, allowedLib, hiddenLib := setupBrowseP17ACLScope(t)
	defer st.Close()

	// parentId = hidden library, but allowed = only the allowed library.
	// The subquery ANDs both predicates, so nothing should match.
	genres, _, err := st.ListGenresPaged(hiddenLib, GenreFilter{
		AllowedLibraryIDs: []string{allowedLib},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(genres) != 0 {
		t.Fatalf("parentId on hidden library should yield zero genres under allowed-library restriction, got %v", genres)
	}

	// parentId = allowed library, allowed = allowed library: works as expected.
	genres, _, err = st.ListGenresPaged(allowedLib, GenreFilter{
		AllowedLibraryIDs: []string{allowedLib},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	set := genreNames(genres)
	if !set["Drama"] {
		t.Fatal("parentId on allowed library should include Drama")
	}
	if set["SecretGenre"] {
		t.Fatal("parentId on allowed library must not leak SecretGenre from hidden library")
	}
}

// TestBrowseP17ACLStudiosAllowedLibraries proves ListStudiosPaged restricts
// studios to AllowedLibraryIDs.
func TestBrowseP17ACLStudiosAllowedLibraries(t *testing.T) {
	st, allowedLib, _ := setupBrowseP17ACLScope(t)
	defer st.Close()

	restricted, _, err := st.ListStudiosPaged("", StudioFilter{
		AllowedLibraryIDs: []string{allowedLib},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	set := studioNames(restricted)
	if set["SecretStudio"] {
		t.Fatal("restricted query leaked SecretStudio from hidden library")
	}
	if !set["Allowed Studio"] {
		t.Fatal("restricted query should include Allowed Studio")
	}
}

// TestBrowseP17ACLStudiosParentalCap proves ListStudiosPaged respects
// MaxParentalRating.
func TestBrowseP17ACLStudiosParentalCap(t *testing.T) {
	st, allowedLib, _ := setupBrowseP17ACLScope(t)
	defer st.Close()

	capped, _, err := st.ListStudiosPaged("", StudioFilter{
		AllowedLibraryIDs: []string{allowedLib},
		MaxParentalRating: 5,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	set := studioNames(capped)
	if set["AdultStudio"] {
		t.Fatal("PG-capped query leaked AdultStudio from R-rated item")
	}
	if !set["Allowed Studio"] {
		t.Fatal("PG-capped query should still include Allowed Studio from G-rated item")
	}
}

// TestBrowseP17ACLPeopleAllowedLibraries proves ListPeoplePaged restricts people
// to AllowedLibraryIDs.
func TestBrowseP17ACLPeopleAllowedLibraries(t *testing.T) {
	st, allowedLib, _ := setupBrowseP17ACLScope(t)
	defer st.Close()

	restricted, _, err := st.ListPeoplePaged(PersonFilter{
		AllowedLibraryIDs: []string{allowedLib},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	set := personNames(restricted)
	if set["Secret Person"] {
		t.Fatal("restricted query leaked Secret Person from hidden library")
	}
	if !set["Allowed Actor"] {
		t.Fatal("restricted query should include Allowed Actor")
	}
}

// TestBrowseP17ACLPeopleParentalCap proves ListPeoplePaged respects
// MaxParentalRating.
func TestBrowseP17ACLPeopleParentalCap(t *testing.T) {
	st, allowedLib, _ := setupBrowseP17ACLScope(t)
	defer st.Close()

	capped, _, err := st.ListPeoplePaged(PersonFilter{
		AllowedLibraryIDs: []string{allowedLib},
		MaxParentalRating: 5,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	set := personNames(capped)
	if set["Adult Person"] {
		t.Fatal("PG-capped query leaked Adult Person from R-rated item")
	}
	if set["Secret Person"] {
		t.Fatal("PG-capped query leaked Secret Person from hidden R-rated item")
	}
	if !set["Allowed Actor"] {
		t.Fatal("PG-capped query should still include Allowed Actor from G-rated item")
	}
}

// TestBrowseP17ACLTotalCountRespectsScope proves the withTotal count query also
// applies the ACL predicates, so TotalRecordCount does not leak hidden facets.
func TestBrowseP17ACLTotalCountRespectsScope(t *testing.T) {
	st, allowedLib, _ := setupBrowseP17ACLScope(t)
	defer st.Close()

	_, totalAll, err := st.ListGenresPaged("", GenreFilter{}, true)
	if err != nil {
		t.Fatal(err)
	}
	_, totalRestricted, err := st.ListGenresPaged("", GenreFilter{
		AllowedLibraryIDs: []string{allowedLib},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if totalRestricted >= totalAll {
		t.Fatalf("restricted total (%d) should be less than unrestricted total (%d)", totalRestricted, totalAll)
	}

	_, peopleAll, err := st.ListPeoplePaged(PersonFilter{}, true)
	if err != nil {
		t.Fatal(err)
	}
	_, peopleRestricted, err := st.ListPeoplePaged(PersonFilter{
		AllowedLibraryIDs: []string{allowedLib},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if peopleRestricted >= peopleAll {
		t.Fatalf("restricted people total (%d) should be less than unrestricted total (%d)", peopleRestricted, peopleAll)
	}
}
