package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

func p16DecodeFilters(t *testing.T, body []byte) QueryFiltersResponse {
	t.Helper()
	var qf QueryFiltersResponse
	if err := json.Unmarshal(body, &qf); err != nil {
		t.Fatalf("decode QueryFiltersResponse: %v (body=%s)", err, body)
	}
	return qf
}

func p16DecodeAuthKeysResult(t *testing.T, body []byte) AuthenticationInfoQueryResult {
	t.Helper()
	var result AuthenticationInfoQueryResult
	if err := json.Unmarshal(body, &result); err != nil {
		t.Fatalf("decode AuthenticationInfoQueryResult: %v (body=%s)", err, body)
	}
	return result
}

func p16DecodeAuthKey(t *testing.T, body []byte) AuthenticationInfo {
	t.Helper()
	var info AuthenticationInfo
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatalf("decode AuthenticationInfo: %v (body=%s)", err, body)
	}
	return info
}

func p16DecodeGroupingOptions(t *testing.T, body []byte) []SpecialViewOptionDto {
	t.Helper()
	var opts []SpecialViewOptionDto
	if err := json.Unmarshal(body, &opts); err != nil {
		t.Fatalf("decode []SpecialViewOptionDto: %v (body=%s)", err, body)
	}
	return opts
}

// p16AuthRequest builds an HTTP request with auth context already set,
// bypassing the router (which the integrator will wire).
func p16AuthRequest(e *authzEnv, method, path, token string, user *store.User, sess *store.Session, body string) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = "127.0.0.1:12345"
	cm := ClientMeta{Token: token}
	req = withAuth(req, user, sess, cm)
	rec := httptest.NewRecorder()
	return rec
}

