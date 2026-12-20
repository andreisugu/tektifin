package jellyfin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

type p22TestFixture struct {
	h               *Handler
	st              *store.Store
	admin           *store.User
	viewer          *store.User
	libMovies       string
	libShows        string
	movie           string
	trailer         string
	similar         string
	restricted      string
	restrictedTrail string
	otherLibrary    string
}

func newP22TestFixture(t *testing.T) *p22TestFixture {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, err := st.GetOrCreateServerID()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.Libraries = []config.LibraryConfig{
		{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
	}
	f := &p22TestFixture{h: NewHandler(cfg, st, nil, nil, nil, serverID), st: st}
	f.libMovies = store.DeterministicID("library:Movies")
	f.libShows = store.DeterministicID("library:Shows")
	if err := st.SyncLibraries([]store.Library{
		{ID: f.libMovies, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: f.libShows, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
	}); err != nil {
		t.Fatal(err)
	}
	f.admin, err = st.CreateUser("p22-admin", "", true, "auto")
	if err != nil {
		t.Fatal(err)
	}
	f.admin.Policy.EnableContentDeletion = true
	f.viewer, err = st.CreateUser("p22-viewer", "", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserPermissions(f.viewer.ID, []string{f.libMovies}, 7); err != nil {
		t.Fatal(err)
	}
	f.viewer, err = st.GetUserByID(f.viewer.ID)
	if err != nil {
		t.Fatal(err)
	}

	f.movie = store.DeterministicID("p22:movie")
	f.trailer = store.DeterministicID("p22:trailer")
	f.similar = store.DeterministicID("p22:similar")
	f.restricted = store.DeterministicID("p22:restricted")
	f.restrictedTrail = store.DeterministicID("p22:restricted-trailer")
	f.otherLibrary = store.DeterministicID("p22:other-library")
	items := []*store.Item{
		{ID: f.movie, LibraryID: f.libMovies, ParentID: f.libMovies, Kind: "Movie", Name: "Base", Year: 2024, OfficialRating: "PG-13", Genres: []string{"Drama"}, Studios: []string{"Studio"}},
		{ID: f.trailer, LibraryID: f.libMovies, ParentID: f.movie, SeriesID: f.movie, Kind: "Trailer", Name: "Base trailer", Year: 2024, OfficialRating: "PG-13"},
		{ID: f.similar, LibraryID: f.libMovies, ParentID: f.libMovies, Kind: "Movie", Name: "Similar", Year: 2024, OfficialRating: "PG-13", Genres: []string{"Drama"}, Studios: []string{"Studio"}},
		{ID: f.restricted, LibraryID: f.libMovies, ParentID: f.libMovies, Kind: "Movie", Name: "Restricted", Year: 2023, OfficialRating: "R", Genres: []string{"Drama"}, Studios: []string{"Studio"}},
		{ID: f.restrictedTrail, LibraryID: f.libMovies, ParentID: f.restricted, SeriesID: f.restricted, Kind: "Trailer", Name: "Restricted trailer", Year: 2023, OfficialRating: "R"},
		{ID: f.otherLibrary, LibraryID: f.libShows, ParentID: f.libShows, Kind: "Movie", Name: "Other library", Year: 2022},
	}
	for _, item := range items {
		if err := st.UpsertItem(item); err != nil {
			t.Fatalf("upsert %s: %v", item.ID, err)
		}
	}
	return f
}

func (f *p22TestFixture) request(method, path string, u *store.User) (*httptest.ResponseRecorder, bool) {
	req := httptest.NewRequest(method, path, nil)
	if u != nil {
		req = withAuth(req, u, nil, ClientMeta{})
	}
	trimmed := strings.TrimRight(req.URL.Path, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	lower := strings.ToLower(trimmed)
	rec := httptest.NewRecorder()
	handled := f.h.routeP2LibraryItems(rec, req, splitPath(trimmed), splitPath(lower), lower)
	return rec, handled
}

func (f *p22TestFixture) do(t *testing.T, method, path string, u *store.User) *httptest.ResponseRecorder {
	t.Helper()
	rec, handled := f.request(method, path, u)
	if !handled {
		t.Fatalf("route was not handled: %s %s", method, path)
	}
	return rec
}

func p22DecodeQuery(t *testing.T, rec *httptest.ResponseRecorder) QueryResult {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var result QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode query result: %v (%s)", err, rec.Body.String())
	}
	return result
}

func p22ResultIDs(result QueryResult) map[string]bool {
	ids := make(map[string]bool, len(result.Items))
	for _, item := range result.Items {
		ids[item.Id] = true
	}
	return ids
}

func TestP2_2DeleteRoutes(t *testing.T) {
	f := newP22TestFixture(t)
	if rec := f.do(t, http.MethodDelete, "/Items/"+f.movie, f.viewer); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer delete status = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodDelete, "/Items?ids=", f.admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty ids status = %d", rec.Code)
	}
	unknown := store.DeterministicID("p22:unknown")
	if rec := f.do(t, http.MethodDelete, "/Items/"+unknown, f.admin); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown delete status = %d", rec.Code)
	}
	f.admin.Policy.EnableContentDeletion = false
	if rec := f.do(t, http.MethodDelete, "/Items?ids="+f.otherLibrary, f.admin); rec.Code != http.StatusForbidden {
		t.Fatalf("deletion-disabled bulk admin status = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodDelete, "/Items/"+f.movie, f.admin); rec.Code != http.StatusNoContent {
		t.Fatalf("single delete status = %d, body = %s", rec.Code, rec.Body.String())
	}
	f.admin.Policy.EnableContentDeletion = true
	for _, id := range []string{f.movie, f.trailer} {
		if _, err := f.st.GetItem(id, "", false); err == nil {
			t.Fatalf("item %s still exists after delete", id)
		}
	}
	if rec := f.do(t, http.MethodDelete, "/Items?ids="+f.similar+"|"+f.restricted, f.admin); rec.Code != http.StatusNoContent {
		t.Fatalf("bulk delete status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if rec := f.do(t, http.MethodDelete, "/Items?ids="+f.otherLibrary, f.admin); rec.Code != http.StatusNoContent {
		t.Fatalf("CSV delete status = %d", rec.Code)
	}
}

func TestP2_2LibraryEventRoutes(t *testing.T) {
	f := newP22TestFixture(t)
	paths := []string{
		"/Library/Movies/Added?tmdbId=1&imdbId=tt1",
		"/Library/Movies/Updated?tmdbId=1&imdbId=tt1",
		"/Library/Series/Added?tvdbId=2",
		"/Library/Series/Updated?tvdbId=2",
	}
	for _, path := range paths {
		if rec := f.do(t, http.MethodPost, path, f.admin); rec.Code != http.StatusNoContent {
			t.Fatalf("POST %s admin status = %d", path, rec.Code)
		}
		if rec := f.do(t, http.MethodPost, path, f.viewer); rec.Code != http.StatusForbidden {
			t.Fatalf("POST %s viewer status = %d", path, rec.Code)
		}
	}
	if rec := f.do(t, http.MethodPost, paths[0], nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous webhook status = %d", rec.Code)
	}
}

func TestP2_2OptionsAndPhysicalPaths(t *testing.T) {
	f := newP22TestFixture(t)
	rec := f.do(t, http.MethodGet, "/Libraries/AvailableOptions", f.admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("available options status = %d", rec.Code)
	}
	var options p22LibraryOptionsResult
	if err := json.Unmarshal(rec.Body.Bytes(), &options); err != nil {
		t.Fatal(err)
	}
	if len(options.TypeOptions) != 3 || options.MetadataReaders == nil || options.MetadataSavers == nil || options.SubtitleFetchers == nil {
		t.Fatalf("options = %+v", options)
	}
	rec = f.do(t, http.MethodGet, "/Libraries/AvailableOptions?libraryContentType=movies&isNewLibrary=true", f.admin)
	if err := json.Unmarshal(rec.Body.Bytes(), &options); err != nil {
		t.Fatal(err)
	}
	if len(options.TypeOptions) != 1 || options.TypeOptions[0].Type != "Movie" {
		t.Fatalf("filtered options = %+v", options.TypeOptions)
	}
	if rec := f.do(t, http.MethodGet, "/Libraries/AvailableOptions?isNewLibrary=bad", f.admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid isNewLibrary status = %d", rec.Code)
	}
	// Official Jellyfin allows any authenticated user to read AvailableOptions.
	if rec := f.do(t, http.MethodGet, "/Libraries/AvailableOptions", f.viewer); rec.Code != http.StatusOK {
		t.Fatalf("viewer options status = %d", rec.Code)
	}

	rec = f.do(t, http.MethodGet, "/Library/PhysicalPaths", f.admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("physical paths status = %d", rec.Code)
	}
	var paths []string
	if err := json.Unmarshal(rec.Body.Bytes(), &paths); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "Movies,Shows" {
		t.Fatalf("physical paths = %v", paths)
	}
	f.h.cfg.MediaDir = "/srv/media"
	rec = f.do(t, http.MethodGet, "/Library/PhysicalPaths", f.admin)
	if err := json.Unmarshal(rec.Body.Bytes(), &paths); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, ",") != "/srv/media/Movies,/srv/media/Shows" {
		t.Fatalf("media paths = %v", paths)
	}
	if rec := f.do(t, http.MethodGet, "/Library/PhysicalPaths", f.viewer); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer physical paths status = %d", rec.Code)
	}
}

func TestP2_2CriticReviews(t *testing.T) {
	f := newP22TestFixture(t)
	for _, u := range []*store.User{f.admin, f.viewer} {
		result := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Items/"+f.movie+"/CriticReviews", u))
		if len(result.Items) != 0 || result.TotalRecordCount != 0 || result.StartIndex != 0 {
			t.Fatalf("critic reviews = %+v", result)
		}
	}
	if rec := f.do(t, http.MethodGet, "/Items/"+f.restricted+"/CriticReviews", f.viewer); rec.Code != http.StatusNotFound {
		t.Fatalf("restricted reviews status = %d", rec.Code)
	}
	// Official Jellyfin returns 200 with an empty QueryResult for unknown IDs.
	missingResult := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Items/"+store.DeterministicID("p22:missing")+"/CriticReviews", f.admin))
	if len(missingResult.Items) != 0 || missingResult.TotalRecordCount != 0 || missingResult.StartIndex != 0 {
		t.Fatalf("missing reviews = %+v", missingResult)
	}
	if rec := f.do(t, http.MethodGet, "/Items/"+f.movie+"/CriticReviews", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous reviews status = %d", rec.Code)
	}
}

func TestP2_2YearsRoutes(t *testing.T) {
	f := newP22TestFixture(t)
	adminResult := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Years", f.admin))
	if adminResult.TotalRecordCount != 3 || len(adminResult.Items) != 3 || adminResult.Items[0].Name != "2024" {
		t.Fatalf("admin years = %+v", adminResult)
	}
	if adminResult.Items[0].Type != "Year" || adminResult.Items[0].Id != store.DeterministicID("year:2024") {
		t.Fatalf("year DTO = %+v", adminResult.Items[0])
	}
	viewerResult := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Years", f.viewer))
	if viewerResult.TotalRecordCount != 1 || len(viewerResult.Items) != 1 || viewerResult.Items[0].Name != "2024" {
		t.Fatalf("viewer years = %+v", viewerResult)
	}

	rec := f.do(t, http.MethodGet, "/Years/2024", f.admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("single year status = %d", rec.Code)
	}
	var year BaseItemDto
	if err := json.Unmarshal(rec.Body.Bytes(), &year); err != nil {
		t.Fatal(err)
	}
	if year.Type != "Year" || year.Name != "2024" {
		t.Fatalf("single year = %+v", year)
	}
	if rec := f.do(t, http.MethodGet, "/Years/not-a-year", f.admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid year status = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodGet, "/Years/not-a-year", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous invalid year status = %d", rec.Code)
	}
	// Official Jellyfin returns 200 for any valid year integer, even when no
	// items have that year.
	rec = f.do(t, http.MethodGet, "/Years/1999", f.admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("missing year status = %d, want 200", rec.Code)
	}
	var missingYear map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &missingYear); err != nil {
		t.Fatal(err)
	}
	if missingYear["Type"] != "Year" || missingYear["Name"] != "1999" {
		t.Fatalf("missing year DTO = %+v", missingYear)
	}
	// Restricted year for a viewer is also 200 (official behavior).
	rec = f.do(t, http.MethodGet, "/Years/2023", f.viewer)
	if rec.Code != http.StatusOK {
		t.Fatalf("restricted year status = %d, want 200", rec.Code)
	}
	if rec := f.do(t, http.MethodGet, "/Years?userId="+f.admin.ID, f.viewer); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-user years status = %d", rec.Code)
	}
	paged := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Years?startIndex=1&limit=1&sortOrder=Ascending", f.admin))
	if paged.TotalRecordCount != 3 || len(paged.Items) != 1 || paged.Items[0].Name != "2023" || paged.StartIndex != 1 {
		t.Fatalf("paged years = %+v", paged)
	}
	if rec := f.do(t, http.MethodGet, "/Years?limit=nope", f.admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid limit status = %d", rec.Code)
	}
}

