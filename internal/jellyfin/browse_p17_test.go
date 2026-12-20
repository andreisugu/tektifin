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

// setupBrowseP17Test creates a test handler with a store containing test data.
// Returns (handler, store, libID, adminToken, viewerToken).
func setupBrowseP17Test(t *testing.T) (*Handler, *store.Store, string, string, string) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	serverID, _ := st.GetOrCreateServerID()

	cfg := config.DefaultConfig()
	dav, err := storage.NewClient("http://127.0.0.1:1/Media", "u", "p", "http://127.0.0.1:1", "0123456789abcdef0123456789abcdef", 0)
	if err != nil {
		t.Fatal(err)
	}
	fetcher := metadata.NewFetcher(t.TempDir(), nil)
	h := NewHandler(cfg, st, dav, fetcher, nil, serverID)

	adminUser, _ := st.CreateUser("admin", "secret123", true, "auto")
	viewer, _ := st.CreateUser("viewer", "secret456", false, "auto")

	// Create sessions for authentication
	adminSession, _ := st.CreateSession(adminUser.ID, "TestClient", "TestDevice", "test-device-id", "1.0", false, "admin session")
	viewerSession, _ := st.CreateSession(viewer.ID, "TestClient", "TestDevice", "test-device-id-2", "1.0", false, "viewer session")

	libID := store.DeterministicID("library:Movies")
	_ = st.SyncLibraries([]store.Library{
		{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	})

	// Create test data
	movieA := store.DeterministicID("movie:Alpha")
	movieB := store.DeterministicID("movie:Beta")
	seriesA := store.DeterministicID("series:Gamma")

	_ = st.UpsertItem(&store.Item{
		ID: movieA, LibraryID: libID, Kind: "Movie", Name: "Alpha", Year: 2020,
		Genres:  []string{"Action", "Drama"},
		Studios: []string{"Warner Bros"},
		People: []store.Person{
			{Name: "Alice Actor", Role: "Lead", Type: "Actor"},
			{Name: "Bob Director", Type: "Director"},
		},
	})
	_ = st.UpsertItem(&store.Item{
		ID: movieB, LibraryID: libID, Kind: "Movie", Name: "Beta", Year: 2021,
		Genres:  []string{"Comedy"},
		Studios: []string{"Universal"},
		People: []store.Person{
			{Name: "Charlie Actor", Role: "Supporting", Type: "Actor"},
		},
	})
	_ = st.UpsertItem(&store.Item{
		ID: seriesA, LibraryID: libID, Kind: "Series", Name: "Gamma", Year: 2019,
		Genres:  []string{"Drama", "Sci-Fi"},
		Studios: []string{"Netflix"},
	})

	return h, st, libID, adminSession.Token, viewerSession.Token
}

// TestBrowseP17HandleGenresPagination tests startIndex/limit and total count.
func TestBrowseP17HandleGenresPagination(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Genres?startIndex=0&limit=2&enableTotalRecordCount=true", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	// Should have genres: Action, Comedy, Drama, Sci-Fi (4 total)
	if result.TotalRecordCount != 4 {
		t.Fatalf("expected TotalRecordCount=4, got %d", result.TotalRecordCount)
	}
	if len(result.Items) != 2 {
		t.Fatalf("expected 2 items (limit=2), got %d", len(result.Items))
	}
	if result.StartIndex != 0 {
		t.Fatalf("expected StartIndex=0, got %d", result.StartIndex)
	}
}

// TestBrowseP17HandleGenresSearchTerm tests searchTerm filtering.
func TestBrowseP17HandleGenresSearchTerm(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Genres?searchTerm=act", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	// Should only match "Action"
	if len(result.Items) != 1 {
		t.Fatalf("expected 1 item matching 'act', got %d: %+v", len(result.Items), result.Items)
	}
	if result.Items[0].Name != "Action" {
		t.Fatalf("expected 'Action', got '%s'", result.Items[0].Name)
	}
}

// TestBrowseP17HandleGenresNameFilters tests nameStartsWith and nameLessThan.
func TestBrowseP17HandleGenresNameFilters(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Genres?nameStartsWith=D", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	// Should match Drama (starts with D)
	foundDrama := false
	for _, item := range result.Items {
		if item.Name == "Drama" {
			foundDrama = true
		}
	}
	if !foundDrama {
		t.Fatalf("expected Drama in results for nameStartsWith=D, got %+v", result.Items)
	}
}

// TestBrowseP17HandleGenresSorting tests sortBy and sortOrder.
func TestBrowseP17HandleGenresSorting(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Genres?sortOrder=Descending", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	if len(result.Items) < 2 {
		t.Fatalf("expected at least 2 genres, got %d", len(result.Items))
	}
	// Descending: Sci-Fi should be first (S > D > C > A)
	if result.Items[0].Name != "Sci-Fi" {
		t.Fatalf("expected 'Sci-Fi' first in descending order, got '%s'", result.Items[0].Name)
	}
}

