package jellyfin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func assertP17NotFoundProblem(t *testing.T, code int, body []byte) {
	t.Helper()
	if code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s, want 404 ProblemDetails", code, body)
	}
	var problem struct {
		Type    string `json:"type"`
		Title   string `json:"title"`
		Status  int    `json:"status"`
		TraceID string `json:"traceId"`
	}
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatalf("404 is not ProblemDetails: %v body=%q", err, body)
	}
	if problem.Type != "https://tools.ietf.org/html/rfc9110#section-15.5.5" || problem.Title != "Not Found" || problem.Status != http.StatusNotFound || problem.TraceID == "" {
		t.Fatalf("problem = %+v", problem)
	}
}

func TestP17PlaybackInfoBodyValidationAndUserTarget(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	path := "/Items/" + e.movieID + "/PlaybackInfo"
	for _, body := range []string{"", `null`, `{}`} {
		rec := e.do(http.MethodPost, path, e.adminTok, []byte(body))
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %q = %d body=%s, want 200", body, rec.Code, rec.Body.String())
		}
		var info PlaybackInfoResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || len(info.MediaSources) != 2 {
			t.Fatalf("POST %q response = %+v err=%v", body, info, err)
		}
	}
	for _, body := range []string{`{"MediaSourceId":`, `{}garbage`, `{"AudioStreamIndex":"abc"}`, `{"EnableDirectPlay":"yes"}`, `{"DeviceProfile":[]}`} {
		rec := e.do(http.MethodPost, path, e.adminTok, []byte(body))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %q = %d body=%s, want 400", body, rec.Code, rec.Body.String())
		}
	}

	// Without a query target, body UserId is honored and cross-user ACL applies.
	rec := e.do(http.MethodPost, path, e.viewerTok, []byte(`{"UserId":"`+e.admin.ID+`"}`))
	assertProductionError(t, rec, http.StatusForbidden)
	rec = e.do(http.MethodPost, path, e.adminTok, []byte(`{"UserId":"`+e.viewer.ID+`"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin body target = %d body=%s, want 200", rec.Code, rec.Body.String())
	}

	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	episodePath := "/Items/" + e.epID + "/PlaybackInfo"
	rec = e.do(http.MethodPost, episodePath, e.viewerTok, nil)
	assertP17NotFoundProblem(t, rec.Code, rec.Body.Bytes())
	rec = e.do(http.MethodPost, episodePath, e.adminTok, []byte(`{"UserId":"`+e.viewer.ID+`"}`))
	assertP17NotFoundProblem(t, rec.Code, rec.Body.Bytes())
	// A query target is authoritative and ignores even an unknown body UserId.
	rec = e.do(http.MethodPost, episodePath+"?userId="+e.admin.ID, e.adminTok, []byte(`{"UserId":"`+strings.Repeat("a", 32)+`"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("query target with unknown body UserId = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	rec = e.do(http.MethodPost, path+"?userId="+e.viewer.ID, e.adminTok, []byte(`{}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin query target = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	rec = e.do(http.MethodGet, "/Items/"+e.epID+"/PlaybackInfo?userId="+e.viewer.ID, e.adminTok, nil)
	assertP17NotFoundProblem(t, rec.Code, rec.Body.Bytes())
	rec = e.do(http.MethodGet, path+"?userId="+e.admin.ID, e.viewerTok, nil)
	assertProductionError(t, rec, http.StatusForbidden)
	rec = e.do(http.MethodPost, "/Items/"+strings.Repeat("f", 32)+"/PlaybackInfo", e.adminTok, nil)
	assertP17NotFoundProblem(t, rec.Code, rec.Body.Bytes())
}

func TestP17ItemUpdateRejectsInvalidBodyWithoutMutation(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	path := "/Items/" + e.movieID
	original, err := e.st.GetItem(e.movieID, "", false)
	if err != nil {
		t.Fatalf("get original: %v", err)
	}
	assertUnchanged := func() {
		t.Helper()
		current, err := e.st.GetItem(e.movieID, "", false)
		if err != nil {
			t.Fatalf("get current: %v", err)
		}
		if current.Name != original.Name || current.SortName != original.SortName || current.Overview != original.Overview ||
			current.Year != original.Year || current.Rating != original.Rating || current.Tagline != original.Tagline {
			t.Fatalf("invalid update mutated item: original=%+v current=%+v", original, current)
		}
	}

	for _, body := range []string{"", `{"Name":`, `null`, `{"Name":"Changed"} garbage`, `{"ProductionYear":"2025"}`} {
		rec := e.do(http.MethodPost, path, e.adminTok, []byte(body))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %q = %d body=%s, want 400", body, rec.Code, rec.Body.String())
		}
		assertUnchanged()
	}

	// Official 10.10.7 returns 400 for {} and then corrupts subsequent GETs.
	// Tektifin deliberately returns the same safe error without that corruption.
	rec := e.do(http.MethodPost, path, e.adminTok, []byte(`{}`))
	assertProductionError(t, rec, http.StatusBadRequest)
	assertUnchanged()

	rec = e.do(http.MethodPost, path, e.adminTok, []byte(`{"Name":"Updated","Taglines":["first","second"],"ProductionYear":2025}`))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid update = %d body=%s, want 204", rec.Code, rec.Body.String())
	}
	updated, err := e.st.GetItem(e.movieID, "", false)
	if err != nil {
		t.Fatalf("get updated: %v", err)
	}
	if updated.Name != "Updated" || updated.SortName != "updated" || updated.Tagline != "first" || updated.Year != 2025 {
		t.Fatalf("valid update = %+v", updated)
	}
}