func seedP16Media(t *testing.T, e *authzEnv) (libID string) {
	t.Helper()
	libID = store.DeterministicID("library:Movies")
	if err := e.st.SyncLibraries([]store.Library{{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	movieID := store.DeterministicID("movie:p16/1")
	seriesID := store.DeterministicID("series:p16/1")
	if err := e.st.UpsertItem(&store.Item{
		ID: movieID, LibraryID: libID, ParentID: libID, Kind: "Movie",
		Name: "P16 Movie", Genres: []string{"Drama", "Action"}, Tags: []string{"blockbuster"},
	}); err != nil {
		t.Fatalf("upsert movie: %v", err)
	}
	if err := e.st.UpsertItem(&store.Item{
		ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series",
		Name: "P16 Series", Genres: []string{"Comedy"}, Tags: []string{"animated"},
	}); err != nil {
		t.Fatalf("upsert series: %v", err)
	}
	return libID
}

func TestP16Filters2(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	seedP16Media(t, e)

	adminSess, _, err := e.st.LookupSession(e.adminTok)
	if err != nil {
		t.Fatalf("lookup admin session: %v", err)
	}

	// Build request with auth context
	req := httptest.NewRequest(http.MethodGet, "/Items/Filters2", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleFilters2(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Filters2 = %d body=%q", rec.Code, rec.Body.String())
	}
	qf := p16DecodeFilters(t, rec.Body.Bytes())
	if len(qf.Genres) == 0 {
		t.Fatal("expected genres in Filters2 response")
	}
	if len(qf.Tags) == 0 {
		t.Fatal("expected tags in Filters2 response")
	}
	for _, g := range qf.Genres {
		if g.Id == "" || g.Name == "" {
			t.Fatalf("genre missing Id or Name: %+v", g)
		}
		if len(g.Id) != 32 {
			t.Fatalf("genre ID = %q, want 32 hex chars", g.Id)
		}
	}
}

func TestP16Filters2ParentID(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	libID := seedP16Media(t, e)

	adminSess, _, _ := e.st.LookupSession(e.adminTok)

	req := httptest.NewRequest(http.MethodGet, "/Items/Filters2?parentId="+libID, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleFilters2(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Filters2 with parentId = %d body=%q", rec.Code, rec.Body.String())
	}
	qf := p16DecodeFilters(t, rec.Body.Bytes())
	if len(qf.Genres) == 0 {
		t.Fatal("expected genres with parentId filter")
	}

	// Unknown parentId returns empty
	req = httptest.NewRequest(http.MethodGet, "/Items/Filters2?parentId="+store.DeterministicID("library:Nope"), nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleFilters2(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Filters2 with unknown parentId = %d", rec.Code)
	}
	qf = p16DecodeFilters(t, rec.Body.Bytes())
	if len(qf.Genres) != 0 || len(qf.Tags) != 0 {
		t.Fatalf("expected empty for unknown parentId, got genres=%v tags=%v", qf.Genres, qf.Tags)
	}
}

func TestP16Filters2IncludeItemTypes(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	seedP16Media(t, e)

	adminSess, _, _ := e.st.LookupSession(e.adminTok)

	// Filter by Movie only
	req := httptest.NewRequest(http.MethodGet, "/Items/Filters2?includeItemTypes=Movie", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleFilters2(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Filters2 with includeItemTypes=Movie = %d", rec.Code)
	}
	qf := p16DecodeFilters(t, rec.Body.Bytes())
	genreNames := map[string]bool{}
	for _, g := range qf.Genres {
		genreNames[g.Name] = true
	}
	if !genreNames["Drama"] || !genreNames["Action"] {
		t.Fatalf("movie genres = %v, want Drama and Action", genreNames)
	}
	if genreNames["Comedy"] {
		t.Fatalf("movie genres should not include Comedy: %v", genreNames)
	}

	// Filter by Series only
	req = httptest.NewRequest(http.MethodGet, "/Items/Filters2?includeItemTypes=Series", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleFilters2(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Filters2 with includeItemTypes=Series = %d", rec.Code)
	}
	qf = p16DecodeFilters(t, rec.Body.Bytes())
	genreNames = map[string]bool{}
	for _, g := range qf.Genres {
		genreNames[g.Name] = true
	}
	if !genreNames["Comedy"] {
		t.Fatalf("series genres = %v, want Comedy", genreNames)
	}
	if genreNames["Drama"] {
		t.Fatalf("series genres should not include Drama: %v", genreNames)
	}
}

func TestP16Filters2UserIDACL(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	seedP16Media(t, e)

	adminSess, _, _ := e.st.LookupSession(e.adminTok)
	viewerSess, _, _ := e.st.LookupSession(e.viewerTo)

	// Non-admin requesting another user's filters should be denied
	req := httptest.NewRequest(http.MethodGet, "/Items/Filters2?userId="+e.admin.ID, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec := httptest.NewRecorder()
	e.h.handleFilters2(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer requesting admin filters = %d, want 403", rec.Code)
	}

	// Admin requesting another user's filters should work
	req = httptest.NewRequest(http.MethodGet, "/Items/Filters2?userId="+e.viewer.ID, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleFilters2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin requesting viewer filters = %d body=%q", rec.Code, rec.Body.String())
	}

	// Self-request should work for non-admin
	req = httptest.NewRequest(http.MethodGet, "/Items/Filters2?userId="+e.viewer.ID, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec = httptest.NewRecorder()
	e.h.handleFilters2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer requesting own filters = %d", rec.Code)
	}
}

func TestP16Filters2RestrictedUserScope(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	libID := seedP16Media(t, e)

	// Create a second library with different genres
	otherLibID := store.DeterministicID("library:OtherP16")
	if err := e.st.SyncLibraries([]store.Library{
		{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: otherLibID, Name: "Other", CollectionType: "movies", Prefix: "Other"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	otherMovieID := store.DeterministicID("movie:p16/other")
	if err := e.st.UpsertItem(&store.Item{
		ID: otherMovieID, LibraryID: otherLibID, ParentID: otherLibID, Kind: "Movie",
		Name: "Other Movie", Genres: []string{"Horror"}, Tags: []string{"scary"},
	}); err != nil {
		t.Fatalf("upsert other movie: %v", err)
	}

	// Restrict the viewer to only the first library
	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{libID}, 0); err != nil {
		t.Fatalf("update viewer permissions: %v", err)
	}

	viewerSess, _, _ := e.st.LookupSession(e.viewerTo)
	adminSess, _, _ := e.st.LookupSession(e.adminTok)

	// Restricted viewer should only see genres from their enabled library
	req := httptest.NewRequest(http.MethodGet, "/Items/Filters2", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec := httptest.NewRecorder()
	e.h.handleFilters2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("restricted viewer Filters2 = %d", rec.Code)
	}
	qf := p16DecodeFilters(t, rec.Body.Bytes())
	genreNames := map[string]bool{}
	for _, g := range qf.Genres {
		genreNames[g.Name] = true
	}
	if !genreNames["Drama"] {
		t.Fatalf("restricted viewer should see Drama: %v", genreNames)
	}
	if genreNames["Horror"] {
		t.Fatalf("restricted viewer should NOT see Horror from inaccessible library: %v", genreNames)
	}

	// Restricted viewer explicitly requesting the inaccessible library should get empty
	req = httptest.NewRequest(http.MethodGet, "/Items/Filters2?parentId="+otherLibID, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec = httptest.NewRecorder()
	e.h.handleFilters2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("restricted viewer with inaccessible parentId = %d", rec.Code)
	}
	qf = p16DecodeFilters(t, rec.Body.Bytes())
	if len(qf.Genres) != 0 || len(qf.Tags) != 0 {
		t.Fatalf("restricted viewer requesting inaccessible library should get empty, got genres=%v tags=%v", qf.Genres, qf.Tags)
	}

	// Admin should still see all genres
	req = httptest.NewRequest(http.MethodGet, "/Items/Filters2", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleFilters2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin Filters2 = %d", rec.Code)
	}
	qf = p16DecodeFilters(t, rec.Body.Bytes())
	genreNames = map[string]bool{}
	for _, g := range qf.Genres {
		genreNames[g.Name] = true
	}
	if !genreNames["Drama"] || !genreNames["Horror"] {
		t.Fatalf("admin should see all genres including Horror: %v", genreNames)
	}
}

func TestP16Filters2ParentalRatingScope(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	libID := store.DeterministicID("library:P16Ratings")
	if err := e.st.SyncLibraries([]store.Library{{ID: libID, Name: "Ratings", CollectionType: "movies", Prefix: "Ratings"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	for _, item := range []store.Item{
		{ID: store.DeterministicID("movie:p16/pg"), LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "PG", OfficialRating: "PG", Genres: []string{"Family"}, Tags: []string{"safe"}},
		{ID: store.DeterministicID("movie:p16/r"), LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "R", OfficialRating: "R", Genres: []string{"Horror"}, Tags: []string{"mature"}},
	} {
		item := item
		if err := e.st.UpsertItem(&item); err != nil {
			t.Fatalf("upsert %s: %v", item.Name, err)
		}
	}
	if err := e.st.UpdateUserPermissions(e.viewer.ID, nil, store.RatingLevel("PG")); err != nil {
		t.Fatalf("update permissions: %v", err)
	}
	viewerSess, _, _ := e.st.LookupSession(e.viewerTo)
	req := httptest.NewRequest(http.MethodGet, "/Items/Filters2", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec := httptest.NewRecorder()
	e.h.handleFilters2(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Filters2 = %d body=%q", rec.Code, rec.Body.String())
	}
	qf := p16DecodeFilters(t, rec.Body.Bytes())
	genres := map[string]bool{}
	for _, genre := range qf.Genres {
		genres[genre.Name] = true
	}
	if !genres["Family"] || genres["Horror"] {
		t.Fatalf("parental-scoped genres = %v, want Family without Horror", genres)
	}
}

func TestP16GroupingOptions(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	tvLibID := store.DeterministicID("library:TVShows")
	if err := e.st.SyncLibraries([]store.Library{{ID: tvLibID, Name: "TV Shows", CollectionType: "tvshows", Prefix: "TVShows"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	adminSess, _, _ := e.st.LookupSession(e.adminTok)

	// /UserViews/GroupingOptions (userID from path or query, or caller)
	req := httptest.NewRequest(http.MethodGet, "/UserViews/GroupingOptions", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleGroupingOptions(rec, req, "")

	if rec.Code != http.StatusOK {
		t.Fatalf("GroupingOptions = %d body=%q", rec.Code, rec.Body.String())
	}
	opts := p16DecodeGroupingOptions(t, rec.Body.Bytes())
	if len(opts) != 1 {
		t.Fatalf("grouping options = %+v, want one library view", opts)
	}
	if opts[0].Id == nil || *opts[0].Id != tvLibID || opts[0].Name == nil || *opts[0].Name != "TV Shows" {
		t.Fatalf("grouping option = %+v, want library Id %q and Name TV Shows", opts[0], tvLibID)
	}

	// /Users/{userId}/GroupingOptions alias
	req = httptest.NewRequest(http.MethodGet, "/Users/"+e.admin.ID+"/GroupingOptions", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleGroupingOptions(rec, req, e.admin.ID)

	if rec.Code != http.StatusOK {
		t.Fatalf("Users/{id}/GroupingOptions = %d body=%q", rec.Code, rec.Body.String())
	}
	opts = p16DecodeGroupingOptions(t, rec.Body.Bytes())
	if len(opts) == 0 {
		t.Fatal("expected grouping options from alias, got empty")
	}
}

func TestP16GroupingOptionsACL(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	tvLibID := store.DeterministicID("library:TVShows")
	if err := e.st.SyncLibraries([]store.Library{{ID: tvLibID, Name: "TV Shows", CollectionType: "tvshows", Prefix: "TVShows"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	adminSess, _, _ := e.st.LookupSession(e.adminTok)
	viewerSess, _, _ := e.st.LookupSession(e.viewerTo)

	// Non-admin requesting another user's grouping options should be denied
	req := httptest.NewRequest(http.MethodGet, "/Users/"+e.admin.ID+"/GroupingOptions", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec := httptest.NewRecorder()
	e.h.handleGroupingOptions(rec, req, e.admin.ID)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer requesting admin grouping options = %d, want 403", rec.Code)
	}

	// Admin requesting another user's grouping options should work
	req = httptest.NewRequest(http.MethodGet, "/Users/"+e.viewer.ID+"/GroupingOptions", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleGroupingOptions(rec, req, e.viewer.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin requesting viewer grouping options = %d body=%q", rec.Code, rec.Body.String())
	}

	// Self-request should work for non-admin
	req = httptest.NewRequest(http.MethodGet, "/Users/"+e.viewer.ID+"/GroupingOptions", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec = httptest.NewRecorder()
	e.h.handleGroupingOptions(rec, req, e.viewer.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer requesting own grouping options = %d", rec.Code)
	}
}

func TestP16AuthKeysList(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)

	// Create some API keys first
	_, err := e.st.CreateAPIKey(e.admin.ID, "Seerr", "production")
	if err != nil {
		t.Fatalf("CreateAPIKey 1: %v", err)
	}
	_, err = e.st.CreateAPIKey(e.viewer.ID, "Script", "nightly")
	if err != nil {
		t.Fatalf("CreateAPIKey 2: %v", err)
	}

	adminSess, _, _ := e.st.LookupSession(e.adminTok)
	viewerSess, _, _ := e.st.LookupSession(e.viewerTo)

	// Admin can list keys
	req := httptest.NewRequest(http.MethodGet, "/Auth/Keys", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Auth/Keys = %d body=%q", rec.Code, rec.Body.String())
	}
	result := p16DecodeAuthKeysResult(t, rec.Body.Bytes())
	if result.TotalRecordCount != 2 {
		t.Fatalf("TotalRecordCount = %d, want 2", result.TotalRecordCount)
	}
	if len(result.Items) != 2 {
		t.Fatalf("Items count = %d, want 2", len(result.Items))
	}

	// Verify no raw tokens are exposed and Id is a stable positive rowid.
	for _, item := range result.Items {
		if item.AccessToken != nil {
			t.Fatalf("AccessToken exposed in listing: %+v", item)
		}
		if item.Id <= 0 {
			t.Fatalf("Id should be a positive rowid, got %d", item.Id)
		}
		if item.UserId == "" {
			t.Fatal("UserId should not be empty")
		}
	}

	// Verify we can find both keys
	foundSeerr := false
	foundScript := false
	for _, item := range result.Items {
		if item.AppName != nil && *item.AppName == "Seerr" {
			foundSeerr = true
		}
		if item.AppName != nil && *item.AppName == "Script" {
			foundScript = true
		}
	}
	if !foundSeerr || !foundScript {
		t.Fatalf("missing keys: seerr=%v script=%v", foundSeerr, foundScript)
	}

	// Non-admin cannot list keys
	req = httptest.NewRequest(http.MethodGet, "/Auth/Keys", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer GET /Auth/Keys = %d, want 403", rec.Code)
	}
}

func TestP16AuthKeysCreate(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	adminSess, _, _ := e.st.LookupSession(e.adminTok)
	viewerSess, _, _ := e.st.LookupSession(e.viewerTo)

	// Admin can create a key
	req := httptest.NewRequest(http.MethodPost, "/Auth/Keys?app=TestApp", strings.NewReader(`{"Label":"my-key"}`))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /Auth/Keys = %d body=%q", rec.Code, rec.Body.String())
	}
	info := p16DecodeAuthKey(t, rec.Body.Bytes())
	if info.AccessToken == nil || *info.AccessToken == "" {
		t.Fatal("AccessToken should be returned on create")
	}
	if info.Id <= 0 {
		t.Fatalf("Id should be a positive rowid, got %d", info.Id)
	}
	if info.AppName == nil || *info.AppName != "TestApp" {
		t.Fatalf("AppName = %v, want TestApp", info.AppName)
	}
	if info.UserId != e.admin.ID {
		t.Fatalf("UserId = %q, want %q", info.UserId, e.admin.ID)
	}
	if !info.IsActive {
		t.Fatal("IsActive should be true on create")
	}

	// Verify the Id matches the persisted session rowid.
	expectedID, err := e.st.APIKeyRowID(*info.AccessToken)
	if err != nil {
		t.Fatalf("APIKeyRowID: %v", err)
	}
	if info.Id != expectedID {
		t.Fatalf("Id = %d, want rowid %d", info.Id, expectedID)
	}

	// Verify the key is usable for authentication
	lookupSess, lookupUser, err := e.st.LookupSession(*info.AccessToken)
	if err != nil {
		t.Fatalf("LookupSession with new key: %v", err)
	}
	if lookupSess == nil || lookupUser == nil || !lookupSess.IsAPIKey {
		t.Fatal("new API key should be retrievable and marked as API key")
	}

	// Missing app param should be 400
	req = httptest.NewRequest(http.MethodPost, "/Auth/Keys", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /Auth/Keys without app = %d, want 400", rec.Code)
	}

	// Non-admin cannot create keys
	req = httptest.NewRequest(http.MethodPost, "/Auth/Keys?app=Hack", strings.NewReader(`{}`))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer POST /Auth/Keys = %d, want 403", rec.Code)
	}
}

func TestP16AuthKeysCreateValidation(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	adminSess, _, _ := e.st.LookupSession(e.adminTok)

	// Very long app name should return 400 (not silently truncated)
	longApp := strings.Repeat("a", 200)
	req := httptest.NewRequest(http.MethodPost, "/Auth/Keys?app="+longApp, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /Auth/Keys with long app = %d, want 400", rec.Code)
	}

	// Very long label should return 400 (not silently truncated)
	longLabel := strings.Repeat("b", 200)
	body := `{"Label":"` + longLabel + `"}`
	req = httptest.NewRequest(http.MethodPost, "/Auth/Keys?app=Test", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /Auth/Keys with long label = %d, want 400", rec.Code)
	}

	// Boundary: exactly 128 chars should work
	exactApp := strings.Repeat("c", 128)
	req = httptest.NewRequest(http.MethodPost, "/Auth/Keys?app="+exactApp, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /Auth/Keys with 128-char app = %d, want 200", rec.Code)
	}
}

func TestP16AuthKeysListCreateRevokeStability(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	adminSess, _, _ := e.st.LookupSession(e.adminTok)

	// Create a key via the handler
	req := httptest.NewRequest(http.MethodPost, "/Auth/Keys?app=StableApp", strings.NewReader(`{"Label":"stability-test"}`))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /Auth/Keys = %d", rec.Code)
	}
	created := p16DecodeAuthKey(t, rec.Body.Bytes())
	createdID := created.Id
	if createdID <= 0 {
		t.Fatalf("create should return a positive rowid, got %d", createdID)
	}

	// List keys and verify the same ID appears
	req = httptest.NewRequest(http.MethodGet, "/Auth/Keys", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Auth/Keys = %d", rec.Code)
	}
	result := p16DecodeAuthKeysResult(t, rec.Body.Bytes())
	foundInList := false
	for _, item := range result.Items {
		if item.Id == createdID {
			foundInList = true
			break
		}
	}
	if !foundInList {
		t.Fatalf("created key Id %d not found in listing", createdID)
	}

	// Create a second key to change the list ordering
	req = httptest.NewRequest(http.MethodPost, "/Auth/Keys?app=NewerApp", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /Auth/Keys second = %d", rec.Code)
	}

	// List again and verify the original ID is still stable
	req = httptest.NewRequest(http.MethodGet, "/Auth/Keys", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Auth/Keys again = %d", rec.Code)
	}
	result = p16DecodeAuthKeysResult(t, rec.Body.Bytes())
	stillFound := false
	for _, item := range result.Items {
		if item.Id == createdID {
			stillFound = true
			break
		}
	}
	if !stillFound {
		t.Fatalf("original key Id %d not found after adding a new key", createdID)
	}

	// Revoke using the ID from create (should work).
	createdKey := strconv.FormatInt(createdID, 10)
	req = httptest.NewRequest(http.MethodDelete, "/Auth/Keys/"+createdKey, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeyRevoke(rec, req, createdKey)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /Auth/Keys/{createdID} = %d, want 204", rec.Code)
	}

	// Verify the key is gone from the list
	req = httptest.NewRequest(http.MethodGet, "/Auth/Keys", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeys(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Auth/Keys after revoke = %d", rec.Code)
	}
	result = p16DecodeAuthKeysResult(t, rec.Body.Bytes())
	for _, item := range result.Items {
		if item.Id == createdID {
			t.Fatalf("revoked key Id %d still in listing", createdID)
		}
	}
}

func TestP16AuthKeysRevoke(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	adminSess, _, _ := e.st.LookupSession(e.adminTok)
	viewerSess, _, _ := e.st.LookupSession(e.viewerTo)

	// Create a key
	key, err := e.st.CreateAPIKey(e.admin.ID, "TestApp", "to-revoke")
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	tokenID := store.TokenID(key.Token)

	// Verify the key works
	lookupSess, _, err := e.st.LookupSession(key.Token)
	if err != nil || lookupSess == nil {
		t.Fatalf("key should be usable before revoke: %v", err)
	}

	// Revoke by TokenID
	req := httptest.NewRequest(http.MethodDelete, "/Auth/Keys/"+tokenID, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleAuthKeyRevoke(rec, req, tokenID)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /Auth/Keys/{tokenID} = %d body=%q, want 204", rec.Code, rec.Body.String())
	}

	// Verify the key no longer works
	_, _, err = e.st.LookupSession(key.Token)
	if err == nil {
		t.Fatal("revoked key should not be retrievable")
	}

	// Revoking again should return 404
	req = httptest.NewRequest(http.MethodDelete, "/Auth/Keys/"+tokenID, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeyRevoke(rec, req, tokenID)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE /Auth/Keys/{tokenID} again = %d, want 404", rec.Code)
	}

	// Non-admin cannot revoke
	key2, _ := e.st.CreateAPIKey(e.admin.ID, "Other", "other")
	req = httptest.NewRequest(http.MethodDelete, "/Auth/Keys/"+store.TokenID(key2.Token), nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.viewer, viewerSess, ClientMeta{Token: e.viewerTo})
	rec = httptest.NewRecorder()
	e.h.handleAuthKeyRevoke(rec, req, store.TokenID(key2.Token))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer DELETE /Auth/Keys/{id} = %d, want 403", rec.Code)
	}
}

func TestP16AuthKeysRevokeByRawToken(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	adminSess, _, _ := e.st.LookupSession(e.adminTok)

	key, err := e.st.CreateAPIKey(e.admin.ID, "TestApp", "revoke-by-token")
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}

	// Revoke by raw token (backward compatibility)
	req := httptest.NewRequest(http.MethodDelete, "/Auth/Keys/"+key.Token, nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req = withAuth(req, e.admin, adminSess, ClientMeta{Token: e.adminTok})
	rec := httptest.NewRecorder()
	e.h.handleAuthKeyRevoke(rec, req, key.Token)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /Auth/Keys/{rawToken} = %d body=%q, want 204", rec.Code, rec.Body.String())
	}

	// Verify revoked
	_, _, err = e.st.LookupSession(key.Token)
	if err == nil {
		t.Fatal("revoked key should not be retrievable")
	}
}

func TestP16LegacyFiltersNotRegressed(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	seedP16Media(t, e)

	// Legacy /Items/Filters still uses the old GetFilterOptions path.
	// Verify the store function still returns the legacy shape.
	fo, err := e.st.GetFilterOptions("")
	if err != nil {
		t.Fatalf("GetFilterOptions: %v", err)
	}
	if fo.Genres == nil || fo.Tags == nil || fo.OfficialRatings == nil || fo.Years == nil {
		t.Fatal("legacy FilterOptions fields should be non-nil empty slices")
	}
	// Genres should be []string (legacy), not NameGuidPair
	for _, g := range fo.Genres {
		if _, ok := any(g).(string); !ok {
			t.Fatalf("legacy genre should be string, got %T", g)
		}
	}
}