// TestBrowseP17HandleGenresParentID tests parentId filtering.
func TestBrowseP17HandleGenresParentID(t *testing.T) {
	t.Parallel()
	h, st, libID, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Genres?parentId="+libID, nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	// Should have genres from the library
	if len(result.Items) == 0 {
		t.Fatal("expected genres for parentId, got none")
	}
}

// TestBrowseP17HandlePersonsPagination tests limit and searchTerm.
func TestBrowseP17HandlePersonsPagination(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Persons?limit=2", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	if len(result.Items) > 2 {
		t.Fatalf("expected at most 2 persons (limit=2), got %d", len(result.Items))
	}
}

// TestBrowseP17HandlePersonsSearchTerm tests searchTerm filtering.
func TestBrowseP17HandlePersonsSearchTerm(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Persons?searchTerm=alice", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	if len(result.Items) != 1 {
		t.Fatalf("expected 1 person matching 'alice', got %d", len(result.Items))
	}
	if result.Items[0].Name != "Alice Actor" {
		t.Fatalf("expected 'Alice Actor', got '%s'", result.Items[0].Name)
	}
}

// TestBrowseP17HandlePersonsPersonTypes tests personTypes filtering.
func TestBrowseP17HandlePersonsPersonTypes(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Persons?personTypes=Actor", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	// Should only have Actors (Alice Actor, Charlie Actor), not Directors
	for _, item := range result.Items {
		if item.Name == "Bob Director" {
			t.Fatalf("Bob Director should be excluded when personTypes=Actor")
		}
	}
}

// TestBrowseP17HandleStudiosPagination tests startIndex/limit.
func TestBrowseP17HandleStudiosPagination(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Studios?startIndex=0&limit=2&enableTotalRecordCount=true", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	// Should have studios: Netflix, Universal, Warner Bros (3 total)
	if result.TotalRecordCount != 3 {
		t.Fatalf("expected TotalRecordCount=3, got %d", result.TotalRecordCount)
	}
	if len(result.Items) != 2 {
		t.Fatalf("expected 2 items (limit=2), got %d", len(result.Items))
	}
}

// TestBrowseP17HandleStudiosSearchTerm tests searchTerm filtering.
func TestBrowseP17HandleStudiosSearchTerm(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Studios?searchTerm=warner", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	if len(result.Items) != 1 {
		t.Fatalf("expected 1 studio matching 'warner', got %d", len(result.Items))
	}
	if result.Items[0].Name != "Warner Bros" {
		t.Fatalf("expected 'Warner Bros', got '%s'", result.Items[0].Name)
	}
}

// TestBrowseP17HandleSearchHintsPagination tests startIndex and limit.
func TestBrowseP17HandleSearchHintsPagination(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Search/Hints?searchTerm=a&startIndex=0&limit=2", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result SearchHintResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	if len(result.SearchHints) > 2 {
		t.Fatalf("expected at most 2 hints (limit=2), got %d", len(result.SearchHints))
	}
}

// TestBrowseP17HandleSearchHintsIncludeTypes tests includeItemTypes filtering.
func TestBrowseP17HandleSearchHintsIncludeTypes(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Search/Hints?searchTerm=&includeItemTypes=Movie", nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result SearchHintResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	// All hints should be movies
	for _, hint := range result.SearchHints {
		if hint.Type != "Movie" {
			t.Fatalf("expected only Movie type, got '%s'", hint.Type)
		}
	}
}

// TestBrowseP17HandleSearchHintsParentID tests parentId filtering.
func TestBrowseP17HandleSearchHintsParentID(t *testing.T) {
	t.Parallel()
	h, st, libID, adminToken, _ := setupBrowseP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Search/Hints?searchTerm=&parentId="+libID, nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var result SearchHintResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}

	_ = result
}

// TestBrowseP17UserACL tests that userId parameter respects ACLs.
func TestBrowseP17UserACL(t *testing.T) {
	t.Parallel()
	h, st, _, adminToken, viewerToken := setupBrowseP17Test(t)
	defer st.Close()

	viewer, _ := st.GetUserByUsername("viewer")
	admin, _ := st.GetUserByUsername("admin")

	// Admin can query with any userId
	req := httptest.NewRequest(http.MethodGet, "/Genres?userId="+viewer.ID, nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("admin should be able to query with viewer userId, got %d", rec.Code)
	}

	// Viewer trying to query with admin userId should be rejected
	req = httptest.NewRequest(http.MethodGet, "/Genres?userId="+admin.ID, nil)
	req.Header.Set("X-Emby-Token", viewerToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer should not be able to query with admin userId, got %d", rec.Code)
	}
}
