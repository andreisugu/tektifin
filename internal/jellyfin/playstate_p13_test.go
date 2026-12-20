package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

type p13Env struct {
	*authzEnv
	movieID    string
	viewerSess *store.Session
	adminSess  *store.Session
}

func newP13Env(t *testing.T) *p13Env {
	t.Helper()
	base := newAuthzEnv(t)
	if err := base.st.EnsurePlaystateRatingSchema(); err != nil {
		t.Fatalf("ensure rating schema: %v", err)
	}
	libID := store.DeterministicID("library:Movies")
	if err := base.st.SyncLibraries([]store.Library{{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	movieID := store.DeterministicID("movie:P13/Test")
	if err := base.st.UpsertItem(&store.Item{
		ID: movieID, LibraryID: libID, ParentID: libID, Kind: "Movie",
		Name: "P13 Test Movie", RuntimeTicks: 310 * 10_000_000,
		Segments: []store.MediaSegment{
			{Type: "Intro", StartTicks: 0, EndTicks: 90 * 10_000_000, Source: "mkv"},
			{Type: "Outro", StartTicks: 90 * 10_000_000, EndTicks: 100 * 10_000_000, Source: "mkv"},
		},
	}); err != nil {
		t.Fatalf("upsert movie: %v", err)
	}
	viewerSess, err := base.st.CreateSession(base.viewer.ID, "Test", "Test", "p13-viewer", "1.0", false, "")
	if err != nil {
		t.Fatalf("viewer session: %v", err)
	}
	adminSess, err := base.st.CreateSession(base.admin.ID, "Test", "Test", "p13-admin", "1.0", false, "")
	if err != nil {
		t.Fatalf("admin session: %v", err)
	}
	return &p13Env{authzEnv: base, movieID: movieID, viewerSess: viewerSess, adminSess: adminSess}
}

// p13Request builds an authenticated request and calls fn directly, bypassing
// the HTTP router (routes are wired by the integrator).
func (e *p13Env) p13Request(t *testing.T, method, target string, token string, body string, fn func(w http.ResponseWriter, r *http.Request)) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()

	// Look up the session and user from the token.
	sess, u, err := e.st.LookupSession(token)
	if err != nil {
		t.Fatalf("lookup session: %v", err)
	}
	cm := ParseMediaBrowserAuth(req)
	req = withAuth(req, u, sess, cm)
	fn(rec, req)
	return rec
}

func TestP13PlayingItemsStartProgressStop(t *testing.T) {
	t.Parallel()
	e := newP13Env(t)

	// Start playback via query parameters.
	rec := e.p13Request(t, http.MethodPost, "/PlayingItems/"+e.movieID+"?mediaSourceId="+e.movieID+"&audioStreamIndex=1&subtitleStreamIndex=2", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handlePlayingItemsStart(w, r, e.movieID)
		})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("start: status = %d, want 204 (body=%s)", rec.Code, rec.Body.String())
	}

	// Progress via query parameters.
	rec = e.p13Request(t, http.MethodPost, "/PlayingItems/"+e.movieID+"/Progress?positionTicks=200000000&isPaused=true", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handlePlayingItemsProgress(w, r, e.movieID)
		})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("progress: status = %d, want 204 (body=%s)", rec.Code, rec.Body.String())
	}

	// Verify progress was stored.
	it, err := e.st.GetItem(e.movieID, e.viewer.ID, false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	if it.UserData == nil {
		t.Fatalf("expected user data after progress")
	}
	if it.UserData.PositionTicks != 200000000 {
		t.Fatalf("position ticks = %d, want 200000000", it.UserData.PositionTicks)
	}

	// Stop playback.
	rec = e.p13Request(t, http.MethodDelete, "/PlayingItems/"+e.movieID+"?positionTicks=400000000", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handlePlayingItemsStopped(w, r, e.movieID)
		})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("stop: status = %d, want 204 (body=%s)", rec.Code, rec.Body.String())
	}

	// Verify final state.
	it, err = e.st.GetItem(e.movieID, e.viewer.ID, false)
	if err != nil {
		t.Fatalf("get item after stop: %v", err)
	}
	if it.UserData == nil {
		t.Fatalf("expected user data after stop")
	}
}