func TestP2_2TrailerRoutes(t *testing.T) {
	f := newP22TestFixture(t)
	adminResult := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Trailers", f.admin))
	if adminResult.TotalRecordCount != 4 || len(adminResult.Items) != 4 {
		t.Fatalf("admin trailers = %+v", adminResult)
	}
	viewerResult := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Trailers", f.viewer))
	if viewerResult.TotalRecordCount != 2 || len(viewerResult.Items) != 2 {
		t.Fatalf("viewer trailers = %+v", viewerResult)
	}
	ids := p22ResultIDs(viewerResult)
	if !ids[f.movie] || !ids[f.trailer] || ids[f.restricted] || ids[f.restrictedTrail] {
		t.Fatalf("viewer trailer IDs = %v", ids)
	}
	onlyTrailers := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Trailers?includeItemTypes=Trailer", f.admin))
	if onlyTrailers.TotalRecordCount != 2 || len(onlyTrailers.Items) != 2 {
		t.Fatalf("trailer-only result = %+v", onlyTrailers)
	}
	paged := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Trailers?startIndex=1&limit=1", f.admin))
	if paged.TotalRecordCount != 4 || len(paged.Items) != 1 || paged.StartIndex != 1 {
		t.Fatalf("paged trailers = %+v", paged)
	}

	similar := p22DecodeQuery(t, f.do(t, http.MethodGet, "/Trailers/"+f.movie+"/Similar", f.viewer))
	ids = p22ResultIDs(similar)
	if !ids[f.similar] || ids[f.restricted] || ids[f.restrictedTrail] {
		t.Fatalf("similar trailer IDs = %v", ids)
	}
	if rec := f.do(t, http.MethodGet, "/Trailers/"+f.restricted+"/Similar", f.viewer); rec.Code != http.StatusNotFound {
		t.Fatalf("restricted similar status = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodGet, "/Trailers/"+store.DeterministicID("p22:missing")+"/Similar", f.admin); rec.Code != http.StatusNotFound {
		t.Fatalf("missing similar status = %d", rec.Code)
	}
	if rec := f.do(t, http.MethodGet, "/Trailers?limit=nope", f.admin); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid trailer limit status = %d", rec.Code)
	}
}

