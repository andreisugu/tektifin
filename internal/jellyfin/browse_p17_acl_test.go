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

// setupBrowseP17ACLTest creates a handler with two libraries (one allowed, one
// hidden) and two users: an unrestricted admin and a restricted viewer who can
// only access the allowed library with a PG parental cap.
// Returns (handler, store, allowedLibID, hiddenLibID, adminToken, viewerToken).
func setupBrowseP17ACLTest(t *testing.T) (*Handler, *store.Store, string, string, string, string) {
	t.Helper()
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

	adminSession, _ := st.CreateSession(adminUser.ID, "TestClient", "TestDevice", "test-device-id", "1.0", false, "admin session")
	viewerSession, _ := st.CreateSession(viewer.ID, "TestClient", "TestDevice", "test-device-id-2", "1.0", false, "viewer session")

	allowedLib := store.DeterministicID("library:Allowed")
	hiddenLib := store.DeterministicID("library:Hidden")
	_ = st.SyncLibraries([]store.Library{
		{ID: allowedLib, Name: "Allowed", CollectionType: "movies", Prefix: "Allowed"},
		{ID: hiddenLib, Name: "Hidden", CollectionType: "movies", Prefix: "Hidden"},
	})

	// Restrict the viewer to the allowed library with a PG parental cap.
	_ = st.UpdateUserPermissions(viewer.ID, []string{allowedLib}, 5)

	// Allowed library: G-rated movie with common facets.
	_ = st.UpsertItem(&store.Item{
		ID: store.DeterministicID("movie:AllowedA"), LibraryID: allowedLib, Kind: "Movie",
		Name: "Allowed Movie", OfficialRating: "G", Year: 2020,
		Genres:  []string{"Drama"},
		Studios: []string{"Allowed Studio"},
		People: []store.Person{
			{Name: "Allowed Actor", Role: "Lead", Type: "Actor"},
		},
	})

	// Hidden library: R-rated movie with secret facets.
	_ = st.UpsertItem(&store.Item{
		ID: store.DeterministicID("movie:HiddenA"), LibraryID: hiddenLib, Kind: "Movie",
		Name: "Hidden Movie", OfficialRating: "R", Year: 2021,
		Genres:  []string{"SecretGenre"},
		Studios: []string{"SecretStudio"},
		People: []store.Person{
			{Name: "Secret Person", Type: "Actor"},
		},
	})

	// Allowed library but R-rated: above the viewer's PG cap.
	_ = st.UpsertItem(&store.Item{
		ID: store.DeterministicID("movie:AllowedR"), LibraryID: allowedLib, Kind: "Movie",
		Name: "Allowed R Movie", OfficialRating: "R", Year: 2022,
		Genres:  []string{"AdultGenre"},
		Studios: []string{"AdultStudio"},
		People: []store.Person{
			{Name: "Adult Person", Type: "Actor"},
		},
	})

	return h, st, allowedLib, hiddenLib, adminSession.Token, viewerSession.Token
}

func browseGenreNames(result QueryResult) map[string]bool {
	m := make(map[string]bool, len(result.Items))
	for _, item := range result.Items {
		m[item.Name] = true
	}
	return m
}

func browsePersonNames(result QueryResult) map[string]bool {
	m := make(map[string]bool, len(result.Items))
	for _, item := range result.Items {
		m[item.Name] = true
	}
	return m
}

func browseHintNames(result SearchHintResult) map[string]bool {
	m := make(map[string]bool, len(result.SearchHints))
	for _, hint := range result.SearchHints {
		m[hint.Name] = true
	}
	return m
}

