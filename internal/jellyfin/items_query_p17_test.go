package jellyfin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// setupItemsQueryP17Test creates a handler whose fixture mirrors the official
// 10.10.7 probe: one movie (overview, rating, Imdb+Tmdb, no Tvdb), two series
// (overviews, ratings, Imdb+Tmdb+Tvdb), plus a bare item with no metadata to
// exercise the false polarity.
func setupItemsQueryP17Test(t *testing.T) (*Handler, *store.Store, string, string) {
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
	adminSession, _ := st.CreateSession(adminUser.ID, "TestClient", "TestDevice", "tid", "1.0", false, "")

	libID := store.DeterministicID("library:Mix")
	_ = st.SyncLibraries([]store.Library{
		{ID: libID, Name: "Mix", CollectionType: "mixed", Prefix: "Mix"},
	})

	movID := store.DeterministicID("movie:Probe")
	serAID := store.DeterministicID("series:ProbeA")
	serBID := store.DeterministicID("series:ProbeB")
	bareID := store.DeterministicID("movie:Bare")

	_ = st.UpsertItem(&store.Item{
		ID: movID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Probe Movie",
		Overview: "Movie overview.", OfficialRating: "PG-13",
		ProviderIDs: map[string]string{"Imdb": "tt0000001", "Tmdb": "101"},
	})
	_ = st.UpsertItem(&store.Item{
		ID: serAID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Probe Series A",
		Overview: "Series A overview.", OfficialRating: "TV-14",
		ProviderIDs: map[string]string{"Imdb": "tt0000002", "Tmdb": "102", "Tvdb": "201"},
	})
	_ = st.UpsertItem(&store.Item{
		ID: serBID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Probe Series B",
		Overview: "Series B overview.", OfficialRating: "TV-MA",
		ProviderIDs: map[string]string{"Imdb": "tt0000003", "Tmdb": "103", "Tvdb": "202"},
	})
	_ = st.UpsertItem(&store.Item{
		ID: bareID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Bare",
	})

	return h, st, libID, adminSession.Token
}

// getItemsP17 issues an authenticated GET /Items and returns the parsed result.
func getItemsP17(t *testing.T, h *Handler, token, rawQuery string) QueryResult {
	t.Helper()
	url := "/Items"
	if rawQuery != "" {
		url += "?" + rawQuery
	}
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Emby-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: expected 200, got %d: %s", url, rec.Code, rec.Body.String())
	}
	var qr QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil {
		t.Fatalf("GET %s: unmarshal: %v", url, err)
	}
	return qr
}

