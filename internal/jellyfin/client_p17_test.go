package jellyfin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

type p17ClientQueryWire struct {
	Items            []map[string]any `json:"Items"`
	TotalRecordCount int              `json:"TotalRecordCount"`
	StartIndex       int              `json:"StartIndex"`
}

func p17ClientQuery(t *testing.T, e *batch1Env, path, token string) p17ClientQueryWire {
	t.Helper()
	rec := e.do(http.MethodGet, path, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d body=%s, want 200", path, rec.Code, rec.Body.String())
	}
	var out p17ClientQueryWire
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s decode: %v body=%s", path, err, rec.Body.String())
	}
	return out
}

func p17ClientNames(wire p17ClientQueryWire) []string {
	out := make([]string, 0, len(wire.Items))
	for _, item := range wire.Items {
		name, _ := item["Name"].(string)
		out = append(out, name)
	}
	return out
}

func p17SeedResume(t *testing.T, e *batch1Env, userID string) {
	t.Helper()
	position := int64(200_000_000)
	played := false
	for _, seed := range []struct {
		itemID string
		last   int64
	}{
		{itemID: e.movieID, last: 100},
		{itemID: e.epID, last: 200},
	} {
		last := seed.last
		if _, err := e.st.UpdateUserData(userID, seed.itemID, &position, &played, nil, nil, &last); err != nil {
			t.Fatalf("seed resume %s: %v", seed.itemID, err)
		}
	}
}

func p17SeedUpcoming(t *testing.T, e *batch1Env, count int) {
	t.Helper()
	episodes := make([]store.UpcomingEpisode, 0, count)
	for i := 0; i < count; i++ {
		episodes = append(episodes, store.UpcomingEpisode{
			SeasonNum:  1,
			EpisodeNum: i + 2,
			Name:       "Future " + string(rune('A'+i)),
			AirDate:    "2099-01-01",
		})
	}
	if err := e.st.ReplaceUpcomingForSeries(e.serID, "The Mentalist", episodes); err != nil {
		t.Fatalf("seed upcoming: %v", err)
	}
}

func p17AssertClientOmission(t *testing.T, item map[string]any) {
	t.Helper()
	for _, key := range []string{"UserData", "ImageTags", "BackdropImageTags"} {
		if _, present := item[key]; present {
			t.Fatalf("%s was not omitted: %+v", key, item)
		}
	}
	blur, ok := item["ImageBlurHashes"].(map[string]any)
	if !ok || len(blur) != 0 {
		t.Fatalf("ImageBlurHashes = %#v, want an empty object", item["ImageBlurHashes"])
	}
}

func TestP17ResumePagingAndCounts(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SeedResume(t, e, e.admin.ID)
	tests := []struct {
		name      string
		query     string
		wantTotal int
		wantStart int
		wantNames []string
	}{
		{name: "default", wantTotal: 2, wantNames: []string{"Pilot", "Dune"}},
		{name: "first page", query: "?limit=1&startIndex=0", wantTotal: 2, wantNames: []string{"Pilot"}},
		{name: "second page", query: "?limit=1&startIndex=1", wantTotal: 2, wantStart: 1, wantNames: []string{"Dune"}},
		{name: "deep empty page keeps total", query: "?limit=1&startIndex=999", wantTotal: 2, wantStart: 999, wantNames: []string{}},
		{name: "zero limit keeps total", query: "?limit=0", wantTotal: 2, wantNames: []string{}},
		{name: "negative limit keeps total", query: "?limit=-1", wantTotal: 2, wantNames: []string{}},
		{name: "negative start uses zero offset and echoes", query: "?startIndex=-1", wantTotal: 2, wantStart: -1, wantNames: []string{"Pilot", "Dune"}},
		{name: "disabled count first page", query: "?limit=1&startIndex=0&enableTotalRecordCount=false", wantTotal: 1, wantNames: []string{"Pilot"}},
		{name: "disabled count second page", query: "?limit=1&startIndex=1&enableTotalRecordCount=false", wantTotal: 1, wantStart: 1, wantNames: []string{"Dune"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wire := p17ClientQuery(t, e, "/UserItems/Resume"+tt.query, e.adminTok)
			if wire.TotalRecordCount != tt.wantTotal || wire.StartIndex != tt.wantStart {
				t.Fatalf("total/start = %d/%d, want %d/%d", wire.TotalRecordCount, wire.StartIndex, tt.wantTotal, tt.wantStart)
			}
			if got := p17ClientNames(wire); strings.Join(got, ",") != strings.Join(tt.wantNames, ",") {
				t.Fatalf("items = %v, want %v", got, tt.wantNames)
			}
		})
	}
}