// TestBrowseP17ACLHandlerGenresHiddenLibrary proves a restricted user cannot see
// genre names that only exist in a hidden library.
func TestBrowseP17ACLHandlerGenresHiddenLibrary(t *testing.T) {
	t.Parallel()
	h, st, _, _, _, viewerToken := setupBrowseP17ACLTest(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Genres", nil)
	req.Header.Set("X-Emby-Token", viewerToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	set := browseGenreNames(result)
	if set["SecretGenre"] {
		t.Fatal("restricted user saw SecretGenre from hidden library")
	}
	if set["AdultGenre"] {
		t.Fatal("PG-capped user saw AdultGenre from R-rated item")
	}
	if !set["Drama"] {
		t.Fatal("restricted user should still see Drama from G-rated allowed item")
	}
}

// TestBrowseP17ACLHandlerPersonsHiddenLibrary proves a restricted user cannot see
// person names that only appear in a hidden library or above their parental cap.
func TestBrowseP17ACLHandlerPersonsHiddenLibrary(t *testing.T) {
	t.Parallel()
	h, st, _, _, _, viewerToken := setupBrowseP17ACLTest(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Persons", nil)
	req.Header.Set("X-Emby-Token", viewerToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	set := browsePersonNames(result)
	if set["Secret Person"] {
		t.Fatal("restricted user saw Secret Person from hidden library")
	}
	if set["Adult Person"] {
		t.Fatal("PG-capped user saw Adult Person from R-rated item")
	}
	if !set["Allowed Actor"] {
		t.Fatal("restricted user should still see Allowed Actor")
	}
}

// TestBrowseP17ACLHandlerStudiosHiddenLibrary proves a restricted user cannot see
// studio names that only exist in a hidden library or above their parental cap.
func TestBrowseP17ACLHandlerStudiosHiddenLibrary(t *testing.T) {
	t.Parallel()
	h, st, _, _, _, viewerToken := setupBrowseP17ACLTest(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Studios", nil)
	req.Header.Set("X-Emby-Token", viewerToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	set := browseGenreNames(result) // same shape: items with Name field
	if set["SecretStudio"] {
		t.Fatal("restricted user saw SecretStudio from hidden library")
	}
	if set["AdultStudio"] {
		t.Fatal("PG-capped user saw AdultStudio from R-rated item")
	}
	if !set["Allowed Studio"] {
		t.Fatal("restricted user should still see Allowed Studio")
	}
}

// TestBrowseP17ACLHandlerSearchHintsHiddenLibrary proves Search/Hints restricts
// results to the caller's enabled libraries and parental cap.
func TestBrowseP17ACLHandlerSearchHintsHiddenLibrary(t *testing.T) {
	t.Parallel()
	h, st, _, _, _, viewerToken := setupBrowseP17ACLTest(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Search/Hints?searchTerm=", nil)
	req.Header.Set("X-Emby-Token", viewerToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var result SearchHintResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	set := browseHintNames(result)
	if set["Hidden Movie"] {
		t.Fatal("restricted user saw Hidden Movie from hidden library")
	}
	if set["Allowed R Movie"] {
		t.Fatal("PG-capped user saw Allowed R Movie above parental cap")
	}
	if !set["Allowed Movie"] {
		t.Fatal("restricted user should still see Allowed Movie")
	}
}

// TestBrowseP17ACLHandlerAdminImpersonationUsesTargetScope proves that when an
// admin passes userId=<restricted user>, the results are scoped to the TARGET
// user's EnabledLibraries and MaxParentalRating, not the admin caller's.
func TestBrowseP17ACLHandlerAdminImpersonationUsesTargetScope(t *testing.T) {
	t.Parallel()
	h, st, _, _, adminToken, _ := setupBrowseP17ACLTest(t)
	defer st.Close()

	viewer, _ := st.GetUserByUsername("viewer")

	// Admin queries /Genres on behalf of the restricted viewer.
	req := httptest.NewRequest(http.MethodGet, "/Genres?userId="+viewer.ID, nil)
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
	set := browseGenreNames(result)
	if set["SecretGenre"] {
		t.Fatal("admin impersonating viewer saw SecretGenre — target's library scope not applied")
	}
	if set["AdultGenre"] {
		t.Fatal("admin impersonating viewer saw AdultGenre — target's parental cap not applied")
	}
	if !set["Drama"] {
		t.Fatal("admin impersonating viewer should still see Drama")
	}

	// Admin queries /Search/Hints on behalf of the restricted viewer.
	req = httptest.NewRequest(http.MethodGet, "/Search/Hints?searchTerm=&userId="+viewer.ID, nil)
	req.Header.Set("X-Emby-Token", adminToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var hints SearchHintResult
	if err := json.NewDecoder(rec.Body).Decode(&hints); err != nil {
		t.Fatal(err)
	}
	hintSet := browseHintNames(hints)
	if hintSet["Hidden Movie"] {
		t.Fatal("admin impersonating viewer saw Hidden Movie — target's library scope not applied")
	}
	if hintSet["Allowed R Movie"] {
		t.Fatal("admin impersonating viewer saw Allowed R Movie — target's parental cap not applied")
	}
}

// TestBrowseP17ACLHandlerParentIDCannotBypass proves an explicit parentId pointing
// at a hidden library does not let a restricted user read that library's facets.
func TestBrowseP17ACLHandlerParentIDCannotBypass(t *testing.T) {
	t.Parallel()
	h, st, allowedLib, hiddenLib, _, viewerToken := setupBrowseP17ACLTest(t)
	defer st.Close()

	// parentId = hidden library; viewer can only access allowed library.
	req := httptest.NewRequest(http.MethodGet, "/Genres?parentId="+hiddenLib, nil)
	req.Header.Set("X-Emby-Token", viewerToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var result QueryResult
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 0 {
		t.Fatalf("parentId on hidden library should yield zero genres for restricted user, got %v", result.Items)
	}

	// parentId = allowed library works normally.
	req = httptest.NewRequest(http.MethodGet, "/Genres?parentId="+allowedLib, nil)
	req.Header.Set("X-Emby-Token", viewerToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if err := json.NewDecoder(rec.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	set := browseGenreNames(result)
	if !set["Drama"] {
		t.Fatal("parentId on allowed library should include Drama")
	}
	if set["SecretGenre"] {
		t.Fatal("parentId on allowed library must not leak SecretGenre")
	}
}

// TestBrowseP17ACLHandlerNonAdminCrossUserForbidden proves the existing 403
// behavior is preserved: a non-admin targeting another user gets 403.
func TestBrowseP17ACLHandlerNonAdminCrossUserForbidden(t *testing.T) {
	t.Parallel()
	h, st, _, _, _, viewerToken := setupBrowseP17ACLTest(t)
	defer st.Close()

	admin, _ := st.GetUserByUsername("admin")

	for _, path := range []string{"/Genres", "/Persons", "/Studios", "/Search/Hints"} {
		req := httptest.NewRequest(http.MethodGet, path+"?userId="+admin.ID, nil)
		req.Header.Set("X-Emby-Token", viewerToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 for non-admin cross-user target, got %d", path, rec.Code)
		}
	}
}

// TestBrowseP17ACLHandlerUnknownTargetNotFound proves an admin targeting a
// nonexistent user gets the repository's user-not-found convention: 404 with
// the JSON string "User not found".
func TestBrowseP17ACLHandlerUnknownTargetNotFound(t *testing.T) {
	t.Parallel()
	h, st, _, _, adminToken, _ := setupBrowseP17ACLTest(t)
	defer st.Close()

	fakeID := store.DeterministicID("user:does-not-exist")

	for _, path := range []string{"/Genres", "/Persons", "/Studios", "/Search/Hints"} {
		req := httptest.NewRequest(http.MethodGet, path+"?userId="+fakeID, nil)
		req.Header.Set("X-Emby-Token", adminToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404 for unknown target user, got %d", path, rec.Code)
		}
		var body string
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("%s: expected JSON string body, got decode error: %v", path, err)
		}
		if body != "User not found" {
			t.Fatalf("%s: expected body \"User not found\", got %q", path, body)
		}
	}
}

// TestBrowseP17ACLHandlerGuidEmptyTarget proves Guid.Empty as an admin target
// returns the wire argument error (400), matching handleGetUser.
func TestBrowseP17ACLHandlerGuidEmptyTarget(t *testing.T) {
	t.Parallel()
	h, st, _, _, adminToken, _ := setupBrowseP17ACLTest(t)
	defer st.Close()

	for _, path := range []string{"/Genres", "/Persons", "/Studios", "/Search/Hints"} {
		req := httptest.NewRequest(http.MethodGet, path+"?userId=00000000000000000000000000000000", nil)
		req.Header.Set("X-Emby-Token", adminToken)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400 for Guid.Empty target, got %d", path, rec.Code)
		}
	}
}
