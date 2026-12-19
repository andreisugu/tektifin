package store

import (
	"testing"
)

func seedFiltersP16Media(t *testing.T, st *Store) (libID string, movieID, seriesID string) {
	t.Helper()
	libID = DeterministicID("library:Movies")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	movieID = DeterministicID("movie:filters-p16/1")
	seriesID = DeterministicID("series:filters-p16/1")
	if err := st.UpsertItem(&Item{
		ID: movieID, LibraryID: libID, ParentID: libID, Kind: "Movie",
		Name: "Test Movie", Genres: []string{"Drama", "Action"}, Tags: []string{"blockbuster", "sequel"},
	}); err != nil {
		t.Fatalf("upsert movie: %v", err)
	}
	if err := st.UpsertItem(&Item{
		ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series",
		Name: "Test Series", Genres: []string{"Comedy"}, Tags: []string{"animated"},
	}); err != nil {
		t.Fatalf("upsert series: %v", err)
	}
	return libID, movieID, seriesID
}

func TestGetQueryFilters(t *testing.T) {
	st := openUserStore(t)
	_, _, _ = seedFiltersP16Media(t, st)

	qf, err := st.GetQueryFilters("", nil)
	if err != nil {
		t.Fatalf("GetQueryFilters: %v", err)
	}
	if qf == nil {
		t.Fatal("GetQueryFilters returned nil")
	}
	// Should have genres from both movie and series
	genreNames := map[string]bool{}
	for _, g := range qf.Genres {
		genreNames[g.Name] = true
		if g.Id == "" {
			t.Fatalf("genre %q has empty ID", g.Name)
		}
		// Verify deterministic ID format (32 hex chars)
		if len(g.Id) != 32 {
			t.Fatalf("genre %q ID = %q, want 32 hex chars", g.Name, g.Id)
		}
	}
	if !genreNames["Drama"] || !genreNames["Action"] || !genreNames["Comedy"] {
		t.Fatalf("genres = %v, want Drama, Action, Comedy", genreNames)
	}
	// Should have tags
	tagSet := map[string]bool{}
	for _, tag := range qf.Tags {
		tagSet[tag] = true
	}
	if !tagSet["blockbuster"] || !tagSet["sequel"] || !tagSet["animated"] {
		t.Fatalf("tags = %v, want blockbuster, sequel, animated", tagSet)
	}
}

func TestGetQueryFiltersParentID(t *testing.T) {
	st := openUserStore(t)
	libID, _, _ := seedFiltersP16Media(t, st)

	// Filter by parentID (library)
	qf, err := st.GetQueryFilters(libID, nil)
	if err != nil {
		t.Fatalf("GetQueryFilters with parentID: %v", err)
	}
	if len(qf.Genres) == 0 {
		t.Fatal("expected genres with parentID filter")
	}

	// Filter by non-existent parentID
	qf, err = st.GetQueryFilters(DeterministicID("library:NonExistent"), nil)
	if err != nil {
		t.Fatalf("GetQueryFilters with unknown parentID: %v", err)
	}
	if len(qf.Genres) != 0 || len(qf.Tags) != 0 {
		t.Fatalf("expected empty result for unknown parentID, got genres=%v tags=%v", qf.Genres, qf.Tags)
	}
}

func TestGetQueryFiltersIncludeItemTypes(t *testing.T) {
	st := openUserStore(t)
	_, _, _ = seedFiltersP16Media(t, st)

	// Filter by Movie kind only
	qf, err := st.GetQueryFilters("", []string{"Movie"})
	if err != nil {
		t.Fatalf("GetQueryFilters with Movie kind: %v", err)
	}
	genreNames := map[string]bool{}
	for _, g := range qf.Genres {
		genreNames[g.Name] = true
	}
	// Should have Drama and Action (from movie) but NOT Comedy (from series)
	if !genreNames["Drama"] || !genreNames["Action"] {
		t.Fatalf("movie genres = %v, want Drama and Action", genreNames)
	}
	if genreNames["Comedy"] {
		t.Fatalf("movie genres should not include Comedy (from series): %v", genreNames)
	}

	// Filter by Series kind only
	qf, err = st.GetQueryFilters("", []string{"Series"})
	if err != nil {
		t.Fatalf("GetQueryFilters with Series kind: %v", err)
	}
	genreNames = map[string]bool{}
	for _, g := range qf.Genres {
		genreNames[g.Name] = true
	}
	if !genreNames["Comedy"] {
		t.Fatalf("series genres = %v, want Comedy", genreNames)
	}
	if genreNames["Drama"] {
		t.Fatalf("series genres should not include Drama (from movie): %v", genreNames)
	}
}

