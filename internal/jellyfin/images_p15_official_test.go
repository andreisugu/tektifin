package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func p15OfficialUpload(env *p15Env, kind, index string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleSetItemImageByIndex(rec, req, env.itemID, kind, index)
	return rec
}

func p15OfficialGet(env *p15Env, kind, index string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleGetItemImageByIndex(rec, req, env.itemID, kind, index)
	return rec
}

func TestP15OfficialPrimaryUsesSingleImageSlot(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	first := p15JPEG()
	if rec := p15OfficialUpload(env, "Primary", "1", first); rec.Code != http.StatusNoContent {
		t.Fatalf("Primary/1 upload = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := env.st.GetIndexedImage(env.itemID, "Primary", 0); err != nil {
		t.Fatalf("Primary/1 upload did not replace index 0: %v", err)
	}
	if _, err := env.st.GetIndexedImage(env.itemID, "Primary", 1); err == nil {
		t.Fatal("Primary/1 upload created a second official single-image slot")
	}
	if rec := p15OfficialGet(env, "Primary", "0"); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), first) {
		t.Fatalf("Primary/0 = %d bytes-match=%v", rec.Code, bytes.Equal(rec.Body.Bytes(), first))
	}

	second := p15PNG()
	if rec := p15OfficialUpload(env, "Primary", "2", second); rec.Code != http.StatusNoContent {
		t.Fatalf("Primary/2 upload = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := p15OfficialGet(env, "Primary", "0"); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), second) {
		t.Fatalf("Primary/0 after Primary/2 = %d bytes-match=%v", rec.Code, bytes.Equal(rec.Body.Bytes(), second))
	}

	req := httptest.NewRequest(http.MethodDelete, "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("Primary/1 delete = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := p15OfficialGet(env, "Primary", "0"); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), second) {
		t.Fatalf("Primary/0 after nonzero delete = %d bytes-match=%v", rec.Code, bytes.Equal(rec.Body.Bytes(), second))
	}
}

func TestP15OfficialMissingItemImageProblem(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	rec := p15OfficialGet(env, "Primary", "5")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing image status = %d, want 404", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("missing image content-type = %q", got)
	}
	var message string
	if err := json.Unmarshal(rec.Body.Bytes(), &message); err != nil {
		t.Fatalf("missing image body is not a JSON string: %v body=%q", err, rec.Body.String())
	}
	if message != "M does not have an image of type Primary" {
		t.Fatalf("missing image message = %q", message)
	}
}

func TestP15OfficialPrimaryReorderRejected(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	req := httptest.NewRequest(http.MethodPost, "/?newIndex=2", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Primary", "1")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Primary reorder status = %d body=%q, want 400", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "text/plain" {
		t.Fatalf("Primary reorder content-type = %q, want text/plain", got)
	}
	if rec.Body.String() != wireProductionErrorBody {
		t.Fatalf("Primary reorder body = %q", rec.Body.String())
	}
}

func TestP15OfficialBackdropReorderAndDeleteShift(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	first := p15JPEG()
	second := p15PNG()
	third := append(append([]byte(nil), p15JPEG()...), 0x42)
	for index, body := range [][]byte{first, second, third} {
		if rec := p15OfficialUpload(env, "Backdrop", string(rune('0'+index)), body); rec.Code != http.StatusNoContent {
			t.Fatalf("Backdrop/%d upload = %d body=%s", index, rec.Code, rec.Body.String())
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/?newIndex=2", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleUpdateItemImageIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("Backdrop reorder = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := p15OfficialGet(env, "Backdrop", "1"); !bytes.Equal(rec.Body.Bytes(), third) {
		t.Fatalf("Backdrop/1 after reorder did not contain former index 2")
	}
	if rec := p15OfficialGet(env, "Backdrop", "2"); !bytes.Equal(rec.Body.Bytes(), second) {
		t.Fatalf("Backdrop/2 after reorder did not contain former index 1")
	}

	req = httptest.NewRequest(http.MethodDelete, "/", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleDeleteItemImageByIndex(rec, req, env.itemID, "Backdrop", "1")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("Backdrop/1 delete = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := p15OfficialGet(env, "Backdrop", "1"); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), second) {
		t.Fatalf("Backdrop/1 after delete = %d, want shifted former index 2", rec.Code)
	}
	if rec := p15OfficialGet(env, "Backdrop", "2"); rec.Code != http.StatusNotFound {
		t.Fatalf("Backdrop/2 after delete = %d, want 404", rec.Code)
	}
}

func TestP15OfficialUserImageMissingProblem(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	req := httptest.NewRequest(http.MethodGet, "/UserImage", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleGetUserImageOfficial(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET missing UserImage = %d, want 404", rec.Code)
	}
	var problem struct {
		Type    string `json:"type"`
		Title   string `json:"title"`
		Status  int    `json:"status"`
		TraceID string `json:"traceId"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("UserImage 404 is not ProblemDetails: %v body=%q", err, rec.Body.String())
	}
	if problem.Title != "Not Found" || problem.Status != http.StatusNotFound || problem.TraceID == "" {
		t.Fatalf("UserImage problem = %+v", problem)
	}
}

func TestP15OfficialUserImagePNGContentType(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)
	body := p15PNG()
	req := httptest.NewRequest(http.MethodPost, "/UserImage", bytes.NewReader(body))
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handlePostUserImageOfficial(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST PNG UserImage = %d body=%s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/UserImage", nil)
	req = withAuth(req, env.viewer, nil, ClientMeta{})
	rec = httptest.NewRecorder()
	env.h.handleGetUserImageOfficial(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET PNG UserImage = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("PNG UserImage content-type = %q, want image/png", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatal("PNG UserImage bytes changed")
	}
}
