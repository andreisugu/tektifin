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

// setupBoolHandlerP17 creates a handler with items covering width boundaries,
// subtitle presence, and played/favorite state for end-to-end boolean filter
// tests through the real HTTP route.
func setupBoolHandlerP17(t *testing.T) (*Handler, *store.Store, string, string, string) {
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
	viewerUser, _ := st.CreateUser("viewer", "secret456", false, "auto")
	viewerSession, _ := st.CreateSession(viewerUser.ID, "TestClient", "TestDevice", "tid2", "1.0", false, "")

	libID := store.DeterministicID("library:BoolHTTP")
	_ = st.SyncLibraries([]store.Library{
		{ID: libID, Name: "BoolHTTP", CollectionType: "mixed", Prefix: "BoolHTTP"},
	})

	// HD movie (1920 width), SD movie (800 width), 4K movie (3840 width).
	hdID := store.DeterministicID("movie:BoolHTTP/HD")
	sdID := store.DeterministicID("movie:BoolHTTP/SD")
	uhdID := store.DeterministicID("movie:BoolHTTP/UHD")
	subID := store.DeterministicID("movie:BoolHTTP/WithSubs")
	seriesID := store.DeterministicID("series:BoolHTTP/Show")
	epID := store.DeterministicID("episode:BoolHTTP/Show/S1E1")

	_ = st.UpsertItem(&store.Item{ID: hdID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "HD Movie"})
	_ = st.UpsertItem(&store.Item{ID: sdID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "SD Movie"})
	_ = st.UpsertItem(&store.Item{ID: uhdID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "UHD Movie"})
	_ = st.UpsertItem(&store.Item{ID: subID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Sub Movie"})
	_ = st.UpsertItem(&store.Item{ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Bool Show"})
	_ = st.UpsertItem(&store.Item{ID: epID, LibraryID: libID, ParentID: seriesID, SeriesID: seriesID, Kind: "Episode", Name: "Bool Ep", SeasonNum: 1, EpisodeNum: 1})

	_ = st.ReplaceMediaStreams(hdID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080},
	})
	_ = st.ReplaceMediaStreams(sdID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "h264", Width: 800, Height: 600},
	})
	_ = st.ReplaceMediaStreams(uhdID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 3840, Height: 2160},
	})
	_ = st.ReplaceMediaStreams(subID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080},
		{StreamIndex: 1, StreamType: "Subtitle", Codec: "subrip", Language: "eng"},
	})
	_ = st.ReplaceMediaStreams(epID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080},
		{StreamIndex: 1, StreamType: "Subtitle", Codec: "vtt", Language: "eng", IsExternal: true},
	})

	// Admin: played the episode, favorited HD Movie.
	trueVal := true
	_, _ = st.UpdateUserData(adminUser.ID, epID, nil, &trueVal, nil, nil, nil)
	_, _ = st.SetFavorite(adminUser.ID, hdID, true)

	return h, st, adminSession.Token, viewerSession.Token, adminUser.ID
}

