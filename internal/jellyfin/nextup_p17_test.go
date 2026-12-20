package jellyfin

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

type p17NextUpFixture struct {
	otherLibID     string
	firstEP2ID     string
	secondSeriesID string
	secondEP1ID    string
	secondEP2ID    string
}

func p17MarkNextUpPlayed(t *testing.T, e *batch1Env, userID, itemID string, lastPlayed int64) {
	t.Helper()
	position := int64(0)
	played := true
	last := lastPlayed
	if _, err := e.st.UpdateUserData(userID, itemID, &position, &played, nil, nil, &last); err != nil {
		t.Fatalf("mark %s played for %s: %v", itemID, userID, err)
	}
}

func p17SeedNextUp(t *testing.T, e *batch1Env) *p17NextUpFixture {
	t.Helper()
	fixture := &p17NextUpFixture{
		otherLibID:     store.DeterministicID("library:OtherShows"),
		firstEP2ID:     store.DeterministicID("episode:Shows/The Mentalist/Season 01/S01E02.mkv"),
		secondSeriesID: store.DeterministicID("series:OtherShows/Second Series"),
		secondEP1ID:    store.DeterministicID("episode:OtherShows/Second Series/Season 01/S01E01.mkv"),
		secondEP2ID:    store.DeterministicID("episode:OtherShows/Second Series/Season 01/S01E02.mkv"),
	}
	if err := e.st.SyncLibraries([]store.Library{
		{ID: e.showsLibID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{ID: e.movieLibID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: fixture.otherLibID, Name: "OtherShows", CollectionType: "tvshows", Prefix: "OtherShows"},
	}); err != nil {
		t.Fatalf("add OtherShows library: %v", err)
	}
	secondSeasonID := store.DeterministicID("season:OtherShows/Second Series:S1")
	mustUpsert(t, e.st, &store.Item{
		ID: fixture.firstEP2ID, LibraryID: e.showsLibID, ParentID: e.seaID, SeriesID: e.serID, SeasonID: e.seaID,
		Kind: "Episode", Name: "First E2", SortName: "first e2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 2400 * 10_000_000,
	})
	mustUpsert(t, e.st, &store.Item{
		ID: fixture.secondSeriesID, LibraryID: fixture.otherLibID, ParentID: fixture.otherLibID,
		Kind: "Series", Name: "Second Series", SortName: "second series",
	})
	mustUpsert(t, e.st, &store.Item{
		ID: secondSeasonID, LibraryID: fixture.otherLibID, ParentID: fixture.secondSeriesID, SeriesID: fixture.secondSeriesID,
		Kind: "Season", Name: "Season 1", SeasonNum: 1,
	})
	mustUpsert(t, e.st, &store.Item{
		ID: fixture.secondEP1ID, LibraryID: fixture.otherLibID, ParentID: secondSeasonID, SeriesID: fixture.secondSeriesID, SeasonID: secondSeasonID,
		Kind: "Episode", Name: "Second E1", SortName: "second e1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 10_000_000,
	})
	mustUpsert(t, e.st, &store.Item{
		ID: fixture.secondEP2ID, LibraryID: fixture.otherLibID, ParentID: secondSeasonID, SeriesID: fixture.secondSeriesID, SeasonID: secondSeasonID,
		Kind: "Episode", Name: "Second E2", SortName: "second e2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 2400 * 10_000_000,
	})
	p17MarkNextUpPlayed(t, e, e.admin.ID, e.epID, 200)
	p17MarkNextUpPlayed(t, e, e.admin.ID, fixture.secondEP1ID, 100)
	return fixture
}

func TestP17NextUpPagingCountsAndValidation(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SeedNextUp(t, e)
	tests := []struct {
		name      string
		query     string
		wantTotal int
		wantStart int
		wantNames []string
	}{
		{name: "default", wantTotal: 2, wantNames: []string{"First E2", "Second E2"}},
		{name: "first page", query: "?limit=1&startIndex=0", wantTotal: 2, wantNames: []string{"First E2"}},
		{name: "second page", query: "?limit=1&startIndex=1", wantTotal: 2, wantStart: 1, wantNames: []string{"Second E2"}},
		{name: "deep empty page keeps total", query: "?limit=1&startIndex=999", wantTotal: 2, wantStart: 999, wantNames: []string{}},
		{name: "zero limit keeps total", query: "?limit=0", wantTotal: 2, wantNames: []string{}},
		{name: "negative limit keeps total", query: "?limit=-1", wantTotal: 2, wantNames: []string{}},
		{name: "negative start uses zero offset and echoes", query: "?startIndex=-1", wantTotal: 2, wantStart: -1, wantNames: []string{"First E2", "Second E2"}},
		{name: "disabled count first page", query: "?limit=1&startIndex=0&enableTotalRecordCount=false", wantTotal: 0, wantNames: []string{"First E2"}},
		{name: "disabled count second page", query: "?limit=1&startIndex=1&enableTotalRecordCount=false", wantTotal: 0, wantStart: 1, wantNames: []string{"Second E2"}},
		{name: "positive limit above legacy window", query: "?limit=1000", wantTotal: 2, wantNames: []string{"First E2", "Second E2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wire := p17ClientQuery(t, e, "/Shows/NextUp"+tt.query, e.adminTok)
			if wire.TotalRecordCount != tt.wantTotal || wire.StartIndex != tt.wantStart {
				t.Fatalf("total/start = %d/%d, want %d/%d", wire.TotalRecordCount, wire.StartIndex, tt.wantTotal, tt.wantStart)
			}
			if got := p17ClientNames(wire); strings.Join(got, ",") != strings.Join(tt.wantNames, ",") {
				t.Fatalf("items = %v, want %v", got, tt.wantNames)
			}
		})
	}

	for _, query := range []string{
		"?limit=abc",
		"?limit=999999999999",
		"?startIndex=abc",
		"?enableTotalRecordCount=garbage",
		"?enableUserData=garbage",
		"?enableImages=garbage",
	} {
		t.Run("invalid"+query, func(t *testing.T) {
			rec := e.do(http.MethodGet, "/Shows/NextUp"+query, e.adminTok, nil)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("GET NextUp%s = %d body=%s, want 400", query, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestP17NextUpOmitsUserDataAndImages(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SeedNextUp(t, e)
	wire := p17ClientQuery(t, e, "/Shows/NextUp?enableUserData=false&enableImages=false", e.adminTok)
	if len(wire.Items) != 2 {
		t.Fatalf("omission response has %d items, want 2", len(wire.Items))
	}
	for _, item := range wire.Items {
		p17AssertClientOmission(t, item)
	}
}

func TestP17NextUpTargetACL(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	fixture := p17SeedNextUp(t, e)
	p17MarkNextUpPlayed(t, e, e.viewer.ID, e.epID, 400)
	p17MarkNextUpPlayed(t, e, e.viewer.ID, fixture.secondEP1ID, 300)
	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.showsLibID}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	favorite := true
	if _, err := e.st.UpdateUserData(e.viewer.ID, fixture.firstEP2ID, nil, nil, &favorite, nil, nil); err != nil {
		t.Fatalf("seed viewer favorite: %v", err)
	}

	for _, path := range []string{
		"/Shows/NextUp?userId=" + e.viewer.ID,
		"/Shows/" + e.serID + "/NextUp?userId=" + e.viewer.ID,
	} {
		wire := p17ClientQuery(t, e, path, e.adminTok)
		if wire.TotalRecordCount != 1 || strings.Join(p17ClientNames(wire), ",") != "First E2" {
			t.Fatalf("admin target %s = total %d items %v, want only First E2", path, wire.TotalRecordCount, p17ClientNames(wire))
		}
		userData, ok := wire.Items[0]["UserData"].(map[string]any)
		if !ok || userData["IsFavorite"] != true {
			t.Fatalf("admin target %s UserData = %#v, want viewer favorite", path, wire.Items[0]["UserData"])
		}
	}

	wire := p17ClientQuery(t, e, "/Shows/NextUp?userId="+e.viewer.ID, e.viewerTok)
	if wire.TotalRecordCount != 1 || strings.Join(p17ClientNames(wire), ",") != "First E2" {
		t.Fatalf("viewer self target = total %d items %v, want only First E2", wire.TotalRecordCount, p17ClientNames(wire))
	}
	rec := e.do(http.MethodGet, "/Shows/NextUp?userId="+e.admin.ID, e.viewerTok, nil)
	assertProductionError(t, rec, http.StatusForbidden)
	rec = e.do(http.MethodGet, "/Shows/"+fixture.secondSeriesID+"/NextUp?userId="+e.viewer.ID, e.adminTok, nil)
	assertProductionError(t, rec, http.StatusForbidden)
	rec = e.do(http.MethodGet, "/Users/"+e.viewer.ID+"/Shows/NextUp", e.adminTok, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /Users/{id}/Shows/NextUp = %d, want 404", rec.Code)
	}
}

func TestP17NextUpDeepPageAboveLegacyWindow(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	const seriesCount = 105
	for i := 0; i < seriesCount; i++ {
		suffix := fmt.Sprintf("%03d", i)
		seriesID := store.DeterministicID("series:Deep/" + suffix)
		seasonID := store.DeterministicID("season:Deep/" + suffix + ":S1")
		episode1ID := store.DeterministicID("episode:Deep/" + suffix + "/S01E01.mkv")
		episode2ID := store.DeterministicID("episode:Deep/" + suffix + "/S01E02.mkv")
		mustUpsert(t, e.st, &store.Item{ID: seriesID, LibraryID: e.showsLibID, ParentID: e.showsLibID, Kind: "Series", Name: "Deep " + suffix})
		mustUpsert(t, e.st, &store.Item{ID: seasonID, LibraryID: e.showsLibID, ParentID: seriesID, SeriesID: seriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1})
		mustUpsert(t, e.st, &store.Item{ID: episode1ID, LibraryID: e.showsLibID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1})
		mustUpsert(t, e.st, &store.Item{ID: episode2ID, LibraryID: e.showsLibID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2})
		p17MarkNextUpPlayed(t, e, e.admin.ID, episode1ID, int64(i+1))
	}

	for _, tt := range []struct {
		query     string
		wantTotal int
		wantStart int
		wantItems int
	}{
		{query: "?limit=100&startIndex=100", wantTotal: seriesCount, wantStart: 100, wantItems: 5},
		{query: "?limit=1&startIndex=104", wantTotal: seriesCount, wantStart: 104, wantItems: 1},
		{query: "?limit=1000", wantTotal: seriesCount, wantItems: seriesCount},
	} {
		t.Run(tt.query, func(t *testing.T) {
			wire := p17ClientQuery(t, e, "/Shows/NextUp"+tt.query, e.adminTok)
			if wire.TotalRecordCount != tt.wantTotal || wire.StartIndex != tt.wantStart || len(wire.Items) != tt.wantItems {
				t.Fatalf("NextUp%s = total %d start %d items %d, want %d/%d/%d", tt.query, wire.TotalRecordCount, wire.StartIndex, len(wire.Items), tt.wantTotal, tt.wantStart, tt.wantItems)
			}
		})
	}
}
