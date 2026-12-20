package jellyfin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestP17UserDataRatingCouplingAndNullNoOp(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	path := "/UserItems/" + e.movieID + "/UserData"
	tests := []struct {
		name       string
		body       string
		wantRating float64
		wantLikes  bool
	}{
		{name: "likes true sets rating 10", body: `{"Likes":true}`, wantRating: 10, wantLikes: true},
		{name: "null rating fields are no-op", body: `{"Likes":null,"Rating":null}`, wantRating: 10, wantLikes: true},
		{name: "below threshold", body: `{"Rating":6.4}`, wantRating: 6.4, wantLikes: false},
		{name: "at threshold", body: `{"Rating":6.5}`, wantRating: 6.5, wantLikes: true},
		{name: "rating wins over likes", body: `{"Likes":false,"Rating":10}`, wantRating: 10, wantLikes: true},
		{name: "zero rating wins over likes", body: `{"Likes":true,"Rating":0}`, wantRating: 0, wantLikes: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := e.do(http.MethodPost, path, e.adminTok, []byte(tt.body))
			if rec.Code != http.StatusOK {
				t.Fatalf("POST %s = %d body=%s, want 200", tt.body, rec.Code, rec.Body.String())
			}
			var dto UserItemDataDto
			if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if dto.Rating == nil || *dto.Rating != tt.wantRating {
				t.Fatalf("Rating = %v, want %v", dto.Rating, tt.wantRating)
			}
			if dto.Likes == nil || *dto.Likes != tt.wantLikes {
				t.Fatalf("Likes = %v, want %v", dto.Likes, tt.wantLikes)
			}
		})
	}
}

func TestP17UserDataRejectsInvalidRatingWithoutMutation(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	likes := true
	rating := 7.5
	if err := e.st.SetPlaystateRating(e.admin.ID, e.movieID, &likes, &rating); err != nil {
		t.Fatalf("seed rating: %v", err)
	}
	path := "/UserItems/" + e.movieID + "/UserData"
	for _, body := range []string{`{"Rating":-0.1}`, `{"Rating":10.1}`} {
		rec := e.do(http.MethodPost, path, e.adminTok, []byte(body))
		assertProductionError(t, rec, http.StatusBadRequest)
	}
	var dto UserItemDataDto
	e.getJSON(path, e.adminTok, &dto)
	if dto.Rating == nil || *dto.Rating != rating || dto.Likes == nil || !*dto.Likes {
		t.Fatalf("invalid rating mutated state: %+v", dto)
	}
}

func TestP17UserDataStrictBodyAndPathIdentity(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	path := "/UserItems/" + e.movieID + "/UserData"
	played := false
	if _, err := e.st.UpdateUserData(e.admin.ID, e.movieID, nil, &played, nil, nil, nil); err != nil {
		t.Fatalf("seed played state: %v", err)
	}
	for _, body := range []string{"", `{"Played":`, `null`, `{"Played":true} trailing`, `{"Played":"true"}`} {
		rec := e.do(http.MethodPost, path, e.adminTok, []byte(body))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("POST %q = %d body=%s, want 400", body, rec.Code, rec.Body.String())
		}
		var dto UserItemDataDto
		e.getJSON(path, e.adminTok, &dto)
		if dto.Played {
			t.Fatalf("POST %q mutated played state", body)
		}
	}

	rec := e.do(http.MethodPost, path, e.adminTok, []byte(`{}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("empty object = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	rec = e.do(http.MethodPost, path, e.adminTok, []byte(`{"ItemId":"`+e.epID+`","Key":"`+e.epID+`","IsFavorite":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("path identity update = %d body=%s", rec.Code, rec.Body.String())
	}
	var dto UserItemDataDto
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatalf("decode path identity response: %v", err)
	}
	if dto.ItemId != e.movieID || dto.Key != e.movieID || !dto.IsFavorite {
		t.Fatalf("body identity overrode path or favorite missing: %+v", dto)
	}
	episode, err := e.st.GetItem(e.epID, e.admin.ID, false)
	if err != nil {
		t.Fatalf("get episode: %v", err)
	}
	if episode.UserData != nil && episode.UserData.IsFavorite {
		t.Fatalf("body ItemId updated the wrong item")
	}
}

func TestP17UserDataTargetUserACLAndExistence(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	moviePath := "/UserItems/" + e.movieID + "/UserData"
	rec := e.do(http.MethodPost, moviePath+"?userId="+e.viewer.ID, e.adminTok, []byte(`{"IsFavorite":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin query target = %d body=%s, want 200", rec.Code, rec.Body.String())
	}
	viewerMovie, err := e.st.GetItem(e.movieID, e.viewer.ID, false)
	if err != nil {
		t.Fatalf("get viewer movie: %v", err)
	}
	if viewerMovie.UserData == nil || !viewerMovie.UserData.IsFavorite {
		t.Fatalf("admin query target did not update viewer: %+v", viewerMovie.UserData)
	}
	adminMovie, err := e.st.GetItem(e.movieID, e.admin.ID, false)
	if err != nil {
		t.Fatalf("get admin movie: %v", err)
	}
	if adminMovie.UserData != nil && adminMovie.UserData.IsFavorite {
		t.Fatalf("admin query target updated caller instead of target")
	}

	episodePath := "/Users/" + e.viewer.ID + "/Items/" + e.epID + "/UserData"
	rec = e.do(http.MethodPost, episodePath, e.adminTok, []byte(`{"Played":true}`))
	assertProductionError(t, rec, http.StatusForbidden)

	rec = e.do(http.MethodPost, moviePath+"?userId="+e.admin.ID, e.viewerTok, []byte(`{"IsFavorite":true}`))
	assertProductionError(t, rec, http.StatusForbidden)

	unknownID := strings.Repeat("a", 32)
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{method: http.MethodGet, path: moviePath + "?userId=" + unknownID},
		{method: http.MethodPost, path: moviePath + "?userId=" + unknownID, body: `{}`},
		{method: http.MethodGet, path: "/Users/" + unknownID + "/Items/" + e.movieID + "/UserData"},
		{method: http.MethodPost, path: "/Users/" + unknownID + "/Items/" + e.movieID + "/UserData", body: `{}`},
	} {
		rec = e.do(tc.method, tc.path, e.adminTok, []byte(tc.body))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d body=%s, want 404", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		var problem struct {
			Title string `json:"title"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || problem.Title != "Not Found" {
			t.Fatalf("%s %s problem = %+v err=%v body=%s", tc.method, tc.path, problem, err, rec.Body.String())
		}
	}
}

func TestP17UserDataDTODerivesLikesFromRating(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	likes := false
	rating := 10.0
	if err := e.st.SetPlaystateRating(e.admin.ID, e.movieID, &likes, &rating); err != nil {
		t.Fatalf("seed inconsistent legacy rating: %v", err)
	}
	var dto UserItemDataDto
	e.getJSON("/UserItems/"+e.movieID+"/UserData", e.adminTok, &dto)
	if dto.Rating == nil || *dto.Rating != 10 || dto.Likes == nil || !*dto.Likes {
		t.Fatalf("Likes was not derived from Rating: %+v", dto)
	}
}
