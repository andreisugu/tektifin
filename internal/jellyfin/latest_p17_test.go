package jellyfin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func p17ClientLatest(t *testing.T, e *batch1Env, path, token string) []map[string]any {
	t.Helper()
	rec := e.do(http.MethodGet, path, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d body=%s, want 200", path, rec.Code, rec.Body.String())
	}
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s decode: %v", path, err)
	}
	return out
}

func p17ClientLatestIDs(items []map[string]any) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		id, _ := item["Id"].(string)
		out = append(out, id)
	}
	return out
}

func TestP17LatestLimitStartAndValidation(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	defaultItems := p17ClientLatest(t, e, "/Items/Latest", e.adminTok)
	if len(defaultItems) < 2 {
		t.Fatalf("default Latest = %d items, want multiple", len(defaultItems))
	}
	defaultIDs := strings.Join(p17ClientLatestIDs(defaultItems), ",")
	for _, query := range []string{"?limit=-1", "?startIndex=-1", "?startIndex=999", "?limit=1&startIndex=0", "?limit=1&startIndex=1"} {
		items := p17ClientLatest(t, e, "/Items/Latest"+query, e.adminTok)
		if query == "?limit=1&startIndex=0" || query == "?limit=1&startIndex=1" {
			if len(items) != 1 || p17ClientLatestIDs(items)[0] != p17ClientLatestIDs(defaultItems)[0] {
				t.Fatalf("Latest%s = %v, want the same first item because startIndex is ignored", query, p17ClientLatestIDs(items))
			}
			continue
		}
		if got := strings.Join(p17ClientLatestIDs(items), ","); got != defaultIDs {
			t.Fatalf("Latest%s IDs = %s, want default %s", query, got, defaultIDs)
		}
	}
	if items := p17ClientLatest(t, e, "/Items/Latest?limit=0", e.adminTok); len(items) != 0 {
		t.Fatalf("limit=0 returned %d items, want empty", len(items))
	}
	for _, query := range []string{"?limit=abc", "?limit=999999999999", "?startIndex=abc", "?enableTotalRecordCount=garbage", "?enableUserData=garbage", "?enableImages=garbage", "?isPlayed=garbage"} {
		rec := e.do(http.MethodGet, "/Items/Latest"+query, e.adminTok, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET Latest%s = %d body=%s, want 400", query, rec.Code, rec.Body.String())
		}
	}
}

func TestP17LatestOmissionAndTargetACL(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	items := p17ClientLatest(t, e, "/Items/Latest?enableUserData=false&enableImages=false", e.adminTok)
	if len(items) == 0 {
		t.Fatal("omission response is empty")
	}
	for _, item := range items {
		p17AssertClientOmission(t, item)
	}

	adminLikes := true
	adminRating := 8.5
	viewerLikes := false
	viewerRating := 5.0
	if err := e.st.SetPlaystateRating(e.admin.ID, e.movieID, &adminLikes, &adminRating); err != nil {
		t.Fatalf("seed admin rating: %v", err)
	}
	if err := e.st.SetPlaystateRating(e.viewer.ID, e.movieID, &viewerLikes, &viewerRating); err != nil {
		t.Fatalf("seed viewer rating: %v", err)
	}
	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	paths := []string{
		"/Items/Latest?userId=" + e.viewer.ID,
		"/Users/" + e.viewer.ID + "/Items/Latest",
	}
	var targetIDs string
	for _, path := range paths {
		items = p17ClientLatest(t, e, path, e.adminTok)
		if len(items) == 0 {
			t.Fatalf("target Latest %s is empty", path)
		}
		ids := strings.Join(p17ClientLatestIDs(items), ",")
		if targetIDs == "" {
			targetIDs = ids
		} else if ids != targetIDs {
			t.Fatalf("path/query target mismatch: %s vs %s", ids, targetIDs)
		}
		foundMovie := false
		for _, item := range items {
			if item["Type"] == "Series" {
				t.Fatalf("target Latest leaked a Series outside viewer libraries: %+v", item)
			}
			if item["Id"] == e.movieID {
				foundMovie = true
				userData, ok := item["UserData"].(map[string]any)
				if !ok || userData["Rating"] != viewerRating {
					t.Fatalf("target Latest UserData = %#v, want viewer rating %v", item["UserData"], viewerRating)
				}
			}
		}
		if !foundMovie {
			t.Fatalf("target Latest %s omitted the allowed movie", path)
		}
	}
	rec := e.do(http.MethodGet, "/Items/Latest?userId="+e.admin.ID, e.viewerTok, nil)
	assertProductionError(t, rec, http.StatusForbidden)
}
