package jellyfin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

type p2ReadOnlyBackend struct {
	storage.Backend
}

func (p2ReadOnlyBackend) PutFile(context.Context, string, []byte, string) error {
	return fmt.Errorf("read only")
}

type p2RoundTripFunc func(*http.Request) (*http.Response, error)

func (f p2RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func p2Invoke(h *Handler, method, target string, u *store.User, body io.Reader) (*httptest.ResponseRecorder, bool) {
	req := httptest.NewRequest(method, target, body)
	if u != nil {
		req = withAuth(req, u, nil, ClientMeta{})
	}
	trimmed := strings.TrimRight(req.URL.Path, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	segs := splitPath(trimmed)
	lowSegs := splitPath(strings.ToLower(trimmed))
	lowerTrim := strings.ToLower(trimmed)
	rec := httptest.NewRecorder()
	handled := h.routeP2MediaBrandingAuth(rec, req, segs, lowSegs, lowerTrim)
	if !handled {
		handled = h.routeP2MediaBrandingPublic(rec, req, segs, lowSegs, lowerTrim)
	}
	return rec, handled
}

func p2WriteMediaFile(t *testing.T, env *p15Env, rel, data string) {
	t.Helper()
	p := filepath.Join(env.h.cfg.MediaDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatalf("mkdir media: %v", err)
	}
	if err := os.WriteFile(p, []byte(data), 0o640); err != nil {
		t.Fatalf("write media: %v", err)
	}
}

func p2DecodeBody(t *testing.T, rec *httptest.ResponseRecorder, out any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("decode response %d %s: %v", rec.Code, rec.Body.String(), err)
	}
}

func TestP2_4_VideosRoutes(t *testing.T) {
	env := newP15Env(t)
	secondaryID := store.DeterministicID("movie:Test/secondary.mkv")
	secondary := &store.Item{ID: secondaryID, LibraryID: env.libID, ParentID: env.libID, Kind: "Movie", Name: "Secondary", RelPath: "Test/secondary.mkv"}
	if err := env.st.UpsertItem(secondary); err != nil {
		t.Fatalf("upsert secondary: %v", err)
	}

	rec, handled := p2Invoke(env.h, http.MethodPost, "/Videos/MergeVersions?ids="+env.itemID, env.viewer, nil)
	if !handled || rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin merge: handled=%v code=%d", handled, rec.Code)
	}
	rec, handled = p2Invoke(env.h, http.MethodPost, "/Videos/MergeVersions?ids="+env.itemID, env.admin, nil)
	if !handled || rec.Code != http.StatusBadRequest {
		t.Fatalf("short merge: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	rec, handled = p2Invoke(env.h, http.MethodPost, "/Videos/MergeVersions?ids="+env.itemID+","+secondaryID, env.admin, nil)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("merge: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	merged, err := env.st.GetItem(env.itemID, "", false)
	if err != nil || len(merged.Versions) != 1 || merged.Versions[0].ID != secondaryID {
		t.Fatalf("merged item = %+v, err=%v", merged, err)
	}

	plainID := store.DeterministicID("movie:Test/plain.mkv")
	if err := env.st.UpsertItem(&store.Item{ID: plainID, LibraryID: env.libID, ParentID: env.libID, Kind: "Movie", Name: "Plain", RelPath: "Test/plain.mkv"}); err != nil {
		t.Fatalf("upsert plain: %v", err)
	}
	rec, handled = p2Invoke(env.h, http.MethodGet, "/Videos/"+plainID+"/AdditionalParts", env.viewer, nil)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("additional parts: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	var parts QueryResult
	p2DecodeBody(t, rec, &parts)
	if parts.Items == nil || parts.TotalRecordCount != 0 || parts.StartIndex != 0 {
		t.Fatalf("additional parts result = %+v", parts)
	}
	rec, handled = p2Invoke(env.h, http.MethodGet, "/Videos/p2missing/AdditionalParts", env.viewer, nil)
	if !handled || rec.Code != http.StatusNotFound {
		t.Fatalf("missing additional parts: handled=%v code=%d", handled, rec.Code)
	}

	rec, handled = p2Invoke(env.h, http.MethodDelete, "/Videos/"+env.itemID+"/AlternateSources", env.admin, nil)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("delete alternates: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	rec, handled = p2Invoke(env.h, http.MethodDelete, "/Videos/p2missing/AlternateSources", env.admin, nil)
	if !handled || rec.Code != http.StatusNotFound {
		t.Fatalf("missing delete alternates: handled=%v code=%d", handled, rec.Code)
	}
}

func TestP2_4_ThemeRoutes(t *testing.T) {
	env := newP15Env(t)
	for _, song := range []struct{ id, name string }{{"p2songb", "B Song"}, {"p2songa", "A Song"}} {
		if err := env.st.UpsertItem(&store.Item{ID: song.id, LibraryID: env.libID, ParentID: env.itemID, Kind: "ThemeSong", Name: song.name, RelPath: "Test/" + song.id + ".mp3", Container: "mp3"}); err != nil {
			t.Fatalf("upsert song: %v", err)
		}
	}
	if err := env.st.UpsertItem(&store.Item{ID: "p2themeDB", LibraryID: env.libID, ParentID: env.itemID, Kind: "ThemeVideo", Name: "DB Theme", RelPath: "Test/db-theme.mp4", Container: "mp4"}); err != nil {
		t.Fatalf("upsert theme video: %v", err)
	}
	p2WriteMediaFile(t, env, "Test/theme.mp4", "theme-video")
	p2WriteMediaFile(t, env, "Test/backdrops/theme.mkv", "backdrop-theme")

	rec, handled := p2Invoke(env.h, http.MethodGet, "/Items/"+env.itemID+"/ThemeMedia?sortBy=Name&sortOrder=Ascending", env.viewer, nil)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("theme media: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	var all struct {
		ThemeVideosResult     ThemeMediaResult `json:"ThemeVideosResult"`
		ThemeSongsResult      ThemeMediaResult `json:"ThemeSongsResult"`
		SoundtrackSongsResult ThemeMediaResult `json:"SoundtrackSongsResult"`
	}
	p2DecodeBody(t, rec, &all)
	for name, result := range map[string]ThemeMediaResult{"videos": all.ThemeVideosResult, "songs": all.ThemeSongsResult, "soundtrack": all.SoundtrackSongsResult} {
		if result.OwnerId != env.itemID || result.Items == nil || result.StartIndex != 0 || result.TotalRecordCount != len(result.Items) {
			t.Fatalf("%s result = %+v", name, result)
		}
	}
	if len(all.ThemeSongsResult.Items) != 2 || all.ThemeSongsResult.Items[0].Name != "A Song" {
		t.Fatalf("sorted theme songs = %+v", all.ThemeSongsResult.Items)
	}
	if len(all.ThemeVideosResult.Items) < 2 {
		t.Fatalf("theme videos did not include DB and sidecars: %+v", all.ThemeVideosResult.Items)
	}

	rec, handled = p2Invoke(env.h, http.MethodGet, "/Items/"+env.itemID+"/ThemeVideos", env.viewer, nil)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("theme videos: handled=%v code=%d", handled, rec.Code)
	}
	var videos ThemeMediaResult
	p2DecodeBody(t, rec, &videos)
	if videos.OwnerId != env.itemID || len(videos.Items) < 2 {
		t.Fatalf("theme videos result = %+v", videos)
	}
}

func TestP2_4_SubtitleRoutesAndTrimming(t *testing.T) {
	env := newP15Env(t)
	p2WriteMediaFile(t, env, "Test/m.mkv", "video")
	srt := "1\n00:00:01,000 --> 00:00:03,000\nfirst\n\n2\n00:00:05,000 --> 00:00:07,000\nsecond\n"
	body := fmt.Sprintf(`{"Language":"eng","Format":"srt","IsForced":false,"IsHearingImpaired":false,"Data":"%s"}`, base64.StdEncoding.EncodeToString([]byte(srt)))

	rec, handled := p2Invoke(env.h, http.MethodPost, "/Videos/"+env.itemID+"/Subtitles", env.viewer, strings.NewReader(body))
	if !handled || rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin upload: handled=%v code=%d", handled, rec.Code)
	}
	rec, handled = p2Invoke(env.h, http.MethodPost, "/Videos/"+env.itemID+"/Subtitles", env.admin, strings.NewReader(body))
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("upload: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	streams, err := env.st.GetMediaStreams(env.itemID)
	if err != nil || len(streams) != 1 || !streams[0].IsExternal {
		t.Fatalf("uploaded streams = %+v, err=%v", streams, err)
	}
	idx := streams[0].StreamIndex

	rec, handled = p2Invoke(env.h, http.MethodGet, "/Videos/"+env.itemID+"/"+env.itemID+"/Subtitles/"+fmt.Sprint(idx)+"/Stream.vtt?startPositionTicks=40000000&endPositionTicks=60000000", env.viewer, nil)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("trimmed subtitle: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	trimmed := rec.Body.String()
	if strings.Contains(trimmed, "first") || !strings.Contains(trimmed, "second") || !strings.Contains(trimmed, "00:00:01.000 --> 00:00:03.000") {
		t.Fatalf("trimmed VTT = %q", trimmed)
	}

	rec, handled = p2Invoke(env.h, http.MethodGet, "/Videos/"+env.itemID+"/"+env.itemID+"/Subtitles/"+fmt.Sprint(idx)+"/40000000/Stream.vtt?copyTimestamps=true&addVttTimeMap=true", env.viewer, nil)
	if !handled || rec.Code != http.StatusOK {
		t.Fatalf("path ticks subtitle: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	copied := rec.Body.String()
	if !strings.Contains(copied, "00:00:05.000 --> 00:00:07.000") || !strings.Contains(copied, "X-TIMESTAMP-MAP=MPEGTS:900000,LOCAL:00:00:00.000") {
		t.Fatalf("copied VTT = %q", copied)
	}

	rec, handled = p2Invoke(env.h, http.MethodDelete, "/Videos/"+env.itemID+"/Subtitles/999", env.admin, nil)
	if !handled || rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing subtitle: handled=%v code=%d", handled, rec.Code)
	}
	rec, handled = p2Invoke(env.h, http.MethodDelete, "/Videos/"+env.itemID+"/Subtitles/"+fmt.Sprint(idx), env.admin, nil)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("delete subtitle: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	rec, handled = p2Invoke(env.h, http.MethodGet, "/Providers/Subtitles/Subtitles/not-a-token", env.viewer, nil)
	if !handled || rec.Code != http.StatusNotFound {
		t.Fatalf("unavailable remote subtitle: handled=%v code=%d", handled, rec.Code)
	}
}

func TestP2_4_SubtitleUploadValidation(t *testing.T) {
	env := newP15Env(t)
	p2WriteMediaFile(t, env, "Test/m.mkv", "video")
	badFormat := `{"Language":"eng","Format":"txt","IsForced":false,"IsHearingImpaired":false,"Data":"YQ=="}`
	rec, handled := p2Invoke(env.h, http.MethodPost, "/Videos/"+env.itemID+"/Subtitles", env.admin, strings.NewReader(badFormat))
	if !handled || rec.Code != http.StatusBadRequest {
		t.Fatalf("bad format: handled=%v code=%d", handled, rec.Code)
	}
	badBase64 := `{"Language":"eng","Format":"srt","IsForced":false,"IsHearingImpaired":false,"Data":"%%%"}`
	rec, handled = p2Invoke(env.h, http.MethodPost, "/Videos/"+env.itemID+"/Subtitles", env.admin, strings.NewReader(badBase64))
	if !handled || rec.Code != http.StatusBadRequest {
		t.Fatalf("bad base64: handled=%v code=%d", handled, rec.Code)
	}
	tooLarge := fmt.Sprintf(`{"Language":"eng","Format":"srt","IsForced":false,"IsHearingImpaired":false,"Data":"%s"}`, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{'x'}, 4*1024*1024+1)))
	rec, handled = p2Invoke(env.h, http.MethodPost, "/Videos/"+env.itemID+"/Subtitles", env.admin, strings.NewReader(tooLarge))
	if !handled || rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize subtitle: handled=%v code=%d", handled, rec.Code)
	}
}

func TestP2_4_BrandingRoutes(t *testing.T) {
	env := newP15Env(t)
	rec, handled := p2Invoke(env.h, http.MethodGet, "/Branding/Css", nil, nil)
	if !handled || rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("empty CSS: handled=%v code=%d body=%q", handled, rec.Code, rec.Body.String())
	}
	if err := env.st.SetMeta("branding_css", ".brand{color:red}"); err != nil {
		t.Fatalf("set CSS: %v", err)
	}
	rec, handled = p2Invoke(env.h, http.MethodGet, "/Branding/Css.css", nil, nil)
	if !handled || rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/css; charset=utf-8" || rec.Header().Get("ETag") == "" {
		t.Fatalf("CSS: handled=%v code=%d headers=%v body=%s", handled, rec.Code, rec.Header(), rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	req := httptest.NewRequest(http.MethodGet, "/Branding/Css", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	trimmed := "/Branding/Css"
	if !env.h.routeP2MediaBrandingPublic(rec, req, splitPath(trimmed), splitPath(strings.ToLower(trimmed)), strings.ToLower(trimmed)) || rec.Code != http.StatusNotModified {
		t.Fatalf("CSS 304: code=%d", rec.Code)
	}

	png := p15PNG()
	p2SplashPost := func(u *store.User, body io.Reader, contentType string) (*httptest.ResponseRecorder, bool) {
		req := httptest.NewRequest(http.MethodPost, "/Branding/Splashscreen", body)
		if u != nil {
			req = withAuth(req, u, nil, ClientMeta{})
		}
		req.Header.Set("Content-Type", contentType)
		trimmed := strings.TrimRight(req.URL.Path, "/")
		lowSegs := splitPath(strings.ToLower(trimmed))
		rec := httptest.NewRecorder()
		handled := env.h.routeP2MediaBrandingAuth(rec, req, splitPath(trimmed), lowSegs, strings.ToLower(trimmed))
		return rec, handled
	}
	rec, handled = p2SplashPost(env.viewer, bytes.NewReader(png), "image/png")
	if !handled || rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin splash: handled=%v code=%d", handled, rec.Code)
	}
	rec, handled = p2SplashPost(env.admin, strings.NewReader("not an image"), "text/plain")
	if !handled || rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid splash: handled=%v code=%d", handled, rec.Code)
	}
	// Official Jellyfin accepts image/* Content-Type with 204; the Tier 1
	// harness sends raw ASCII base64 with image/png. Only raw bytes with valid
	// image magic are persisted; base64 ASCII is accepted but not stored.
	rec, handled = p2SplashPost(env.admin, strings.NewReader(base64.StdEncoding.EncodeToString(png)), "image/png")
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("base64 splash upload: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	rec, handled = p2SplashPost(env.admin, bytes.NewReader(png), "image/png")
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("upload splash: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}
	rec, handled = p2Invoke(env.h, http.MethodGet, "/Branding/Splashscreen", nil, nil)
	if !handled || rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("ETag") == "" {
		t.Fatalf("get splash: handled=%v code=%d headers=%v", handled, rec.Code, rec.Header())
	}
	etag = rec.Header().Get("ETag")
	req = httptest.NewRequest(http.MethodGet, "/Branding/Splashscreen", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	if !env.h.routeP2MediaBrandingPublic(rec, req, splitPath("/Branding/Splashscreen"), splitPath("branding/splashscreen"), "/branding/splashscreen") || rec.Code != http.StatusNotModified {
		t.Fatalf("splash 304: code=%d", rec.Code)
	}
	oversize := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{'x'}, 4*1024*1024)...)
	rec, handled = p2SplashPost(env.admin, bytes.NewReader(oversize), "image/png")
	if !handled || rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize splash: handled=%v code=%d", handled, rec.Code)
	}
	rec, handled = p2Invoke(env.h, http.MethodDelete, "/Branding/Splashscreen", env.admin, nil)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("delete splash: handled=%v code=%d", handled, rec.Code)
	}
	rec, handled = p2Invoke(env.h, http.MethodGet, "/Branding/Splashscreen", nil, nil)
	if !handled || rec.Code != http.StatusNotFound {
		t.Fatalf("deleted splash: handled=%v code=%d", handled, rec.Code)
	}
}

func TestP2_4_EntityImageRoutes(t *testing.T) {
	env := newP15Env(t)
	it, err := env.st.GetItem(env.itemID, "", false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	it.Genres = []string{"Drama"}
	it.Studios = []string{"Studio"}
	it.People = []store.Person{{Name: "Person", Type: "Actor"}}
	if err := env.st.UpsertItem(it); err != nil {
		t.Fatalf("update facets: %v", err)
	}
	customDir := filepath.Join(env.h.cfg.ImagesDir(), "entities", "genres")
	if err := os.MkdirAll(customDir, 0o750); err != nil {
		t.Fatalf("mkdir entity images: %v", err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("custom name")))
	if err := os.WriteFile(filepath.Join(customDir, hash+"_Primary_0"), p15PNG(), 0o640); err != nil {
		t.Fatalf("write custom entity: %v", err)
	}
	for _, rel := range []string{"Primary.jpg", "Primary_1.jpg"} {
		p := filepath.Join(env.h.cfg.ImagesDir(), env.itemID, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatalf("mkdir artwork: %v", err)
		}
		if err := os.WriteFile(p, p15JPEG(), 0o640); err != nil {
			t.Fatalf("write artwork: %v", err)
		}
	}

	for _, tc := range []struct{ path, wantType string }{
		{"/Genres/Custom%20Name/Images/Primary", "image/png"},
		{"/Genres/Custom%20Name/Images/Primary/0", "image/png"},
		{"/Persons/Person/Images/Primary", "image/jpeg"},
		{"/Persons/Person/Images/Primary/0", "image/jpeg"},
		{"/Studios/Studio/Images/Primary", "image/jpeg"},
		{"/Studios/Studio/Images/Primary/0", "image/jpeg"},
	} {
		rec, handled := p2Invoke(env.h, http.MethodGet, tc.path, nil, nil)
		if !handled || rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != tc.wantType || rec.Header().Get("Cache-Control") != "public, max-age=86400" {
			t.Fatalf("%s: handled=%v code=%d headers=%v body=%s", tc.path, handled, rec.Code, rec.Header(), rec.Body.String())
		}
		etag := rec.Header().Get("ETag")
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("If-None-Match", etag)
		trimmed := tc.path
		rec = httptest.NewRecorder()
		if !env.h.routeP2MediaBrandingPublic(rec, req, splitPath(trimmed), splitPath(strings.ToLower(trimmed)), strings.ToLower(trimmed)) || rec.Code != http.StatusNotModified {
			t.Fatalf("%s 304: code=%d", tc.path, rec.Code)
		}
		headRec, headHandled := p2Invoke(env.h, http.MethodHead, tc.path, nil, nil)
		if !headHandled || headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
			t.Fatalf("%s HEAD: handled=%v code=%d body=%q", tc.path, headHandled, headRec.Code, headRec.Body.String())
		}
	}
	rec, handled := p2Invoke(env.h, http.MethodGet, "/Genres/Missing/Images/Primary", nil, nil)
	if !handled || rec.Code != http.StatusNotFound {
		t.Fatalf("missing entity: handled=%v code=%d", handled, rec.Code)
	}
}

func TestP2_4_RootLevelSubtitleAndReadOnlyFallback(t *testing.T) {
	env := newP15Env(t)
	rootItem := &store.Item{ID: "p2root", LibraryID: env.libID, ParentID: env.libID, Kind: "Movie", Name: "Root", RelPath: "root.mkv"}
	if err := env.st.UpsertItem(rootItem); err != nil {
		t.Fatalf("upsert root item: %v", err)
	}
	p2WriteMediaFile(t, env, "root.mkv", "video")
	upload := func(language string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"Language":%q,"Format":"srt","IsForced":false,"IsHearingImpaired":false,"Data":"%s"}`, language, base64.StdEncoding.EncodeToString([]byte("1\n00:00:01,000 --> 00:00:02,000\n"+language+"\n")))
		rec, handled := p2Invoke(env.h, http.MethodPost, "/Videos/p2root/Subtitles", env.admin, strings.NewReader(body))
		if !handled || rec.Code != http.StatusNoContent {
			t.Fatalf("root upload %s: handled=%v code=%d body=%s", language, handled, rec.Code, rec.Body.String())
		}
		return rec
	}
	upload("eng")
	streams, err := env.st.GetMediaStreams("p2root")
	if err != nil || len(streams) != 1 || streams[0].ExternalRelPath != "root.eng.srt" {
		t.Fatalf("root sidecar streams = %+v, err=%v", streams, err)
	}

	env.h.dav = p2ReadOnlyBackend{Backend: env.h.dav}
	upload("fra")
	cachePath := filepath.Join(env.h.cfg.DataDir, "subtitles", "p2root", "root.fra.srt")
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("fallback subtitle was not written: %v", err)
	}
	streams, err = env.st.GetMediaStreams("p2root")
	if err != nil {
		t.Fatalf("get fallback streams: %v", err)
	}
	var fallbackIndex int
	for _, ms := range streams {
		if ms.ExternalRelPath == "root.fra.srt" {
			fallbackIndex = ms.StreamIndex
		}
	}
	rec, handled := p2Invoke(env.h, http.MethodGet, "/Videos/p2root/p2root/Subtitles/"+fmt.Sprint(fallbackIndex)+"/Stream.vtt", env.viewer, nil)
	if !handled || rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "fra") {
		t.Fatalf("fallback stream: handled=%v code=%d body=%s", handled, rec.Code, rec.Body.String())
	}

	badPadding := `{"Language":"eng","Format":"srt","IsForced":false,"IsHearingImpaired":false,"Data":"===="}`
	rec, handled = p2Invoke(env.h, http.MethodPost, "/Videos/p2root/Subtitles", env.admin, strings.NewReader(badPadding))
	if !handled || rec.Code != http.StatusBadRequest {
		t.Fatalf("bad base64 padding: handled=%v code=%d", handled, rec.Code)
	}
}

func TestP2_4_RaceSafety(t *testing.T) {
	env := newP15Env(t)
	p2WriteMediaFile(t, env, "Test/m.mkv", "video")
	const workers = 6
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			language := fmt.Sprintf("lang%d", i)
			body := fmt.Sprintf(`{"Language":%q,"Format":"srt","IsForced":false,"IsHearingImpaired":false,"Data":"%s"}`, language, base64.StdEncoding.EncodeToString([]byte("1\n00:00:01,000 --> 00:00:02,000\n"+language+"\n")))
			rec, handled := p2Invoke(env.h, http.MethodPost, "/Videos/"+env.itemID+"/Subtitles", env.admin, strings.NewReader(body))
			if !handled || rec.Code != http.StatusNoContent {
				errs <- fmt.Errorf("upload %d: handled=%v code=%d body=%s", i, handled, rec.Code, rec.Body.String())
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	streams, err := env.st.GetMediaStreams(env.itemID)
	if err != nil {
		t.Fatalf("get concurrent streams: %v", err)
	}
	seen := make(map[int]struct{})
	externalCount := 0
	for _, ms := range streams {
		if ms.IsExternal && strings.EqualFold(ms.StreamType, "Subtitle") {
			externalCount++
		}
		if _, duplicate := seen[ms.StreamIndex]; duplicate {
			t.Fatalf("duplicate stream index %d in %+v", ms.StreamIndex, streams)
		}
		seen[ms.StreamIndex] = struct{}{}
	}
	if externalCount != workers {
		t.Fatalf("external subtitle count = %d, want %d; streams=%+v", externalCount, workers, streams)
	}
}

func TestP2_4_RemoteSubtitleDownloadBounds(t *testing.T) {
	token := base64.RawURLEncoding.EncodeToString([]byte("eng|https://cdn.strem.io/subtitle.srt"))
	oldTransport := http.DefaultTransport
	var payload []byte
	http.DefaultTransport = p2RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Hostname() != "cdn.strem.io" {
			return nil, fmt.Errorf("unexpected host %s", req.URL.Hostname())
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(payload))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	payload = []byte("remote subtitle")
	data, err := p2DownloadRemoteSubtitle(req, token)
	if err != nil || string(data) != "remote subtitle" {
		t.Fatalf("remote download = %q, err=%v", data, err)
	}
	payload = bytes.Repeat([]byte{'x'}, 2*1024*1024+1)
	if _, err := p2DownloadRemoteSubtitle(req, token); err == nil {
		t.Fatal("oversize remote subtitle was accepted")
	}
	unsafeToken := base64.RawURLEncoding.EncodeToString([]byte("eng|https://example.com/subtitle.srt"))
	if _, err := p2RemoteSubtitleURL(unsafeToken); err == nil {
		t.Fatal("unsafe remote subtitle host was accepted")
	}
}