func TestP17ResumeValidationOmissionAndTargetACL(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SeedResume(t, e, e.admin.ID)
	for _, query := range []string{
		"?limit=abc",
		"?limit=999999999999",
		"?startIndex=abc",
		"?enableTotalRecordCount=garbage",
		"?enableUserData=garbage",
		"?enableImages=garbage",
	} {
		rec := e.do(http.MethodGet, "/UserItems/Resume"+query, e.adminTok, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET Resume%s = %d body=%s, want 400", query, rec.Code, rec.Body.String())
		}
	}

	wire := p17ClientQuery(t, e, "/UserItems/Resume?limit=1&enableUserData=false&enableImages=false", e.adminTok)
	if len(wire.Items) != 1 {
		t.Fatalf("omission response items = %d, want 1", len(wire.Items))
	}
	p17AssertClientOmission(t, wire.Items[0])

	p17SeedResume(t, e, e.viewer.ID)
	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	for _, path := range []string{
		"/UserItems/Resume?userId=" + e.viewer.ID,
		"/Users/" + e.viewer.ID + "/Items/Resume",
	} {
		wire = p17ClientQuery(t, e, path, e.adminTok)
		if wire.TotalRecordCount != 1 || strings.Join(p17ClientNames(wire), ",") != "Dune" {
			t.Fatalf("admin target %s = total %d items %v, want only the movie", path, wire.TotalRecordCount, p17ClientNames(wire))
		}
	}
	rec := e.do(http.MethodGet, "/UserItems/Resume?userId="+e.admin.ID, e.viewerTok, nil)
	assertProductionError(t, rec, http.StatusForbidden)
}

func TestP17UpcomingPagingAndCounts(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SeedUpcoming(t, e, 2)
	tests := []struct {
		name      string
		query     string
		wantTotal int
		wantStart int
		wantNames []string
	}{
		{name: "default", wantTotal: 2, wantNames: []string{"Future A", "Future B"}},
		{name: "first page", query: "?limit=1&startIndex=0", wantTotal: 1, wantNames: []string{"Future A"}},
		{name: "second page", query: "?limit=1&startIndex=1", wantTotal: 1, wantStart: 1, wantNames: []string{"Future B"}},
		{name: "deep empty page", query: "?limit=1&startIndex=999", wantTotal: 0, wantStart: 999, wantNames: []string{}},
		{name: "zero limit", query: "?limit=0", wantTotal: 0, wantNames: []string{}},
		{name: "negative limit uses default", query: "?limit=-1", wantTotal: 2, wantNames: []string{"Future A", "Future B"}},
		{name: "negative start", query: "?startIndex=-1", wantTotal: 2, wantStart: -1, wantNames: []string{"Future A", "Future B"}},
		{name: "disabled count is page length", query: "?limit=1&startIndex=1&enableTotalRecordCount=false", wantTotal: 1, wantStart: 1, wantNames: []string{"Future B"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wire := p17ClientQuery(t, e, "/Shows/Upcoming"+tt.query, e.adminTok)
			if wire.TotalRecordCount != tt.wantTotal || wire.StartIndex != tt.wantStart {
				t.Fatalf("total/start = %d/%d, want %d/%d", wire.TotalRecordCount, wire.StartIndex, tt.wantTotal, tt.wantStart)
			}
			if got := p17ClientNames(wire); strings.Join(got, ",") != strings.Join(tt.wantNames, ",") {
				t.Fatalf("items = %v, want %v", got, tt.wantNames)
			}
		})
	}
}