func TestP2_2ConcurrentReads(t *testing.T) {
	f := newP22TestFixture(t)
	cases := []struct {
		path string
		u    *store.User
	}{
		{"/Years", f.viewer},
		{"/Trailers", f.viewer},
		{"/Items/" + f.movie + "/CriticReviews", f.viewer},
		{"/Trailers/" + f.movie + "/Similar", f.viewer},
		{"/Libraries/AvailableOptions", f.admin},
		{"/Library/PhysicalPaths", f.admin},
	}
	var wg sync.WaitGroup
	errs := make(chan error, 128)
	for i := 0; i < 8; i++ {
		for _, tc := range cases {
			wg.Add(1)
			go func(path string, u *store.User) {
				defer wg.Done()
				rec, handled := f.request(http.MethodGet, path, u)
				if !handled {
					errs <- fmt.Errorf("unhandled %s", path)
					return
				}
				if rec.Code != http.StatusOK {
					errs <- fmt.Errorf("%s status %d: %s", path, rec.Code, rec.Body.String())
				}
			}(tc.path, tc.u)
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestP2_2WebhookTriggersScanner(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()
	cfg := config.DefaultConfig()
	cfg.Libraries = []config.LibraryConfig{{Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}
	libID := store.DeterministicID("library:Movies")
	if err := st.SyncLibraries([]store.Library{{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}); err != nil {
		t.Fatal(err)
	}
	dav, err := storage.NewLocalFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	scanner := metadata.NewScanner(st, dav, nil)
	t.Cleanup(func() { scanner.Cancel() })
	h := NewHandler(cfg, st, dav, nil, scanner, serverID)
	admin, err := st.CreateUser("p22-scan-admin", "", true, "auto")
	if err != nil {
		t.Fatal(err)
	}
	req := withAuth(httptest.NewRequest(http.MethodPost, "/Library/Movies/Added?tmdbId=1", nil), admin, nil, ClientMeta{})
	trimmed := strings.TrimRight(req.URL.Path, "/")
	lower := strings.ToLower(trimmed)
	rec := httptest.NewRecorder()
	if !h.routeP2LibraryItems(rec, req, splitPath(trimmed), splitPath(lower), lower) || rec.Code != http.StatusNoContent {
		t.Fatalf("webhook status = %d, body = %s", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for scanner.Status().FinishedAt.IsZero() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	status := scanner.Status()
	if status.FinishedAt.IsZero() {
		t.Fatal("scanner did not finish after webhook")
	}
	if status.LastError != "" {
		t.Fatalf("scanner error: %s", status.LastError)
	}
}