// getItemsRawP17 issues an authenticated GET /Items and returns status + body
// without assuming 200, for invalid-value tests.
func getItemsRawP17(t *testing.T, h *Handler, token, rawQuery string) (int, string) {
	t.Helper()
	url := "/Items?" + rawQuery
	req := httptest.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Emby-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func itemNamesP17(qr QueryResult) []string {
	names := make([]string, 0, len(qr.Items))
	for _, it := range qr.Items {
		names = append(names, it.Name)
	}
	return names
}

// TestItemsQueryP17HasOverviewTriState verifies hasOverview as a tri-state
// filter: true=present, false=absent, absent=unfiltered.
func TestItemsQueryP17HasOverviewTriState(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// true: movie + 2 series have overviews; bare does not. Expect 3.
	qr := getItemsP17(t, h, token, "hasOverview=true")
	if qr.TotalRecordCount != 3 {
		t.Fatalf("hasOverview=true: expected 3, got %d names=%v", qr.TotalRecordCount, itemNamesP17(qr))
	}
	for _, n := range itemNamesP17(qr) {
		if n == "Bare" {
			t.Fatal("hasOverview=true: Bare has no overview but was returned")
		}
	}

	// false: only Bare lacks an overview. Expect 1.
	qr = getItemsP17(t, h, token, "hasOverview=false")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Bare" {
		t.Fatalf("hasOverview=false: expected only Bare, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}

	// absent: all 4.
	qr = getItemsP17(t, h, token, "")
	if qr.TotalRecordCount != 4 {
		t.Fatalf("hasOverview absent: expected 4, got %d", qr.TotalRecordCount)
	}
}

// TestItemsQueryP17HasOfficialRatingTriState verifies hasOfficialRating tri-state.
func TestItemsQueryP17HasOfficialRatingTriState(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// true: movie + 2 series have ratings. Expect 3.
	qr := getItemsP17(t, h, token, "hasOfficialRating=true")
	if qr.TotalRecordCount != 3 {
		t.Fatalf("hasOfficialRating=true: expected 3, got %d", qr.TotalRecordCount)
	}

	// false: only Bare. Expect 1.
	qr = getItemsP17(t, h, token, "hasOfficialRating=false")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Bare" {
		t.Fatalf("hasOfficialRating=false: expected only Bare, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}
}

// TestItemsQueryP17HasImdbIdTriState verifies hasImdbId tri-state.
func TestItemsQueryP17HasImdbIdTriState(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// true: movie + 2 series have Imdb. Expect 3.
	qr := getItemsP17(t, h, token, "hasImdbId=true")
	if qr.TotalRecordCount != 3 {
		t.Fatalf("hasImdbId=true: expected 3, got %d", qr.TotalRecordCount)
	}

	// false: only Bare. Expect 1.
	qr = getItemsP17(t, h, token, "hasImdbId=false")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Bare" {
		t.Fatalf("hasImdbId=false: expected only Bare, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}
}

// TestItemsQueryP17HasTmdbIdTriState verifies hasTmdbId tri-state.
func TestItemsQueryP17HasTmdbIdTriState(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// true: movie + 2 series have Tmdb. Expect 3.
	qr := getItemsP17(t, h, token, "hasTmdbId=true")
	if qr.TotalRecordCount != 3 {
		t.Fatalf("hasTmdbId=true: expected 3, got %d", qr.TotalRecordCount)
	}

	// false: only Bare. Expect 1.
	qr = getItemsP17(t, h, token, "hasTmdbId=false")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Bare" {
		t.Fatalf("hasTmdbId=false: expected only Bare, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}
}

// TestItemsQueryP17HasTvdbIdTriState verifies hasTvdbId tri-state. This is the
// discriminating case from the official probe: the movie lacks Tvdb while both
// series carry it, so true and false return disjoint non-empty sets.
func TestItemsQueryP17HasTvdbIdTriState(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// true: only the 2 series have Tvdb. Expect 2.
	qr := getItemsP17(t, h, token, "hasTvdbId=true")
	if qr.TotalRecordCount != 2 {
		t.Fatalf("hasTvdbId=true: expected 2 series, got %d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}
	for _, n := range itemNamesP17(qr) {
		if n == "Probe Movie" || n == "Bare" {
			t.Fatalf("hasTvdbId=true: %q lacks Tvdb but was returned", n)
		}
	}

	// false: movie + bare lack Tvdb. Expect 2.
	qr = getItemsP17(t, h, token, "hasTvdbId=false")
	if qr.TotalRecordCount != 2 {
		t.Fatalf("hasTvdbId=false: expected movie+bare, got %d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}
	for _, n := range itemNamesP17(qr) {
		if strings.HasPrefix(n, "Probe Series") {
			t.Fatalf("hasTvdbId=false: %q has Tvdb but was returned", n)
		}
	}
}

// TestItemsQueryP17InvalidBooleanReturns400 verifies that each of the five
// has* params rejects invalid values with the official 400 ProblemDetails
// shape: errors.<camelCaseParam>.0 = "The value 'garbage' is not valid."
func TestItemsQueryP17InvalidBooleanReturns400(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	for _, param := range []string{
		"hasOverview", "hasOfficialRating", "hasImdbId", "hasTmdbId", "hasTvdbId",
	} {
		code, body := getItemsRawP17(t, h, token, param+"=garbage")
		if code != http.StatusBadRequest {
			t.Fatalf("%s=garbage: expected 400, got %d: %s", param, code, body)
		}
		var problem struct {
			Type   string              `json:"type"`
			Title  string              `json:"title"`
			Status int                 `json:"status"`
			Errors map[string][]string `json:"errors"`
		}
		if err := json.Unmarshal([]byte(body), &problem); err != nil {
			t.Fatalf("%s=garbage: body is not ProblemDetails JSON: %v: %s", param, err, body)
		}
		if problem.Status != http.StatusBadRequest {
			t.Fatalf("%s=garbage: expected status 400 in body, got %d", param, problem.Status)
		}
		msgs, ok := problem.Errors[param]
		if !ok || len(msgs) == 0 {
			t.Fatalf("%s=garbage: expected errors.%s key, got %v", param, param, problem.Errors)
		}
		want := "The value 'garbage' is not valid."
		if msgs[0] != want {
			t.Fatalf("%s=garbage: expected %q, got %q", param, want, msgs[0])
		}
	}
}

// TestItemsQueryP17InvalidBooleanContentType verifies the 400 response carries
// a JSON content type. The shared writeJSON helper emits application/json; the
// official server uses application/problem+json. That Content-Type discrepancy
// is pre-existing across all writeWireValidationProblem call sites and is
// tracked separately — this test asserts the status and body shape, which are
// the probe-confirmed contract.
func TestItemsQueryP17InvalidBooleanContentType(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	req := httptest.NewRequest(http.MethodGet, "/Items?hasOverview=garbage", nil)
	req.Header.Set("X-Emby-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	ct := rec.Header().Get("Content-Type")
	if !strings.Contains(ct, "json") {
		t.Fatalf("expected a JSON content type, got %q", ct)
	}
}

// TestItemsQueryP17CombinedTriStateFilters verifies that tri-state filters
// compose with AND semantics, with includeItemTypes, searchTerm, paging, and
// enableTotalRecordCount.
func TestItemsQueryP17CombinedTriStateFilters(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// hasOverview=true + hasTvdbId=true: only the 2 series have both.
	qr := getItemsP17(t, h, token, "hasOverview=true&hasTvdbId=true")
	if qr.TotalRecordCount != 2 {
		t.Fatalf("hasOverview=true+hasTvdbId=true: expected 2, got %d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}

	// hasOverview=true + hasTvdbId=false: only the movie has overview but no Tvdb.
	qr = getItemsP17(t, h, token, "hasOverview=true&hasTvdbId=false")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Probe Movie" {
		t.Fatalf("hasOverview=true+hasTvdbId=false: expected only Probe Movie, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}

	// hasOverview=false + hasImdbId=false: only Bare has neither.
	qr = getItemsP17(t, h, token, "hasOverview=false&hasImdbId=false")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Bare" {
		t.Fatalf("hasOverview=false+hasImdbId=false: expected only Bare, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}

	// Combined with includeItemTypes: hasOverview=true + kind=Series.
	qr = getItemsP17(t, h, token, "hasOverview=true&includeItemTypes=Series")
	if qr.TotalRecordCount != 2 {
		t.Fatalf("hasOverview=true+kind=Series: expected 2, got %d", qr.TotalRecordCount)
	}

	// Combined with searchTerm: hasOverview=true + searchTerm=Probe.
	qr = getItemsP17(t, h, token, "hasOverview=true&searchTerm=Probe")
	if qr.TotalRecordCount != 3 {
		t.Fatalf("hasOverview=true+searchTerm=Probe: expected 3, got %d", qr.TotalRecordCount)
	}

	// Paging: hasOverview=true&limit=1 returns 1 item, total=3.
	qr = getItemsP17(t, h, token, "hasOverview=true&limit=1")
	if qr.TotalRecordCount != 3 || len(qr.Items) != 1 {
		t.Fatalf("hasOverview=true+limit=1: expected total=3 len=1, got total=%d len=%d",
			qr.TotalRecordCount, len(qr.Items))
	}

	// enableTotalRecordCount=false: total equals page length.
	qr = getItemsP17(t, h, token, "hasOverview=true&enableTotalRecordCount=false")
	if qr.TotalRecordCount != len(qr.Items) {
		t.Fatalf("hasOverview=true+skipCount: expected total=%d, got %d",
			len(qr.Items), qr.TotalRecordCount)
	}
}

// TestItemsQueryP17CaseInsensitiveNames verifies that parameter names are
// matched case-insensitively and that the /Users/{id}/Items alias behaves
// identically for the tri-state filters.
func TestItemsQueryP17CaseInsensitiveNames(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// PascalCase variant.
	qr := getItemsP17(t, h, token, "HasOverview=true")
	if qr.TotalRecordCount != 3 {
		t.Fatalf("HasOverview=true: expected 3, got %d", qr.TotalRecordCount)
	}

	// PascalCase false variant.
	qr = getItemsP17(t, h, token, "HasTvdbId=false")
	if qr.TotalRecordCount != 2 {
		t.Fatalf("HasTvdbId=false: expected 2, got %d", qr.TotalRecordCount)
	}

	// Mixed-case value.
	qr = getItemsP17(t, h, token, "hasOverview=True")
	if qr.TotalRecordCount != 3 {
		t.Fatalf("hasOverview=True: expected 3, got %d", qr.TotalRecordCount)
	}

	qr = getItemsP17(t, h, token, "hasOverview=False")
	if qr.TotalRecordCount != 1 {
		t.Fatalf("hasOverview=False: expected 1, got %d", qr.TotalRecordCount)
	}

	// The /Users/{id}/Items alias must behave identically.
	adminUser, err := st.GetUserByUsername("admin")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?hasTvdbId=false", nil)
	req.Header.Set("X-Emby-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/Users/{id}/Items hasTvdbId=false: expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"TotalRecordCount":2`) {
		t.Fatalf("/Users/{id}/Items hasTvdbId=false: expected count 2, got %s", rec.Body.String())
	}
}

// TestItemsQueryP17InvalidBooleanCaseInsensitiveFieldName verifies that the
// 400 error key uses the camelCase param name even when the client sends a
// different case.
func TestItemsQueryP17InvalidBooleanCaseInsensitiveFieldName(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// Client sends PascalCase; the error key must still be camelCase.
	code, body := getItemsRawP17(t, h, token, "HasOverview=garbage")
	if code != http.StatusBadRequest {
		t.Fatalf("HasOverview=garbage: expected 400, got %d", code)
	}
	var problem struct {
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &problem); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := problem.Errors["hasOverview"]; !ok {
		t.Fatalf("expected errors.hasOverview key, got %v", problem.Errors)
	}
}