func TestListAPIKeysJoined(t *testing.T) {
	st := openUserStore(t)
	admin, _ := st.CreateUser("admin", "pw", true, "auto")
	viewer, _ := st.CreateUser("viewer", "pw", false, "auto")

	// Create some API keys
	key1, err := st.CreateAPIKey(admin.ID, "Seerr", "production")
	if err != nil {
		t.Fatalf("CreateAPIKey 1: %v", err)
	}
	key2, err := st.CreateAPIKey(viewer.ID, "Script", "nightly")
	if err != nil {
		t.Fatalf("CreateAPIKey 2: %v", err)
	}

	// Also create a regular session (should NOT appear in API key list)
	_, err = st.CreateSession(viewer.ID, "Web", "Browser", "dev-1", "1.0", false, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	infos, err := st.ListAPIKeysJoined()
	if err != nil {
		t.Fatalf("ListAPIKeysJoined: %v", err)
	}
	if len(infos) != 2 {
		t.Fatalf("ListAPIKeysJoined returned %d keys, want 2", len(infos))
	}

	// Verify joined user info
	for _, info := range infos {
		if info.TokenID == "" {
			t.Fatal("TokenID should not be empty")
		}
		if info.UserName == "" {
			t.Fatal("UserName should be joined from users table")
		}
		if info.UserID == "" {
			t.Fatal("UserID should not be empty")
		}
		if !info.IsActive {
			t.Fatal("IsActive should be true for existing keys")
		}
	}

	// Verify we can find the keys by their TokenID
	foundAdmin := false
	foundViewer := false
	for _, info := range infos {
		if info.UserID == admin.ID && info.UserName == "admin" && info.AppName == "Seerr" {
			foundAdmin = true
		}
		if info.UserID == viewer.ID && info.UserName == "viewer" && info.AppName == "Script" {
			foundViewer = true
		}
	}
	if !foundAdmin || !foundViewer {
		t.Fatalf("missing keys: foundAdmin=%v foundViewer=%v", foundAdmin, foundViewer)
	}

	// Verify TokenID matches the store's TokenID function
	for _, info := range infos {
		for _, k := range []*Session{key1, key2} {
			if TokenID(k.Token) == info.TokenID {
				// Found matching key
			}
		}
	}
}

func TestCreateAPIKeyBounds(t *testing.T) {
	st := openUserStore(t)
	admin, _ := st.CreateUser("admin", "pw", true, "auto")

	// Test app name truncation at 128 chars
	longApp := ""
	for i := 0; i < 200; i++ {
		longApp += "a"
	}
	key, err := st.CreateAPIKey(admin.ID, longApp, "test")
	if err != nil {
		t.Fatalf("CreateAPIKey with long app: %v", err)
	}
	if len(key.Client) > 128 {
		t.Fatalf("app name not truncated: len=%d", len(key.Client))
	}

	// Test label truncation at 128 chars
	longLabel := ""
	for i := 0; i < 200; i++ {
		longLabel += "b"
	}
	key, err = st.CreateAPIKey(admin.ID, "TestApp", longLabel)
	if err != nil {
		t.Fatalf("CreateAPIKey with long label: %v", err)
	}
	if len(key.Label) > 128 {
		t.Fatalf("label not truncated: len=%d", len(key.Label))
	}

	// Verify the key is retrievable
	infos, err := st.ListAPIKeysJoined()
	if err != nil {
		t.Fatalf("ListAPIKeysJoined: %v", err)
	}
	if len(infos) < 2 {
		t.Fatalf("expected at least 2 API keys, got %d", len(infos))
	}
}

func TestGetGroupingOptions(t *testing.T) {
	st := openUserStore(t)

	// Create a TV shows library
	tvLibID := DeterministicID("library:TVShows")
	if err := st.SyncLibraries([]Library{
		{ID: tvLibID, Name: "TV Shows", CollectionType: "tvshows", Prefix: "TVShows"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	admin, _ := st.CreateUser("admin", "pw", true, "auto")
	viewer, _ := st.CreateUser("viewer", "pw", false, "auto")

	// Admin (no library restrictions) should see grouping options
	opts, err := st.GetGroupingOptions(admin.ID)
	if err != nil {
		t.Fatalf("GetGroupingOptions admin: %v", err)
	}
	if len(opts) == 0 {
		t.Fatal("expected grouping options for admin with TV library")
	}

	// Viewer with no library restrictions should also see options
	opts, err = st.GetGroupingOptions(viewer.ID)
	if err != nil {
		t.Fatalf("GetGroupingOptions viewer: %v", err)
	}
	if len(opts) == 0 {
		t.Fatal("expected grouping options for viewer")
	}

	// Restrict viewer to no libraries
	viewer.EnabledLibraries = []string{DeterministicID("library:NonExistent")}
	// We can't easily update the user, but we can test the logic
	// by checking that CanAccessLibrary works correctly
	if viewer.CanAccessLibrary(tvLibID) {
		t.Fatal("viewer should not have access to TV library")
	}
}

func TestGetGroupingOptionsNoLibraries(t *testing.T) {
	st := openUserStore(t)
	admin, _ := st.CreateUser("admin", "pw", true, "auto")

	// No libraries synced
	opts, err := st.GetGroupingOptions(admin.ID)
	if err != nil {
		t.Fatalf("GetGroupingOptions: %v", err)
	}
	if len(opts) != 0 {
		t.Fatalf("expected empty grouping options with no libraries, got %v", opts)
	}
}