func TestP17UpcomingValidationOmissionTargetAndLimitBound(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17SeedUpcoming(t, e, 2)
	for _, query := range []string{"?limit=abc", "?limit=999999999999", "?startIndex=abc", "?enableTotalRecordCount=garbage", "?enableUserData=garbage", "?enableImages=garbage"} {
		rec := e.do(http.MethodGet, "/Shows/Upcoming"+query, e.adminTok, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET Upcoming%s = %d body=%s, want 400", query, rec.Code, rec.Body.String())
		}
	}
	wire := p17ClientQuery(t, e, "/Shows/Upcoming?limit=1&enableUserData=false&enableImages=false", e.adminTok)
	if len(wire.Items) != 1 {
		t.Fatalf("omission response items = %d, want 1", len(wire.Items))
	}
	p17AssertClientOmission(t, wire.Items[0])

	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	wire = p17ClientQuery(t, e, "/Shows/Upcoming?userId="+e.viewer.ID, e.adminTok)
	if wire.TotalRecordCount != 0 || len(wire.Items) != 0 {
		t.Fatalf("admin target bypassed viewer library ACL: %+v", wire)
	}
	rec := e.do(http.MethodGet, "/Shows/Upcoming?userId="+e.admin.ID, e.viewerTok, nil)
	assertProductionError(t, rec, http.StatusForbidden)

	p17SeedUpcoming(t, e, 101)
	wire = p17ClientQuery(t, e, "/Shows/Upcoming?limit=1000", e.adminTok)
	if len(wire.Items) != 100 || wire.TotalRecordCount != 100 {
		t.Fatalf("local limit bound = items %d total %d, want 100/100", len(wire.Items), wire.TotalRecordCount)
	}
}

func TestP17ResumeLocalLimitBoundAndDeepPage(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	position := int64(200_000_000)
	played := false
	for i := 0; i < 101; i++ {
		id := store.DeterministicID(fmt.Sprintf("movie:p17-resume-bound/%03d", i))
		name := fmt.Sprintf("Bound %03d", i)
		if err := e.st.UpsertItem(&store.Item{ID: id, LibraryID: e.movieLibID, ParentID: e.movieLibID, Kind: "Movie", Name: name, SortName: name}); err != nil {
			t.Fatalf("upsert bound item %d: %v", i, err)
		}
		lastPlayed := int64(i + 1)
		if _, err := e.st.UpdateUserData(e.admin.ID, id, &position, &played, nil, nil, &lastPlayed); err != nil {
			t.Fatalf("seed bound item %d: %v", i, err)
		}
	}

	wire := p17ClientQuery(t, e, "/UserItems/Resume?limit=1000", e.adminTok)
	if len(wire.Items) != 100 || wire.TotalRecordCount != 101 {
		t.Fatalf("limited first page = items %d total %d, want 100/101", len(wire.Items), wire.TotalRecordCount)
	}
	wire = p17ClientQuery(t, e, "/UserItems/Resume?limit=100&startIndex=100", e.adminTok)
	if len(wire.Items) != 1 || wire.TotalRecordCount != 101 || wire.StartIndex != 100 || p17ClientNames(wire)[0] != "Bound 000" {
		t.Fatalf("deep page = total %d start %d items %v, want 101/100/[Bound 000]", wire.TotalRecordCount, wire.StartIndex, p17ClientNames(wire))
	}
}

func TestP17ClientStoreErrorsAreNotSwallowed(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/Items/Latest", "/UserItems/Resume", "/Shows/Upcoming"} {
		t.Run(path, func(t *testing.T) {
			e := newBatch1Env(t)
			sess, user, err := e.st.LookupSession(e.adminTok)
			if err != nil {
				t.Fatalf("lookup session: %v", err)
			}
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req = withAuth(req, user, sess, ParseMediaBrowserAuth(req))
			if err := e.st.Close(); err != nil {
				t.Fatalf("close store: %v", err)
			}
			rec := httptest.NewRecorder()
			switch path {
			case "/Items/Latest":
				e.h.handleLatest(rec, req)
			case "/UserItems/Resume":
				e.h.handleResume(rec, req)
			case "/Shows/Upcoming":
				e.h.handleUpcoming(rec, req)
			}
			assertProductionError(t, rec, http.StatusInternalServerError)
		})
	}
}
