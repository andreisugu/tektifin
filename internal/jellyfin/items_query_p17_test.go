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

// setupItemsQueryP17Test creates a handler with items carrying varying metadata
// presence so the has* query filters can be exercised end-to-end.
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

	// Full metadata: overview + rating + Imdb + Tmdb + Tvdb.
	fullID := store.DeterministicID("movie:Full")
	// No metadata at all.
	bareID := store.DeterministicID("movie:Bare")
	// Overview + rating only, no provider IDs.
	overviewOnlyID := store.DeterministicID("movie:OverviewOnly")
	// Provider IDs only (Imdb), no overview, no rating.
	providerOnlyID := store.DeterministicID("movie:ProviderOnly")

	_ = st.UpsertItem(&store.Item{
		ID: fullID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Full Metadata",
		Overview: "Everything set.", OfficialRating: "PG-13",
		ProviderIDs: map[string]string{"Imdb": "tt0000001", "Tmdb": "1", "Tvdb": "2"},
	})
	_ = st.UpsertItem(&store.Item{
		ID: bareID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Bare",
	})
	_ = st.UpsertItem(&store.Item{
		ID: overviewOnlyID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Overview Only",
		Overview: "Has overview.", OfficialRating: "TV-14",
	})
	_ = st.UpsertItem(&store.Item{
		ID: providerOnlyID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Provider Only",
		ProviderIDs: map[string]string{"Imdb": "tt0000004"},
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

func itemNamesP17(qr QueryResult) []string {
	names := make([]string, 0, len(qr.Items))
	for _, it := range qr.Items {
		names = append(names, it.Name)
	}
	return names
}

// TestItemsQueryP17HasOverview verifies hasOverview=true filters to items with
// a non-empty overview, and that omitting the param returns everything.
func TestItemsQueryP17HasOverview(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// hasOverview=true: only "Full Metadata" and "Overview Only" have overviews.
	qr := getItemsP17(t, h, token, "hasOverview=true")
	names := itemNamesP17(qr)
	if qr.TotalRecordCount != 2 || len(names) != 2 {
		t.Fatalf("hasOverview=true: expected 2, got total=%d names=%v", qr.TotalRecordCount, names)
	}
	for _, n := range names {
		if n == "Bare" || n == "Provider Only" {
			t.Fatalf("hasOverview=true: unexpected item %q", n)
		}
	}

	// No param: all 4 items.
	qr = getItemsP17(t, h, token, "")
	if qr.TotalRecordCount != 4 {
		t.Fatalf("no filter: expected 4, got %d", qr.TotalRecordCount)
	}

	// hasOverview=false is ignored (only true is wired, matching is4K/isHD pattern).
	qr = getItemsP17(t, h, token, "hasOverview=false")
	if qr.TotalRecordCount != 4 {
		t.Fatalf("hasOverview=false: expected 4 (ignored), got %d", qr.TotalRecordCount)
	}
}

// TestItemsQueryP17HasOfficialRating verifies hasOfficialRating=true.
func TestItemsQueryP17HasOfficialRating(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	qr := getItemsP17(t, h, token, "hasOfficialRating=true")
	names := itemNamesP17(qr)
	if qr.TotalRecordCount != 2 || len(names) != 2 {
		t.Fatalf("hasOfficialRating=true: expected 2, got total=%d names=%v", qr.TotalRecordCount, names)
	}
	for _, n := range names {
		if n != "Full Metadata" && n != "Overview Only" {
			t.Fatalf("hasOfficialRating=true: unexpected item %q", n)
		}
	}
}

// TestItemsQueryP17HasProviderIDs verifies hasImdbId/hasTmdbId/hasTvdbId.
func TestItemsQueryP17HasProviderIDs(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// hasImdbId=true: "Full Metadata" and "Provider Only" carry Imdb.
	qr := getItemsP17(t, h, token, "hasImdbId=true")
	names := itemNamesP17(qr)
	if qr.TotalRecordCount != 2 {
		t.Fatalf("hasImdbId=true: expected 2, got total=%d names=%v", qr.TotalRecordCount, names)
	}
	for _, n := range names {
		if n != "Full Metadata" && n != "Provider Only" {
			t.Fatalf("hasImdbId=true: unexpected item %q", n)
		}
	}

	// hasTmdbId=true: only "Full Metadata" carries Tmdb.
	qr = getItemsP17(t, h, token, "hasTmdbId=true")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Full Metadata" {
		t.Fatalf("hasTmdbId=true: expected only Full Metadata, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}

	// hasTvdbId=true: only "Full Metadata" carries Tvdb.
	qr = getItemsP17(t, h, token, "hasTvdbId=true")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Full Metadata" {
		t.Fatalf("hasTvdbId=true: expected only Full Metadata, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}
}

// TestItemsQueryP17CombinedPresenceFilters verifies that multiple has* filters
// compose with AND semantics and with existing filters like includeItemTypes.
func TestItemsQueryP17CombinedPresenceFilters(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// hasOverview=true + hasImdbId=true: only "Full Metadata" has both.
	qr := getItemsP17(t, h, token, "hasOverview=true&hasImdbId=true")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Full Metadata" {
		t.Fatalf("hasOverview+hasImdbId: expected only Full Metadata, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}

	// hasOverview=true + includeItemTypes=Movie: all matches are movies anyway.
	qr = getItemsP17(t, h, token, "hasOverview=true&includeItemTypes=Movie")
	if qr.TotalRecordCount != 2 {
		t.Fatalf("hasOverview+includeItemTypes: expected 2, got %d", qr.TotalRecordCount)
	}

	// hasOverview=true + searchTerm=Full: only "Full Metadata" matches both.
	qr = getItemsP17(t, h, token, "hasOverview=true&searchTerm=Full")
	if qr.TotalRecordCount != 1 || itemNamesP17(qr)[0] != "Full Metadata" {
		t.Fatalf("hasOverview+searchTerm: expected only Full Metadata, got total=%d names=%v",
			qr.TotalRecordCount, itemNamesP17(qr))
	}

	// Paging: hasOverview=true&limit=1 returns 1 item, total=2.
	qr = getItemsP17(t, h, token, "hasOverview=true&limit=1")
	if qr.TotalRecordCount != 2 || len(qr.Items) != 1 {
		t.Fatalf("hasOverview+limit=1: expected total=2 len=1, got total=%d len=%d",
			qr.TotalRecordCount, len(qr.Items))
	}

	// enableTotalRecordCount=false: total equals page length.
	qr = getItemsP17(t, h, token, "hasOverview=true&enableTotalRecordCount=false")
	if qr.TotalRecordCount != len(qr.Items) {
		t.Fatalf("hasOverview+skipCount: expected total=%d, got %d",
			len(qr.Items), qr.TotalRecordCount)
	}
}

// TestItemsQueryP17PresenceCaseInsensitive verifies that parameter names are
// matched case-insensitively, consistent with all other /Items params.
func TestItemsQueryP17PresenceCaseInsensitive(t *testing.T) {
	h, st, _, token := setupItemsQueryP17Test(t)
	defer st.Close()

	// PascalCase variant.
	qr := getItemsP17(t, h, token, "HasOverview=true")
	if qr.TotalRecordCount != 2 {
		t.Fatalf("HasOverview=true: expected 2, got %d", qr.TotalRecordCount)
	}

	// Mixed-case value.
	qr = getItemsP17(t, h, token, "hasOverview=True")
	if qr.TotalRecordCount != 2 {
		t.Fatalf("hasOverview=True: expected 2, got %d", qr.TotalRecordCount)
	}

	// The /Users/{id}/Items alias must behave identically.
	adminUser, err := st.GetUserByUsername("admin")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?hasOverview=true", nil)
	req.Header.Set("X-Emby-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/Users/{id}/Items hasOverview: expected 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"TotalRecordCount":2`) {
		t.Fatalf("/Users/{id}/Items hasOverview: expected count 2, got %s", rec.Body.String())
	}
}