func getItemsBoolP17(t *testing.T, h *Handler, token, rawQuery string) QueryResult {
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

func getItemsBoolRawP17(t *testing.T, h *Handler, token, rawQuery string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/Items?"+rawQuery, nil)
	req.Header.Set("X-Emby-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func boolNamesP17(qr QueryResult) map[string]bool {
	m := make(map[string]bool, len(qr.Items))
	for _, it := range qr.Items {
		m[it.Name] = true
	}
	return m
}

// TestBoolFiltersGarbage400P17 verifies all five boolean params return 400
// with the field-specific ProblemDetails shape for invalid values.
func TestBoolFiltersGarbage400P17(t *testing.T) {
	t.Parallel()
	h, st, token, _, _ := setupBoolHandlerP17(t)
	defer st.Close()

	for _, param := range []string{"isHd", "is4K", "hasSubtitles", "isFavorite", "isPlayed"} {
		code, body := getItemsBoolRawP17(t, h, token, param+"=garbage")
		if code != http.StatusBadRequest {
			t.Fatalf("%s=garbage: expected 400, got %d: %s", param, code, body)
		}
		var problem struct {
			Status int                 `json:"status"`
			Errors map[string][]string `json:"errors"`
		}
		if err := json.Unmarshal([]byte(body), &problem); err != nil {
			t.Fatalf("%s=garbage: not ProblemDetails JSON: %v", param, err)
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

// TestBoolFiltersGarbage400CaseInsensitiveP17 verifies the error key uses the
// camelCase param name even when the client sends a different case.
func TestBoolFiltersGarbage400CaseInsensitiveP17(t *testing.T) {
	t.Parallel()
	h, st, token, _, _ := setupBoolHandlerP17(t)
	defer st.Close()

	code, body := getItemsBoolRawP17(t, h, token, "IsHD=garbage")
	if code != http.StatusBadRequest {
		t.Fatalf("IsHD=garbage: expected 400, got %d", code)
	}
	var problem struct {
		Errors map[string][]string `json:"errors"`
	}
	if err := json.Unmarshal([]byte(body), &problem); err != nil {
		t.Fatal(err)
	}
	if _, ok := problem.Errors["isHd"]; !ok {
		t.Fatalf("expected errors.isHd key, got %v", problem.Errors)
	}
}

// TestIsHDIs4KHandlerP17 verifies isHd/is4K tri-state filtering through HTTP.
func TestIsHDIs4KHandlerP17(t *testing.T) {
	t.Parallel()
	h, st, token, _, _ := setupBoolHandlerP17(t)
	defer st.Close()

	// isHd=true: HD Movie (1920) and UHD Movie (3840) and Sub Movie (1920) match.
	// SD Movie (800) does not.
	qr := getItemsBoolP17(t, h, token, "includeItemTypes=Movie&isHd=true")
	n := boolNamesP17(qr)
	if !n["HD Movie"] || !n["UHD Movie"] || !n["Sub Movie"] {
		t.Errorf("isHd=true: expected HD/UHD/Sub movies, got %v", n)
	}
	if n["SD Movie"] {
		t.Error("isHd=true: SD Movie (800px) must NOT match")
	}

	// isHd=false: only SD Movie (800 <= 1199).
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Movie&isHd=false")
	n = boolNamesP17(qr)
	if !n["SD Movie"] || len(n) != 1 {
		t.Errorf("isHd=false: expected only SD Movie, got %v", n)
	}

	// is4K=true: only UHD Movie (3840 >= 3800).
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Movie&is4K=true")
	n = boolNamesP17(qr)
	if !n["UHD Movie"] || len(n) != 1 {
		t.Errorf("is4K=true: expected only UHD Movie, got %v", n)
	}

	// is4K=false: HD Movie, SD Movie, Sub Movie (all <= 3799).
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Movie&is4K=false")
	n = boolNamesP17(qr)
	if n["UHD Movie"] {
		t.Error("is4K=false: UHD Movie must NOT match")
	}
	if !n["HD Movie"] || !n["SD Movie"] {
		t.Errorf("is4K=false: expected HD and SD movies, got %v", n)
	}

	// Series matches neither isHd polarity (no own video stream).
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Series&isHd=true")
	if qr.TotalRecordCount != 0 {
		t.Errorf("Series isHd=true: expected 0, got %d", qr.TotalRecordCount)
	}
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Series&isHd=false")
	if qr.TotalRecordCount != 0 {
		t.Errorf("Series isHd=false: expected 0, got %d", qr.TotalRecordCount)
	}

	// Absent: no filtering.
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Movie")
	if qr.TotalRecordCount != 4 {
		t.Errorf("no isHd/is4K: expected 4 movies, got %d", qr.TotalRecordCount)
	}
}

// TestHasSubtitlesHandlerP17 verifies hasSubtitles tri-state through HTTP.
func TestHasSubtitlesHandlerP17(t *testing.T) {
	t.Parallel()
	h, st, token, _, _ := setupBoolHandlerP17(t)
	defer st.Close()

	// hasSubtitles=true on Movies: only Sub Movie has a subtitle stream.
	qr := getItemsBoolP17(t, h, token, "includeItemTypes=Movie&hasSubtitles=true")
	n := boolNamesP17(qr)
	if !n["Sub Movie"] || len(n) != 1 {
		t.Errorf("hasSubtitles=true on Movie: expected only Sub Movie, got %v", n)
	}

	// hasSubtitles=false on Movies: HD, SD, UHD (no subtitle streams).
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Movie&hasSubtitles=false")
	n = boolNamesP17(qr)
	if n["Sub Movie"] {
		t.Error("hasSubtitles=false: Sub Movie must NOT match")
	}
	if !n["HD Movie"] || !n["SD Movie"] || !n["UHD Movie"] {
		t.Errorf("hasSubtitles=false: expected HD/SD/UHD, got %v", n)
	}

	// Series matches neither polarity (folder, not Video).
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Series&hasSubtitles=true")
	if qr.TotalRecordCount != 0 {
		t.Errorf("Series hasSubtitles=true: expected 0, got %d", qr.TotalRecordCount)
	}
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Series&hasSubtitles=false")
	if qr.TotalRecordCount != 0 {
		t.Errorf("Series hasSubtitles=false: expected 0, got %d", qr.TotalRecordCount)
	}

	// Episode has subtitles: true matches, false doesn't.
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Episode&hasSubtitles=true")
	n = boolNamesP17(qr)
	if !n["Bool Ep"] {
		t.Errorf("Episode hasSubtitles=true: expected Bool Ep, got %v", n)
	}
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Episode&hasSubtitles=false")
	if qr.TotalRecordCount != 0 {
		t.Errorf("Episode hasSubtitles=false: expected 0, got %d", qr.TotalRecordCount)
	}
}

// TestIsFavoriteIsPlayedHandlerP17 verifies isFavorite/isPlayed tri-state
// through HTTP, including per-user isolation and filters=IsUnplayed mapping.
func TestIsFavoriteIsPlayedHandlerP17(t *testing.T) {
	t.Parallel()
	h, st, adminToken, viewerToken, _ := setupBoolHandlerP17(t)
	defer st.Close()

	// Admin favorited HD Movie. isFavorite=true returns only HD Movie.
	qr := getItemsBoolP17(t, h, adminToken, "includeItemTypes=Movie&isFavorite=true")
	n := boolNamesP17(qr)
	if !n["HD Movie"] || len(n) != 1 {
		t.Errorf("admin isFavorite=true: expected only HD Movie, got %v", n)
	}

	// Admin isFavorite=false: everything except HD Movie.
	qr = getItemsBoolP17(t, h, adminToken, "includeItemTypes=Movie&isFavorite=false")
	n = boolNamesP17(qr)
	if n["HD Movie"] {
		t.Error("admin isFavorite=false: HD Movie must NOT match")
	}
	if !n["SD Movie"] {
		t.Error("admin isFavorite=false: SD Movie must match (no favorite row)")
	}

	// Viewer has no favorites. isFavorite=true returns nothing.
	qr = getItemsBoolP17(t, h, viewerToken, "includeItemTypes=Movie&isFavorite=true")
	if qr.TotalRecordCount != 0 {
		t.Errorf("viewer isFavorite=true: expected 0, got %d", qr.TotalRecordCount)
	}

	// Viewer isFavorite=false returns everything (no favorite=1 rows).
	qr = getItemsBoolP17(t, h, viewerToken, "includeItemTypes=Movie&isFavorite=false")
	if qr.TotalRecordCount != 4 {
		t.Errorf("viewer isFavorite=false: expected 4, got %d", qr.TotalRecordCount)
	}

	// Admin played the episode. Series-only isPlayed=true: the series has an
	// unplayed... wait, admin played the only episode, so the series has no
	// unplayed episode → isPlayed=true matches.
	qr = getItemsBoolP17(t, h, adminToken, "includeItemTypes=Series&isPlayed=true")
	n = boolNamesP17(qr)
	if !n["Bool Show"] {
		t.Errorf("admin Series isPlayed=true: expected Bool Show (all episodes played), got %v", n)
	}

	// Admin Series-only isPlayed=false: no series with unplayed episodes.
	qr = getItemsBoolP17(t, h, adminToken, "includeItemTypes=Series&isPlayed=false")
	if qr.TotalRecordCount != 0 {
		t.Errorf("admin Series isPlayed=false: expected 0 (all episodes played), got %d", qr.TotalRecordCount)
	}

	// Viewer hasn't played the episode. Series-only isPlayed=false matches.
	qr = getItemsBoolP17(t, h, viewerToken, "includeItemTypes=Series&isPlayed=false")
	n = boolNamesP17(qr)
	if !n["Bool Show"] {
		t.Errorf("viewer Series isPlayed=false: expected Bool Show (unplayed episode), got %v", n)
	}

	// Viewer Series-only isPlayed=true: no match (has unplayed episode).
	qr = getItemsBoolP17(t, h, viewerToken, "includeItemTypes=Series&isPlayed=true")
	if qr.TotalRecordCount != 0 {
		t.Errorf("viewer Series isPlayed=true: expected 0, got %d", qr.TotalRecordCount)
	}

	// filters=IsUnplayed maps to isPlayed=false (Series-only aggregate).
	qr = getItemsBoolP17(t, h, viewerToken, "includeItemTypes=Series&filters=IsUnplayed")
	n = boolNamesP17(qr)
	if !n["Bool Show"] {
		t.Errorf("viewer filters=IsUnplayed on Series: expected Bool Show, got %v", n)
	}

	// filters=IsUnplayed for admin (all played): no match.
	qr = getItemsBoolP17(t, h, adminToken, "includeItemTypes=Series&filters=IsUnplayed")
	if qr.TotalRecordCount != 0 {
		t.Errorf("admin filters=IsUnplayed on Series: expected 0, got %d", qr.TotalRecordCount)
	}

	// Mixed Movie,Series with isPlayed=true: admin played the episode but not
	// the series itself. Own-row semantics: no movie has played=1, series doesn't
	// use aggregate in mixed queries → 0 results.
	qr = getItemsBoolP17(t, h, adminToken, "includeItemTypes=Movie,Series&isPlayed=true")
	if qr.TotalRecordCount != 0 {
		t.Errorf("admin mixed isPlayed=true: expected 0 (no own played=1 rows), got %d", qr.TotalRecordCount)
	}
}

// TestBoolFiltersCaseInsensitiveP17 verifies parameter names are matched
// case-insensitively for all five boolean filters.
func TestBoolFiltersCaseInsensitiveP17(t *testing.T) {
	t.Parallel()
	h, st, token, _, _ := setupBoolHandlerP17(t)
	defer st.Close()

	// PascalCase variants must behave identically to camelCase.
	qr := getItemsBoolP17(t, h, token, "includeItemTypes=Movie&IsHD=true")
	if qr.TotalRecordCount != 3 {
		t.Errorf("IsHD=true: expected 3, got %d", qr.TotalRecordCount)
	}
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Movie&Is4K=true")
	if qr.TotalRecordCount != 1 {
		t.Errorf("Is4K=true: expected 1, got %d", qr.TotalRecordCount)
	}
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Movie&HasSubtitles=true")
	if qr.TotalRecordCount != 1 {
		t.Errorf("HasSubtitles=true: expected 1, got %d", qr.TotalRecordCount)
	}

	// Mixed-case boolean values.
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Movie&isHd=True")
	if qr.TotalRecordCount != 3 {
		t.Errorf("isHd=True: expected 3, got %d", qr.TotalRecordCount)
	}
	qr = getItemsBoolP17(t, h, token, "includeItemTypes=Movie&isHd=False")
	if qr.TotalRecordCount != 1 {
		t.Errorf("isHd=False: expected 1, got %d", qr.TotalRecordCount)
	}
}

// TestBoolFiltersPreserveACLP17 verifies that library ACL scoping still
// applies when boolean filters are active.
func TestBoolFiltersPreserveACLP17(t *testing.T) {
	t.Parallel()
	h, st, _, _, _ := setupBoolHandlerP17(t)
	defer st.Close()

	// Create a second library and a user restricted to only the first library.
	otherLibID := store.DeterministicID("library:Hidden")
	boolLibID := store.DeterministicID("library:BoolHTTP")
	_ = st.SyncLibraries([]store.Library{
		{ID: boolLibID, Name: "BoolHTTP", CollectionType: "mixed", Prefix: "BoolHTTP"},
		{ID: otherLibID, Name: "Hidden", CollectionType: "movies", Prefix: "Hidden"},
	})
	hiddenID := store.DeterministicID("movie:Hidden/Secret")
	_ = st.UpsertItem(&store.Item{ID: hiddenID, LibraryID: otherLibID, ParentID: otherLibID, Kind: "Movie", Name: "Secret HD"})
	_ = st.ReplaceMediaStreams(hiddenID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080},
	})

	// Create a user restricted to only BoolHTTP.
	restrictedUser, err := st.CreateUser("restricted", "pass789", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateUserPermissions(restrictedUser.ID, []string{boolLibID}, 0); err != nil {
		t.Fatal(err)
	}
	restrictedSession, _ := st.CreateSession(restrictedUser.ID, "TestClient", "TestDevice", "tid3", "1.0", false, "")

	// The restricted user's isHd=true must not leak the hidden library's movie.
	qr := getItemsBoolP17(t, h, restrictedSession.Token, "includeItemTypes=Movie&isHd=true")
	n := boolNamesP17(qr)
	if n["Secret HD"] {
		t.Error("isHd=true: hidden library movie must NOT leak through ACL")
	}
	if !n["HD Movie"] {
		t.Error("isHd=true: expected HD Movie from accessible library")
	}
}