func TestP13PlayingItemsStartIncrementsPlayCount(t *testing.T) {
	t.Parallel()
	e := newP13Env(t)

	// Every official playback start increments PlayCount; start does not apply
	// the reported position to stored user data.
	for i := 0; i < 2; i++ {
		rec := e.p13Request(t, http.MethodPost, "/PlayingItems/"+e.movieID+"?positionTicks=1000000", e.viewerSess.Token, "",
			func(w http.ResponseWriter, r *http.Request) {
				e.h.handlePlayingItemsStart(w, r, e.movieID)
			})
		if rec.Code != http.StatusNoContent {
			t.Fatalf("start %d: status = %d, want 204", i, rec.Code)
		}
	}

	it, err := e.st.GetItem(e.movieID, e.viewer.ID, false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	if it.UserData == nil {
		t.Fatalf("expected user data")
	}
	if it.UserData.PlayCount != 2 || it.UserData.PositionTicks != 0 || it.UserData.LastPlayedAt <= 0 {
		t.Fatalf("user data after two starts = %+v, want count 2, zero position and last-played set", it.UserData)
	}
}

func TestP13RatingPostDelete(t *testing.T) {
	t.Parallel()
	e := newP13Env(t)

	// POST rating with likes=true.
	rec := e.p13Request(t, http.MethodPost, "/UserItems/"+e.movieID+"/Rating?likes=true", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handleUpdateRating(w, r, e.movieID)
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("rate: status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var dto UserItemDataDto
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if dto.Likes == nil || !*dto.Likes {
		t.Fatalf("expected Likes=true, got %v", dto.Likes)
	}
	if dto.ItemId != e.movieID {
		t.Fatalf("ItemId = %q, want %q", dto.ItemId, e.movieID)
	}

	// Verify persisted.
	likes, _, err := e.st.GetPlaystateRating(e.viewer.ID, e.movieID)
	if err != nil {
		t.Fatalf("get rating: %v", err)
	}
	if likes == nil || !*likes {
		t.Fatalf("expected stored likes=true, got %v", likes)
	}

	// DELETE clears the rating.
	rec = e.p13Request(t, http.MethodDelete, "/UserItems/"+e.movieID+"/Rating", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handleDeleteRating(w, r, e.movieID)
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("delete rating: status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var dtoDel UserItemDataDto
	if err := json.Unmarshal(rec.Body.Bytes(), &dtoDel); err != nil {
		t.Fatalf("decode delete response: %v", err)
	}
	if dtoDel.Likes != nil {
		t.Fatalf("expected Likes=nil after delete, got %v", *dtoDel.Likes)
	}

	// Verify cleared.
	likes, _, err = e.st.GetPlaystateRating(e.viewer.ID, e.movieID)
	if err != nil {
		t.Fatalf("get rating after delete: %v", err)
	}
	if likes != nil {
		t.Fatalf("expected stored likes=nil, got %v", *likes)
	}
}

func TestP13RatingACL(t *testing.T) {
	t.Parallel()
	e := newP13Env(t)

	// Viewer cannot rate for admin.
	rec := e.p13Request(t, http.MethodPost, "/UserItems/"+e.movieID+"/Rating?userId="+e.admin.ID+"&likes=true", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handleUpdateRating(w, r, e.movieID)
		})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer rating for admin: status = %d, want 403", rec.Code)
	}

	// Admin can rate for viewer.
	rec = e.p13Request(t, http.MethodPost, "/UserItems/"+e.movieID+"/Rating?userId="+e.viewer.ID+"&likes=true", e.adminSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handleUpdateRating(w, r, e.movieID)
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin rating for viewer: status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
}

func TestP13RatingPreservesOtherUserData(t *testing.T) {
	t.Parallel()
	e := newP13Env(t)

	// Set some progress first.
	rec := e.p13Request(t, http.MethodPost, "/PlayingItems/"+e.movieID+"/Progress?positionTicks=200000000", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handlePlayingItemsProgress(w, r, e.movieID)
		})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("progress: status = %d", rec.Code)
	}

	// Set a rating.
	rec = e.p13Request(t, http.MethodPost, "/UserItems/"+e.movieID+"/Rating?likes=true", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handleUpdateRating(w, r, e.movieID)
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("rate: status = %d", rec.Code)
	}

	// Clear the rating; progress must survive.
	rec = e.p13Request(t, http.MethodDelete, "/UserItems/"+e.movieID+"/Rating", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handleDeleteRating(w, r, e.movieID)
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("delete rating: status = %d", rec.Code)
	}

	it, err := e.st.GetItem(e.movieID, e.viewer.ID, false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	if it.UserData == nil {
		t.Fatalf("expected user data")
	}
	if it.UserData.PositionTicks != 200000000 {
		t.Fatalf("position ticks changed: %d, want 200000000", it.UserData.PositionTicks)
	}
}

func TestP13Intros(t *testing.T) {
	t.Parallel()
	e := newP13Env(t)

	rec := e.p13Request(t, http.MethodGet, "/Items/"+e.movieID+"/Intros", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handleItemIntros(w, r, e.movieID)
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("intros: status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	var result QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode intros: %v", err)
	}
	if result.TotalRecordCount != 1 {
		t.Fatalf("expected 1 intro, got %d (items=%+v)", result.TotalRecordCount, result.Items)
	}
	if len(result.Items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(result.Items))
	}
	intro := result.Items[0]
	if intro.ExtraType != "Intro" {
		t.Fatalf("ExtraType = %q, want Intro", intro.ExtraType)
	}
	if intro.Type != "Video" {
		t.Fatalf("Type = %q, want Video", intro.Type)
	}
	if intro.RunTimeTicks == nil || *intro.RunTimeTicks != 90*10_000_000 {
		t.Fatalf("RunTimeTicks = %v, want %d", intro.RunTimeTicks, 90*10_000_000)
	}
}

func TestP13IntrosEmpty(t *testing.T) {
	t.Parallel()
	e := newP13Env(t)

	// Create a movie without segments.
	libID := store.DeterministicID("library:Movies")
	noSegID := store.DeterministicID("movie:P13/NoSeg")
	if err := e.st.UpsertItem(&store.Item{
		ID: noSegID, LibraryID: libID, ParentID: libID, Kind: "Movie",
		Name: "No Segments Movie",
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	rec := e.p13Request(t, http.MethodGet, "/Items/"+noSegID+"/Intros", e.viewerSess.Token, "",
		func(w http.ResponseWriter, r *http.Request) {
			e.h.handleItemIntros(w, r, noSegID)
		})
	if rec.Code != http.StatusOK {
		t.Fatalf("intros empty: status = %d, want 200", rec.Code)
	}
	var result QueryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if result.TotalRecordCount != 0 {
		t.Fatalf("expected 0 intros, got %d", result.TotalRecordCount)
	}
	if len(result.Items) != 0 {
		t.Fatalf("expected empty items, got %d", len(result.Items))
	}
}

func TestP13RatingOfficialLikesSemantics(t *testing.T) {
	t.Parallel()
	e := newP13Env(t)
	rate := func(target string) *httptest.ResponseRecorder {
		return e.p13Request(t, http.MethodPost, "/UserItems/"+e.movieID+"/Rating"+target, e.viewerSess.Token, "",
			func(w http.ResponseWriter, r *http.Request) {
				e.h.handleUpdateRating(w, r, e.movieID)
			})
	}
	decode := func(rec *httptest.ResponseRecorder) UserItemDataDto {
		t.Helper()
		var dto UserItemDataDto
		if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
			t.Fatalf("decode rating response: %v", err)
		}
		return dto
	}

	rec := rate("?likes=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("likes=true status = %d body=%s", rec.Code, rec.Body.String())
	}
	dto := decode(rec)
	if dto.Likes == nil || !*dto.Likes || dto.Rating == nil || *dto.Rating != 10 {
		t.Fatalf("likes=true response = %+v, want Likes=true Rating=10", dto)
	}

	rec = rate("?likes=false")
	dto = decode(rec)
	if dto.Likes == nil || *dto.Likes || dto.Rating == nil || *dto.Rating != 1 {
		t.Fatalf("likes=false response = %+v, want Likes=false Rating=1", dto)
	}

	rec = rate("?likes=notabool")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid likes status = %d, want 400", rec.Code)
	}
	likes, rating, err := e.st.GetPlaystateRating(e.viewer.ID, e.movieID)
	if err != nil {
		t.Fatalf("get rating after invalid request: %v", err)
	}
	if likes == nil || *likes || rating == nil || *rating != 1 {
		t.Fatalf("invalid likes changed stored rating: likes=%v rating=%v", likes, rating)
	}

	rec = rate("")
	dto = decode(rec)
	if dto.Likes != nil || dto.Rating != nil {
		t.Fatalf("missing likes response = %+v, want both cleared", dto)
	}
	likes, rating, err = e.st.GetPlaystateRating(e.viewer.ID, e.movieID)
	if err != nil {
		t.Fatalf("get cleared rating: %v", err)
	}
	if likes != nil || rating != nil {
		t.Fatalf("missing likes stored likes=%v rating=%v, want both nil", likes, rating)
	}
}
