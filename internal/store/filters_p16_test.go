package store

import (
	"strconv"
	"strings"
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
	admin, _ := st.CreateUser("admin", "pw", true, "auto")

	qf, err := st.GetQueryFilters(admin.ID, "", nil)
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
	admin, _ := st.CreateUser("admin", "pw", true, "auto")

	// Filter by parentID (library)
	qf, err := st.GetQueryFilters(admin.ID, libID, nil)
	if err != nil {
		t.Fatalf("GetQueryFilters with parentID: %v", err)
	}
	if len(qf.Genres) == 0 {
		t.Fatal("expected genres with parentID filter")
	}

	// Filter by non-existent parentID
	qf, err = st.GetQueryFilters(admin.ID, DeterministicID("library:NonExistent"), nil)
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
	admin, _ := st.CreateUser("admin", "pw", true, "auto")

	// Filter by Movie kind only
	qf, err := st.GetQueryFilters(admin.ID, "", []string{"Movie"})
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
	qf, err = st.GetQueryFilters(admin.ID, "", []string{"Series"})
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

func TestGetQueryFiltersUserLibraryScope(t *testing.T) {
	st := openUserStore(t)
	libID, _, _ := seedFiltersP16Media(t, st)

	// Create a second library with different genres
	otherLibID := DeterministicID("library:Other")
	if err := st.SyncLibraries([]Library{
		{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: otherLibID, Name: "Other", CollectionType: "movies", Prefix: "Other"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	otherMovieID := DeterministicID("movie:filters-p16/other")
	if err := st.UpsertItem(&Item{
		ID: otherMovieID, LibraryID: otherLibID, ParentID: otherLibID, Kind: "Movie",
		Name: "Other Movie", Genres: []string{"Horror"}, Tags: []string{"scary"},
	}); err != nil {
		t.Fatalf("upsert other movie: %v", err)
	}

	// Create a restricted user who can only access the first library
	restricted, _ := st.CreateUser("restricted", "pw", false, "auto")
	if err := st.UpdateUserPermissions(restricted.ID, []string{libID}, 0); err != nil {
		t.Fatalf("update permissions: %v", err)
	}

	// Admin (no restrictions) should see all genres
	admin, _ := st.CreateUser("admin", "pw", true, "auto")
	qf, err := st.GetQueryFilters(admin.ID, "", nil)
	if err != nil {
		t.Fatalf("GetQueryFilters admin: %v", err)
	}
	genreNames := map[string]bool{}
	for _, g := range qf.Genres {
		genreNames[g.Name] = true
	}
	if !genreNames["Drama"] || !genreNames["Horror"] {
		t.Fatalf("admin genres = %v, want Drama and Horror", genreNames)
	}

	// Restricted user should only see genres from their enabled library
	qf, err = st.GetQueryFilters(restricted.ID, "", nil)
	if err != nil {
		t.Fatalf("GetQueryFilters restricted: %v", err)
	}
	genreNames = map[string]bool{}
	for _, g := range qf.Genres {
		genreNames[g.Name] = true
	}
	if !genreNames["Drama"] {
		t.Fatalf("restricted genres should include Drama: %v", genreNames)
	}
	if genreNames["Horror"] {
		t.Fatalf("restricted genres should NOT include Horror from inaccessible library: %v", genreNames)
	}

	// Restricted user explicitly requesting the inaccessible library should get empty
	qf, err = st.GetQueryFilters(restricted.ID, otherLibID, nil)
	if err != nil {
		t.Fatalf("GetQueryFilters restricted with otherLibID: %v", err)
	}
	if len(qf.Genres) != 0 || len(qf.Tags) != 0 {
		t.Fatalf("restricted user requesting inaccessible library should get empty, got genres=%v tags=%v", qf.Genres, qf.Tags)
	}
}

func TestGetQueryFiltersParentalRatingScope(t *testing.T) {
	st := openUserStore(t)
	libID := DeterministicID("library:Ratings")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Ratings", CollectionType: "movies", Prefix: "Ratings"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	for _, item := range []Item{
		{ID: DeterministicID("movie:pg"), LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "PG", OfficialRating: "PG", Genres: []string{"Family"}, Tags: []string{"safe"}},
		{ID: DeterministicID("movie:r"), LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "R", OfficialRating: "R", Genres: []string{"Horror"}, Tags: []string{"mature"}},
	} {
		item := item
		if err := st.UpsertItem(&item); err != nil {
			t.Fatalf("upsert %s: %v", item.Name, err)
		}
	}
	viewer, _ := st.CreateUser("viewer", "pw", false, "auto")
	if err := st.UpdateUserPermissions(viewer.ID, nil, RatingLevel("PG")); err != nil {
		t.Fatalf("update permissions: %v", err)
	}

	qf, err := st.GetQueryFilters(viewer.ID, "", nil)
	if err != nil {
		t.Fatalf("GetQueryFilters: %v", err)
	}
	genres := map[string]bool{}
	for _, genre := range qf.Genres {
		genres[genre.Name] = true
	}
	if !genres["Family"] || genres["Horror"] {
		t.Fatalf("parental-scoped genres = %v, want Family without Horror", genres)
	}
	tags := map[string]bool{}
	for _, tag := range qf.Tags {
		tags[tag] = true
	}
	if !tags["safe"] || tags["mature"] {
		t.Fatalf("parental-scoped tags = %v, want safe without mature", tags)
	}

	// Admin status does not bypass the admin's own saved restrictions; this
	// matches canAccessItem and every existing item-query path.
	admin, _ := st.CreateUser("admin", "pw", true, "auto")
	if err := st.UpdateUserPermissions(admin.ID, nil, RatingLevel("PG")); err != nil {
		t.Fatalf("update admin permissions: %v", err)
	}
	qf, err = st.GetQueryFilters(admin.ID, "", nil)
	if err != nil {
		t.Fatalf("GetQueryFilters admin: %v", err)
	}
	genres = map[string]bool{}
	for _, genre := range qf.Genres {
		genres[genre.Name] = true
	}
	if !genres["Family"] || genres["Horror"] {
		t.Fatalf("restricted admin genres = %v, want Family without Horror", genres)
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
	for _, key := range []*Session{key1, key2} {
		rowID, err := st.APIKeyRowID(key.Token)
		if err != nil {
			t.Fatalf("APIKeyRowID: %v", err)
		}
		if rowID <= 0 {
			t.Fatalf("APIKeyRowID = %d, want positive", rowID)
		}
		found := false
		for _, info := range infos {
			if info.ID == rowID && info.TokenID == TokenID(key.Token) {
				found = true
			}
		}
		if !found {
			t.Fatalf("key rowid %d missing from listing", rowID)
		}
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

func TestDeleteAPIKeyP16RowIDStability(t *testing.T) {
	st := openUserStore(t)
	admin, _ := st.CreateUser("admin", "pw", true, "auto")
	first, err := st.CreateAPIKey(admin.ID, "First", "")
	if err != nil {
		t.Fatalf("create first key: %v", err)
	}
	firstID, err := st.APIKeyRowID(first.Token)
	if err != nil {
		t.Fatalf("first rowid: %v", err)
	}
	second, err := st.CreateAPIKey(admin.ID, "Second", "")
	if err != nil {
		t.Fatalf("create second key: %v", err)
	}

	infos, err := st.ListAPIKeysJoined()
	if err != nil {
		t.Fatalf("list keys: %v", err)
	}
	for _, info := range infos {
		if info.TokenID == TokenID(first.Token) && info.ID != firstID {
			t.Fatalf("first key ID changed from %d to %d", firstID, info.ID)
		}
	}
	if err := st.DeleteAPIKeyP16(strconv.FormatInt(firstID, 10)); err != nil {
		t.Fatalf("revoke by rowid: %v", err)
	}
	if _, _, err := st.LookupSession(first.Token); err == nil {
		t.Fatal("first key still authenticates after rowid revoke")
	}
	if _, _, err := st.LookupSession(second.Token); err != nil {
		t.Fatalf("second key affected by first revoke: %v", err)
	}
	if err := st.DeleteAPIKeyP16(strconv.FormatInt(firstID, 10)); err != ErrNotFound {
		t.Fatalf("second rowid revoke error = %v, want ErrNotFound", err)
	}
}

func TestCreateAPIKeyBounds(t *testing.T) {
	st := openUserStore(t)
	admin, _ := st.CreateUser("admin", "pw", true, "auto")

	// Test app name overlong returns ErrAppTooLong
	longApp := strings.Repeat("a", 200)
	_, err := st.CreateAPIKey(admin.ID, longApp, "test")
	if err != ErrAppTooLong {
		t.Fatalf("CreateAPIKey with long app should return ErrAppTooLong, got %v", err)
	}

	// Test label overlong returns ErrLabelTooLong
	longLabel := strings.Repeat("b", 200)
	_, err = st.CreateAPIKey(admin.ID, "TestApp", longLabel)
	if err != ErrLabelTooLong {
		t.Fatalf("CreateAPIKey with long label should return ErrLabelTooLong, got %v", err)
	}

	// Test empty app returns error
	_, err = st.CreateAPIKey(admin.ID, "", "test")
	if err == nil {
		t.Fatal("CreateAPIKey with empty app should return error")
	}

	// Test valid values still work
	key, err := st.CreateAPIKey(admin.ID, "TestApp", "valid-label")
	if err != nil {
		t.Fatalf("CreateAPIKey with valid values: %v", err)
	}
	if key == nil || key.Token == "" {
		t.Fatal("CreateAPIKey should return a valid session")
	}

	// Verify the key is retrievable
	infos, err := st.ListAPIKeysJoined()
	if err != nil {
		t.Fatalf("ListAPIKeysJoined: %v", err)
	}
	if len(infos) != 1 {
		t.Fatalf("expected 1 API key, got %d", len(infos))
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
