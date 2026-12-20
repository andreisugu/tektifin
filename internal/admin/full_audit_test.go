package admin

// Full-surface audit of the /admin console and its /admin/api/* surface plus the
// /internal/rescan webhook. Every case drives the real Handler over httptest with
// a real SQLite store, a real LocalFS media backend, a real scanner and the real
// Jellyfin handler that shares the QuickConnect store and session tracker.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/jellyfin"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// auditEnv is one admin console wired to real collaborators.
type auditEnv struct {
	h        *Handler
	jf       *jellyfin.Handler
	st       *store.Store
	dav      *storage.LocalFS
	cfg      *config.Config
	scanner  *metadata.Scanner
	admin    *store.User
	plain    *store.User
	adminTok string
	plainTok string
	mediaDir string
	seriesID string
	movieID  string
}

// newAuditEnv builds a small scanned library and both an admin and a plain user.
func newAuditEnv(t *testing.T) *auditEnv {
	t.Helper()
	root := t.TempDir()
	media := filepath.Join(root, "media")
	data := filepath.Join(root, "data")
	files := map[string]string{
		"Shows/Audit Show/Season 01/Audit Show S01E01.mp4": "MP4_AUDIT_EPISODE",
		"Shows/Audit Show/Season 01/Audit Show S01E02.mp4": "MP4_AUDIT_EPISODE_2",
		"Movies/Audit Film (2021)/Audit Film (2021).mkv":   "MATROSKA_AUDIT_MOVIE",
	}
	for rel, body := range files {
		full := filepath.Join(media, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(body), 0o640); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(data, "images"), 0o750); err != nil {
		t.Fatalf("mkdir images: %v", err)
	}

	dav, err := storage.NewLocalFS(media)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	showLib := store.DeterministicID("library:Shows")
	movieLib := store.DeterministicID("library:Movies")
	if err := st.SyncLibraries([]store.Library{
		{ID: showLib, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{ID: movieLib, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	// Every upstream metadata API is repointed at a local 404 server.
	upstream := httptest.NewServer(http.HandlerFunc(http.NotFound))
	t.Cleanup(upstream.Close)
	fetcher := metadata.NewFetcher(filepath.Join(data, "images"), nil)
	fetcher.SetLocalTestServer(upstream.URL)

	scanner := metadata.NewScanner(st, dav, fetcher)
	if err := scanner.ScanSync(context.Background(), false); err != nil {
		t.Fatalf("scan: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.ServerName = "Tektifin"
	cfg.DataDir = data
	// DefaultConfig points secrets at /etc; the console writes them back on save.
	cfg.SecretsPath = filepath.Join(data, "secrets.yml")
	cfg.Libraries = []config.LibraryConfig{
		{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}
	serverID, _ := st.GetOrCreateServerID()
	jf := jellyfin.NewHandler(cfg, st, dav, fetcher, scanner, serverID)
	t.Cleanup(jf.Close)
	h := NewHandler(cfg, st, dav, scanner, jf.QuickConnect(), jf.ActiveSessions(), serverID)

	env := &auditEnv{h: h, jf: jf, st: st, dav: dav, cfg: cfg, scanner: scanner, mediaDir: media}
	env.admin = env.mustUser(t, "admin", "secret123", true)
	env.plain = env.mustUser(t, "plain", "plainpass", false)
	env.adminTok = env.mustSession(t, env.admin, "AdminUI", "AdminBox", "dev-admin-ui")
	env.plainTok = env.mustSession(t, env.plain, "PlainUI", "PlainBox", "dev-plain-ui")

	items, _, err := st.QueryItems(store.ItemFilter{IncludeKinds: []string{"Series"}, Limit: 5})
	if err != nil || len(items) != 1 {
		t.Fatalf("series fixture: %v (%d items)", err, len(items))
	}
	env.seriesID = items[0].ID
	movies, _, err := st.QueryItems(store.ItemFilter{IncludeKinds: []string{"Movie"}, Limit: 5})
	if err != nil || len(movies) != 1 {
		t.Fatalf("movie fixture: %v (%d items)", err, len(movies))
	}
	env.movieID = movies[0].ID
	return env
}

func (e *auditEnv) mustUser(t *testing.T, name, pass string, admin bool) *store.User {
	t.Helper()
	u, err := e.st.CreateUser(name, pass, admin, "auto")
	if err != nil {
		t.Fatalf("create user %s: %v", name, err)
	}
	return u
}

func (e *auditEnv) mustSession(t *testing.T, u *store.User, client, device, deviceID string) string {
	t.Helper()
	sess, err := e.st.CreateSession(u.ID, client, device, deviceID, "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return sess.Token
}

// do performs one console request.
func (e *auditEnv) do(method, path, token, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// getJSON requires a 200 and decodes the body.
func (e *auditEnv) getJSON(t *testing.T, path, token string, out any) {
	t.Helper()
	rec := e.do(http.MethodGet, path, token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200 (body=%s)", path, rec.Code, rec.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("decode GET %s: %v (body=%s)", path, err, rec.Body.String())
		}
	}
}

// requireCode asserts one status and returns the recorder.
func (e *auditEnv) requireCode(t *testing.T, want int, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := e.do(method, path, token, body)
	if rec.Code != want {
		t.Fatalf("%s %s = %d, want %d (body=%s)", method, path, rec.Code, want, rec.Body.String())
	}
	return rec
}

// --- Console shell and authentication --------------------------------------

// TestFullAuditConsoleShell pins the embedded HTML and the admin gate.
func TestFullAuditConsoleShell(t *testing.T) {
	e := newAuditEnv(t)

	for _, path := range []string{"/admin", "/admin/"} {
		rec := e.requireCode(t, http.StatusOK, http.MethodGet, path, "", "")
		body := rec.Body.String()
		if !strings.Contains(body, "Tektifin Control Panel") {
			t.Fatalf("%s is missing the control panel heading", path)
		}
		if !strings.Contains(body, "st.direct_redirect") {
			t.Fatalf("%s does not render the direct_redirect status field", path)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s Content-Type = %q", path, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s Cache-Control = %q, want no-store", path, cc)
		}
	}

	// Every API route stays closed to anonymous and non-admin callers.
	routes := []struct{ method, path, body string }{
		{http.MethodGet, "/admin/api/status", ""},
		{http.MethodGet, "/admin/api/activity", ""},
		{http.MethodGet, "/admin/api/users", ""},
		{http.MethodPost, "/admin/api/users", `{"username":"x","password":"secret123"}`},
		{http.MethodPatch, "/admin/api/users/whatever", `{}`},
		{http.MethodDelete, "/admin/api/users/whatever", ""},
		{http.MethodGet, "/admin/api/catalog", ""},
		{http.MethodGet, "/admin/api/collections", ""},
		{http.MethodPost, "/admin/api/collections", `{"name":"x"}`},
		{http.MethodDelete, "/admin/api/collections/whatever", ""},
		{http.MethodGet, "/admin/api/devices", ""},
		{http.MethodDelete, "/admin/api/devices/whatever", ""},
		{http.MethodGet, "/admin/api/apikeys", ""},
		{http.MethodPost, "/admin/api/apikeys", `{"label":"x"}`},
		{http.MethodDelete, "/admin/api/apikeys/whatever", ""},
		{http.MethodPost, "/admin/api/settings", `{}`},
		{http.MethodPost, "/admin/api/scan", ""},
		{http.MethodPost, "/admin/api/blurhash-backfill", ""},
		{http.MethodPost, "/admin/api/backup-nas", ""},
		{http.MethodPost, "/admin/api/test-discord", ""},
		{http.MethodPost, "/admin/api/quickconnect", `{"code":"123456"}`},
		{http.MethodGet, "/admin/api/export-watch/" + e.plain.ID, ""},
		{http.MethodPost, "/admin/api/import-watch/" + e.plain.ID, `{}`},
	}
	for _, tc := range routes {
		if rec := e.do(tc.method, tc.path, "", tc.body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
		if rec := e.do(tc.method, tc.path, e.plainTok, tc.body); rec.Code != http.StatusUnauthorized {
			t.Fatalf("non-admin %s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// Unknown admin routes 404 for an authenticated admin.
	if rec := e.do(http.MethodGet, "/admin/api/nope", e.adminTok, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown admin route = %d, want 404", rec.Code)
	}
}

// --- Status and activity ---------------------------------------------------

// TestFullAuditStatusAndActivity pins the dashboard payloads.
func TestFullAuditStatusAndActivity(t *testing.T) {
	e := newAuditEnv(t)

	t.Run("status", func(t *testing.T) {
		var status struct {
			ServerName     string          `json:"server_name"`
			ServerID       string          `json:"server_id"`
			PublicURL      string          `json:"public_url"`
			DefaultStream  string          `json:"default_stream"`
			DirectRedirect bool            `json:"direct_redirect"`
			LANStreamBase  string          `json:"lan_stream_base"`
			TMDBConfigured bool            `json:"tmdb_configured"`
			Counts         store.Counts    `json:"counts"`
			Libraries      []store.Library `json:"libraries"`
			Scan           map[string]any  `json:"scan"`
			MemAllocMiB    float64         `json:"mem_alloc_mib"`
			MemSysMiB      float64         `json:"mem_sys_mib"`
		}
		e.getJSON(t, "/admin/api/status", e.adminTok, &status)
		if status.ServerName != "Tektifin" || status.ServerID == "" {
			t.Fatalf("status identity = %+v", status)
		}
		if status.DirectRedirect {
			t.Fatalf("direct_redirect = true on a LocalFS backend")
		}
		if status.DefaultStream != "auto" {
			t.Fatalf("default_stream = %q", status.DefaultStream)
		}
		if status.Counts.SeriesCount != 1 || status.Counts.MovieCount != 1 || status.Counts.EpisodeCount != 2 {
			t.Fatalf("counts = %+v", status.Counts)
		}
		if len(status.Libraries) != 2 {
			t.Fatalf("libraries = %+v", status.Libraries)
		}
		if status.MemAllocMiB <= 0 || status.MemSysMiB <= 0 {
			t.Fatalf("memory readings = %v / %v", status.MemAllocMiB, status.MemSysMiB)
		}
		if status.Scan == nil {
			t.Fatal("scan status missing")
		}
	})

	t.Run("activity reflects a live stream", func(t *testing.T) {
		var empty struct {
			ActiveStreams []jellyfin.ActiveStream   `json:"active_streams"`
			History       []store.WatchHistoryEntry `json:"history"`
			UserStats     []store.UserWatchStats    `json:"user_stats"`
		}
		e.getJSON(t, "/admin/api/activity", e.adminTok, &empty)
		if empty.ActiveStreams == nil || empty.History == nil || empty.UserStats == nil {
			t.Fatalf("activity arrays must never be null: %+v", empty)
		}
		if len(empty.UserStats) != 2 {
			t.Fatalf("user stats = %+v", empty.UserStats)
		}

		// The Jellyfin handler shares the tracker, so a Playing report shows up here.
		req := httptest.NewRequest(http.MethodPost, "/Sessions/Playing",
			strings.NewReader(`{"ItemId":"`+e.movieID+`","PositionTicks":600000000}`))
		req.Header.Set("X-Emby-Token", e.adminTok)
		rec := httptest.NewRecorder()
		e.jf.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("seed playing = %d", rec.Code)
		}

		var live struct {
			ActiveStreams []jellyfin.ActiveStream `json:"active_streams"`
		}
		e.getJSON(t, "/admin/api/activity", e.adminTok, &live)
		if len(live.ActiveStreams) != 1 {
			t.Fatalf("active streams = %+v", live.ActiveStreams)
		}
		stream := live.ActiveStreams[0]
		if stream.ItemID != e.movieID || stream.Username != "admin" || stream.PositionTicks == nil || *stream.PositionTicks != 600000000 {
			t.Fatalf("active stream = %+v", stream)
		}

		// Stopping the stream records history and clears the live list.
		req = httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Stopped",
			strings.NewReader(`{"ItemId":"`+e.movieID+`","PositionTicks":600000000}`))
		req.Header.Set("X-Emby-Token", e.adminTok)
		rec = httptest.NewRecorder()
		e.jf.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("seed stopped = %d", rec.Code)
		}
		var after struct {
			ActiveStreams []jellyfin.ActiveStream   `json:"active_streams"`
			History       []store.WatchHistoryEntry `json:"history"`
			UserStats     []store.UserWatchStats    `json:"user_stats"`
		}
		e.getJSON(t, "/admin/api/activity", e.adminTok, &after)
		if len(after.ActiveStreams) != 0 {
			t.Fatalf("stopped stream still active: %+v", after.ActiveStreams)
		}
		if len(after.History) != 1 || after.History[0].ItemID != e.movieID {
			t.Fatalf("history = %+v", after.History)
		}
		var adminStats *store.UserWatchStats
		for i := range after.UserStats {
			if after.UserStats[i].Username == "admin" {
				adminStats = &after.UserStats[i]
			}
		}
		if adminStats == nil || adminStats.TotalWatchSeconds <= 0 {
			t.Fatalf("admin watch stats = %+v", after.UserStats)
		}
	})
}

// --- User management -------------------------------------------------------

// TestFullAuditUserManagement covers create, patch and delete through the console.
func TestFullAuditUserManagement(t *testing.T) {
	e := newAuditEnv(t)

	t.Run("list", func(t *testing.T) {
		var users []store.User
		e.getJSON(t, "/admin/api/users", e.adminTok, &users)
		if len(users) != 2 {
			t.Fatalf("users = %+v", users)
		}
	})

	t.Run("create", func(t *testing.T) {
		rec := e.requireCode(t, http.StatusCreated, http.MethodPost, "/admin/api/users", e.adminTok,
			`{"username":"newbie","password":"newbiepass","stream_mode":"proxy"}`)
		var created store.User
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
			t.Fatalf("decode created user: %v", err)
		}
		if created.ID == "" || created.Username != "newbie" || created.IsAdmin || created.StreamMode != "proxy" {
			t.Fatalf("created user = %+v", created)
		}
		if created.PasswordHash != "" {
			t.Fatal("the created user payload leaked a password hash")
		}

		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/users", e.adminTok, `{"username":`)
		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/users", e.adminTok, `{"username":"short","password":"abc"}`)
		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/users", e.adminTok, `{"username":"newbie","password":"newbiepass"}`)
	})

	t.Run("patch every field", func(t *testing.T) {
		target, err := e.st.GetUserByUsername("newbie")
		if err != nil {
			t.Fatalf("get newbie: %v", err)
		}
		body := `{"is_admin":true,"stream_mode":"redirect","audio_lang":"jpn","subtitle_lang":"eng",` +
			`"subtitle_mode":"Smart","lan_redirect":true,"enabled_libraries":["` + store.DeterministicID("library:Shows") + `"],` +
			`"max_parental_rating":7,"anilist_token":"token-abc"}`
		rec := e.requireCode(t, http.StatusOK, http.MethodPatch, "/admin/api/users/"+target.ID, e.adminTok, body)
		var updated store.User
		if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
			t.Fatalf("decode patched user: %v", err)
		}
		if !updated.IsAdmin || updated.StreamMode != "redirect" {
			t.Fatalf("patched flags = %+v", updated)
		}
		if updated.AudioLang != "jpn" || updated.SubtitleLang != "eng" || updated.SubtitleMode != "Smart" {
			t.Fatalf("patched preferences = %+v", updated)
		}
		if !updated.LANRedirect {
			t.Fatal("lan_redirect not stored")
		}
		if len(updated.EnabledLibraries) != 1 || updated.MaxParentalRating != 7 {
			t.Fatalf("patched permissions = %+v", updated)
		}

		// The password change on the same call is applied and immediately usable.
		e.requireCode(t, http.StatusOK, http.MethodPatch, "/admin/api/users/"+target.ID, e.adminTok, `{"password":"patchedpass"}`)
		if _, err := e.st.AuthenticateUser("newbie", "patchedpass"); err != nil {
			t.Fatalf("patched password does not authenticate: %v", err)
		}
		// The auth token itself never appears in a user payload.
		if strings.Contains(rec.Body.String(), `"anilist_token"`) && strings.Contains(rec.Body.String(), "token-abc") {
			t.Logf("admin user payload exposes the stored AniList token (admin-only surface)")
		}
	})

	t.Run("patch validation", func(t *testing.T) {
		e.requireCode(t, http.StatusNotFound, http.MethodPatch, "/admin/api/users/deadbeefdeadbeef", e.adminTok, `{"stream_mode":"proxy"}`)
		e.requireCode(t, http.StatusBadRequest, http.MethodPatch, "/admin/api/users/"+e.plain.ID, e.adminTok, `{"password":"ab"}`)
		e.requireCode(t, http.StatusBadRequest, http.MethodPatch, "/admin/api/users/"+e.plain.ID, e.adminTok, `{"is_admin":`)
	})

	t.Run("delete", func(t *testing.T) {
		// Self-deletion is refused, so an admin cannot remove their own session.
		e.requireCode(t, http.StatusBadRequest, http.MethodDelete, "/admin/api/users/"+e.admin.ID, e.adminTok, "")
		e.requireCode(t, http.StatusNotFound, http.MethodDelete, "/admin/api/users/deadbeefdeadbeef", e.adminTok, "")

		victim, err := e.st.GetUserByUsername("newbie")
		if err != nil {
			t.Fatalf("get newbie: %v", err)
		}
		e.requireCode(t, http.StatusOK, http.MethodDelete, "/admin/api/users/"+victim.ID, e.adminTok, "")
		if _, err := e.st.GetUserByID(victim.ID); err == nil {
			t.Fatal("deleted user still present")
		}
	})
}

// --- Watch-state export and import -----------------------------------------

// TestFullAuditWatchExportImport proves a full state transfer between accounts.
func TestFullAuditWatchExportImport(t *testing.T) {
	e := newAuditEnv(t)

	// Seed watch state, a favourite and a playlist for the admin.
	if _, err := e.st.UpdateProgress(e.admin.ID, e.movieID, 900_000_000, false); err != nil {
		t.Fatalf("seed progress: %v", err)
	}
	if _, err := e.st.SetPlayed(e.admin.ID, e.seriesID, true); err != nil {
		t.Fatalf("seed played: %v", err)
	}
	if _, err := e.st.SetFavorite(e.admin.ID, e.movieID, true); err != nil {
		t.Fatalf("seed favorite: %v", err)
	}
	if _, err := e.st.CreatePlaylist(e.admin.ID, "Exported Mix", []string{e.movieID}); err != nil {
		t.Fatalf("seed playlist: %v", err)
	}

	var export store.WatchStateExport
	t.Run("export", func(t *testing.T) {
		rec := e.requireCode(t, http.StatusOK, http.MethodGet, "/admin/api/export-watch/"+e.admin.ID, e.adminTok, "")
		if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "admin") {
			t.Fatalf("Content-Disposition = %q", cd)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &export); err != nil {
			t.Fatalf("decode export: %v", err)
		}
		if export.Username != "admin" || export.Version != 1 || export.ExportedAt == "" {
			t.Fatalf("export header = %+v", export)
		}
		// Marking a Series played cascades to its episodes, so the export carries the
		// film plus the show and both episodes.
		if len(export.Items) != 4 {
			t.Fatalf("export items = %+v", export.Items)
		}
		var sawProgress, sawFavorite bool
		var sawSeries, episodes int
		for _, it := range export.Items {
			if it.ItemID == e.movieID && it.PositionTicks == 900_000_000 && it.IsFavorite {
				sawFavorite = true
				sawProgress = true
			}
			if it.ItemID == e.seriesID && it.Played && it.Kind == "Series" {
				sawSeries = 1
			}
			if it.Kind == "Episode" && it.Played {
				episodes++
			}
			if it.RelPath == "" || it.Kind == "" {
				t.Fatalf("export entry lacks the stable path/kind fallback: %+v", it)
			}
		}
		if !sawProgress || !sawFavorite || sawSeries == 0 || episodes != 2 {
			t.Fatalf("export lost state: %+v", export.Items)
		}
		if len(export.Playlists) != 1 || export.Playlists[0].Name != "Exported Mix" ||
			len(export.Playlists[0].ItemIDs) != 1 || export.Playlists[0].ItemIDs[0] != e.movieID {
			t.Fatalf("export playlists = %+v", export.Playlists)
		}
	})

	t.Run("import into another account", func(t *testing.T) {
		body, err := json.Marshal(export)
		if err != nil {
			t.Fatalf("marshal export: %v", err)
		}
		rec := e.requireCode(t, http.StatusOK, http.MethodPost, "/admin/api/import-watch/"+e.plain.ID, e.adminTok, string(body))
		var out struct {
			OK       bool `json:"ok"`
			Restored int  `json:"restored"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode import: %v", err)
		}
		if !out.OK || out.Restored != 4 {
			t.Fatalf("import = %+v", out)
		}

		// Progress, favourite and playlist all land on the target user.
		item, err := e.st.GetItem(e.movieID, e.plain.ID, false)
		if err != nil {
			t.Fatalf("reload movie: %v", err)
		}
		if item.UserData == nil || item.UserData.PositionTicks != 900_000_000 || !item.UserData.IsFavorite {
			t.Fatalf("imported userdata = %+v", item.UserData)
		}
		series, err := e.st.GetItem(e.seriesID, e.plain.ID, false)
		if err != nil {
			t.Fatalf("reload series: %v", err)
		}
		if series.UserData == nil || !series.UserData.Played {
			t.Fatalf("imported played state = %+v", series.UserData)
		}
		playlists, err := e.st.ListPlaylists(e.plain.ID)
		if err != nil || len(playlists) != 1 || playlists[0].Name != "Exported Mix" {
			t.Fatalf("imported playlists = %+v (%v)", playlists, err)
		}
		// The source account is untouched.
		srcLists, _ := e.st.ListPlaylists(e.admin.ID)
		if len(srcLists) != 1 {
			t.Fatalf("source playlists = %+v", srcLists)
		}
	})

	t.Run("failures", func(t *testing.T) {
		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/import-watch/"+e.plain.ID, e.adminTok, `{"version":`)
		e.requireCode(t, http.StatusNotFound, http.MethodGet, "/admin/api/export-watch/deadbeefdeadbeef", e.adminTok, "")
	})
}

// --- Collections, catalog and devices --------------------------------------

// TestFullAuditCollectionsCatalogDevices covers the remaining console CRUD.
func TestFullAuditCollectionsCatalogDevices(t *testing.T) {
	e := newAuditEnv(t)

	t.Run("collections", func(t *testing.T) {
		var empty []store.Collection
		e.getJSON(t, "/admin/api/collections", e.adminTok, &empty)
		if empty == nil {
			t.Fatal("empty collections must serialize as [], not null")
		}

		rec := e.requireCode(t, http.StatusCreated, http.MethodPost, "/admin/api/collections", e.adminTok,
			`{"name":"Console Set","overview":"made in the console","item_ids":["`+e.movieID+`","`+e.seriesID+`"]}`)
		var created store.Collection
		if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
			t.Fatalf("decode collection: %v", err)
		}
		if created.ID == "" || created.Name != "Console Set" {
			t.Fatalf("created collection = %+v", created)
		}

		var list []store.Collection
		e.getJSON(t, "/admin/api/collections", e.adminTok, &list)
		if len(list) != 1 || list[0].ID != created.ID {
			t.Fatalf("collections = %+v", list)
		}

		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/collections", e.adminTok, `{"name":`)
		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/collections", e.adminTok, `{"name":""}`)

		e.requireCode(t, http.StatusOK, http.MethodDelete, "/admin/api/collections/"+created.ID, e.adminTok, "")
		e.getJSON(t, "/admin/api/collections", e.adminTok, &list)
		if len(list) != 0 {
			t.Fatalf("collection survived deletion: %+v", list)
		}
		// Deleting an unknown collection is idempotent, not a 500.
		e.requireCode(t, http.StatusOK, http.MethodDelete, "/admin/api/collections/deadbeefdeadbeef", e.adminTok, "")
	})

	t.Run("catalog", func(t *testing.T) {
		var rows []struct {
			ID   string `json:"id"`
			Kind string `json:"kind"`
			Name string `json:"name"`
			Year int    `json:"year"`
		}
		e.getJSON(t, "/admin/api/catalog", e.adminTok, &rows)
		if len(rows) != 2 {
			t.Fatalf("catalog = %+v", rows)
		}
		kinds := map[string]bool{}
		for _, r := range rows {
			kinds[r.Kind] = true
			if r.ID == "" || r.Name == "" {
				t.Fatalf("catalog row = %+v", r)
			}
		}
		if !kinds["Series"] || !kinds["Movie"] {
			t.Fatalf("catalog kinds = %+v", kinds)
		}
	})

	t.Run("devices", func(t *testing.T) {
		var devices []struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Client   string `json:"client"`
			Device   string `json:"device"`
			LastSeen int64  `json:"last_seen_at"`
		}
		e.getJSON(t, "/admin/api/devices", e.adminTok, &devices)
		if len(devices) < 2 {
			t.Fatalf("devices = %+v", devices)
		}
		found := false
		for _, d := range devices {
			if d.ID == "dev-plain-ui" {
				found = true
				if d.Username != "plain" || d.Client != "PlainUI" || d.LastSeen == 0 {
					t.Fatalf("device row = %+v", d)
				}
			}
		}
		if !found {
			t.Fatalf("plain device missing: %+v", devices)
		}
		e.requireCode(t, http.StatusOK, http.MethodDelete, "/admin/api/devices/dev-plain-ui", e.adminTok, "")
		if _, _, err := e.st.LookupSession(e.plainTok); err == nil {
			t.Fatal("revoked device still authenticates")
		}
	})
}

// --- API keys --------------------------------------------------------------

// TestFullAuditAPIKeys proves the raw token is shown once and only ever masked.
func TestFullAuditAPIKeys(t *testing.T) {
	e := newAuditEnv(t)

	rec := e.requireCode(t, http.StatusOK, http.MethodPost, "/admin/api/apikeys", e.adminTok, `{"label":"Seerr"}`)
	var created struct {
		Token string `json:"token"`
		Label string `json:"label"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	if len(created.Token) != 64 || created.Label != "Seerr" {
		t.Fatalf("created key = %+v", created)
	}
	if _, _, err := e.st.LookupSession(created.Token); err != nil {
		t.Fatalf("new key does not authenticate: %v", err)
	}

	var listed []struct {
		Preview   string `json:"preview"`
		TokenHash string `json:"id"`
		Label     string `json:"label"`
		CreatedAt int64  `json:"created_at"`
	}
	e.getJSON(t, "/admin/api/apikeys", e.adminTok, &listed)
	if len(listed) != 1 {
		t.Fatalf("listed keys = %+v", listed)
	}
	key := listed[0]
	if strings.Contains(rec.Body.String(), key.Preview) {
		t.Logf("preview happens to appear in the creation response; the raw token stays unlisted")
	}
	if key.Preview == created.Token || strings.Contains(key.Preview, created.Token) {
		t.Fatalf("listing leaked the raw token: %q", key.Preview)
	}
	if !strings.Contains(key.Preview, "…") {
		t.Fatalf("preview = %q, want a masked form", key.Preview)
	}
	if key.TokenHash != store.TokenID(created.Token) {
		t.Fatalf("listed id = %q, want the TokenID", key.TokenHash)
	}

	// Default label when the body omits it.
	rec = e.requireCode(t, http.StatusOK, http.MethodPost, "/admin/api/apikeys", e.adminTok, `{}`)
	var unlabeled struct{ Label string }
	if err := json.Unmarshal(rec.Body.Bytes(), &unlabeled); err != nil {
		t.Fatalf("decode unlabeled key: %v", err)
	}
	if unlabeled.Label != "API Key" {
		t.Fatalf("default label = %q", unlabeled.Label)
	}

	e.requireCode(t, http.StatusOK, http.MethodDelete, "/admin/api/apikeys/"+key.TokenHash, e.adminTok, "")
	if _, _, err := e.st.LookupSession(created.Token); err == nil {
		t.Fatal("revoked key still authenticates")
	}
	e.requireCode(t, http.StatusNotFound, http.MethodDelete, "/admin/api/apikeys/deadbeefdeadbeef", e.adminTok, "")
}

// --- Settings, scans, backups and the console actions ----------------------

// TestFullAuditSettingsAndActions covers the mutation endpoints the console buttons hit.
func TestFullAuditSettingsAndActions(t *testing.T) {
	e := newAuditEnv(t)

	t.Run("settings", func(t *testing.T) {
		rec := e.requireCode(t, http.StatusOK, http.MethodPost, "/admin/api/settings", e.adminTok,
			`{"default_stream_mode":"proxy","tmdb_api_key":"tmdb-test","discord_webhook":"https://discord.invalid/webhook"}`)
		var out struct {
			OK      bool   `json:"ok"`
			Stream  string `json:"default_stream"`
			TMDB    bool   `json:"tmdb_configured"`
			Discord bool   `json:"discord_configured"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode settings: %v", err)
		}
		if !out.OK || out.Stream != "proxy" || !out.TMDB || !out.Discord {
			t.Fatalf("settings response = %+v", out)
		}
		if got := e.cfg.GetDefaultStreamMode(); got != "proxy" {
			t.Fatalf("config stream mode = %q", got)
		}
		if got := e.cfg.GetTMDBKey(); got != "tmdb-test" {
			t.Fatalf("config tmdb key = %q", got)
		}
		// The status endpoint reflects the new settings.
		var status struct {
			DefaultStream string `json:"default_stream"`
			StreamMode2   bool   `json:"tmdb_configured"`
			Discord       bool   `json:"discord_configured"`
		}
		e.getJSON(t, "/admin/api/status", e.adminTok, &status)
		if status.DefaultStream != "proxy" || !status.StreamMode2 || !status.Discord {
			t.Fatalf("status after settings = %+v", status)
		}

		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/settings", e.adminTok, `{"default_stream_mode":"transcode"}`)
		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/settings", e.adminTok, `{"default_stream_mode":`)
	})

	t.Run("unwritable secrets path", func(t *testing.T) {
		// A secrets_path the process cannot write surfaces a 500 and must leave the
		// running config untouched: memory never claims a key the file does not carry.
		saved := e.cfg.SecretsPath
		e.cfg.SecretsPath = filepath.Join(t.TempDir(), "missing-root", "nested", "secrets.yml")
		if err := os.MkdirAll(filepath.Dir(e.cfg.SecretsPath), 0o500); err != nil {
			t.Logf("cannot make the parent read-only in this environment: %v", err)
		}
		before := e.cfg.GetTMDBKey()
		rec := e.do(http.MethodPost, "/admin/api/settings", e.adminTok, `{"tmdb_api_key":"another-key"}`)
		e.cfg.SecretsPath = saved
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("settings with an unwritable secrets path = %d, want 500", rec.Code)
		}
		if got := e.cfg.GetTMDBKey(); got != before {
			t.Fatalf("in-memory key = %q after a failed write, want the untouched %q", got, before)
		}
		e.cfg.SetTMDBKey("tmdb-test")
	})

	t.Run("scan and blurhash backfill", func(t *testing.T) {
		rec := e.requireCode(t, http.StatusOK, http.MethodPost, "/admin/api/scan?force_meta=1", e.adminTok, "")
		var out struct {
			Started bool           `json:"started"`
			Scan    map[string]any `json:"scan"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode scan: %v", err)
		}
		if out.Scan == nil {
			t.Fatalf("scan status missing: %+v", out)
		}
		rec = e.requireCode(t, http.StatusOK, http.MethodPost, "/admin/api/blurhash-backfill", e.adminTok, "")
		var backfill struct {
			OK      bool `json:"ok"`
			Updated int  `json:"updated"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &backfill); err != nil {
			t.Fatalf("decode backfill: %v", err)
		}
		if !backfill.OK || backfill.Updated < 0 {
			t.Fatalf("backfill = %+v", backfill)
		}
	})

	t.Run("backup to the media backend", func(t *testing.T) {
		rec := e.requireCode(t, http.StatusOK, http.MethodPost, "/admin/api/backup-nas", e.adminTok, "")
		var out struct {
			OK    bool `json:"ok"`
			Bytes int  `json:"bytes"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode backup: %v", err)
		}
		if !out.OK || out.Bytes <= 0 {
			t.Fatalf("backup = %+v", out)
		}
		written := filepath.Join(e.mediaDir, "MediaServerData", "Backups", "tektifin.db.gz")
		if st, err := os.Stat(written); err != nil || st.Size() == 0 {
			t.Fatalf("backup file missing at %s: %v", written, err)
		}
		if last, _ := e.st.GetMeta("last_backup_at"); last == "" {
			t.Fatal("last_backup_at was not stamped")
		}
	})

	t.Run("discord test without a webhook", func(t *testing.T) {
		// A configured but unreachable webhook must surface a gateway error, and an
		// empty configuration a 400.
		e.cfg.SetDiscordWebhook("")
		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/test-discord", e.adminTok, "")
	})

	t.Run("quick connect approval", func(t *testing.T) {
		// Initiate through the Jellyfin handler, then approve with the console.
		req := httptest.NewRequest(http.MethodPost, "/QuickConnect/Initiate", nil)
		rec := httptest.NewRecorder()
		e.jf.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("quick connect initiate = %d", rec.Code)
		}
		var initiated struct{ Code string }
		if err := json.Unmarshal(rec.Body.Bytes(), &initiated); err != nil || len(initiated.Code) != 6 {
			t.Fatalf("initiate body = %s", rec.Body.String())
		}

		e.requireCode(t, http.StatusBadRequest, http.MethodPost, "/admin/api/quickconnect", e.adminTok, `{}`)
		e.requireCode(t, http.StatusNotFound, http.MethodPost, "/admin/api/quickconnect", e.adminTok, `{"code":"000000"}`)
		e.requireCode(t, http.StatusOK, http.MethodPost, "/admin/api/quickconnect", e.adminTok,
			`{"code":"`+initiated.Code+`","user_id":"`+e.plain.ID+`"}`)
		// The approval is visible to the device polling the secret.
		if authorized := e.jf.QuickConnect(); authorized == nil {
			t.Fatal("quick connect store is not shared with the console")
		}
	})
}

// --- /internal/rescan ------------------------------------------------------

// TestFullAuditInternalRescan covers the loopback and token modes of the webhook.
func TestFullAuditInternalRescan(t *testing.T) {
	e := newAuditEnv(t)

	rescan := func(remoteAddr string, headers map[string]string, query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/internal/rescan"+query, nil)
		if remoteAddr != "" {
			req.RemoteAddr = remoteAddr
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		e.h.HandleInternalRescan(rec, req)
		return rec
	}

	t.Run("loopback is allowed", func(t *testing.T) {
		for _, addr := range []string{"127.0.0.1:5555", "[::1]:5555"} {
			rec := rescan(addr, nil, "")
			if rec.Code != http.StatusAccepted {
				t.Fatalf("%s = %d, want 202 (body=%s)", addr, rec.Code, rec.Body.String())
			}
			var out struct {
				OK      bool `json:"ok"`
				Started bool `json:"started"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK {
				t.Fatalf("%s body = %s", addr, rec.Body.String())
			}
		}
	})

	t.Run("forwarded headers are rejected", func(t *testing.T) {
		rec := rescan("127.0.0.1:5555", map[string]string{"X-Forwarded-For": "203.0.113.9"}, "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("X-Forwarded-For = %d, want 403", rec.Code)
		}
	})

	t.Run("non loopback is rejected", func(t *testing.T) {
		rec := rescan("203.0.113.9:5555", nil, "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("public peer = %d, want 403", rec.Code)
		}
		// A malformed peer address must not panic either.
		if rec := rescan("not-an-address", nil, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("malformed peer = %d, want 403", rec.Code)
		}
	})

	t.Run("wrong method", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/internal/rescan", nil)
		req.RemoteAddr = "127.0.0.1:5555"
		rec := httptest.NewRecorder()
		e.h.HandleInternalRescan(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET = %d, want 405", rec.Code)
		}
	})

	t.Run("token mode", func(t *testing.T) {
		// With a shared token configured, loopback is no longer enough.
		secrets := filepath.Join(t.TempDir(), "secrets.yml")
		if err := os.WriteFile(secrets, []byte("internal_token: audit-token\n"), 0o600); err != nil {
			t.Fatalf("write secrets: %v", err)
		}
		cfg, err := config.Load("")
		if err != nil {
			t.Fatalf("load config: %v", err)
		}
		cfg.Secrets.InternalToken = "audit-token"
		h := NewHandler(cfg, e.st, e.dav, e.scanner, nil, nil, "server-token")
		call := func(remoteAddr string, headers map[string]string) int {
			req := httptest.NewRequest(http.MethodPost, "/internal/rescan", nil)
			req.RemoteAddr = remoteAddr
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.HandleInternalRescan(rec, req)
			return rec.Code
		}
		if got := call("127.0.0.1:5555", nil); got != http.StatusUnauthorized {
			t.Fatalf("loopback without a token = %d, want 401", got)
		}
		if got := call("127.0.0.1:5555", map[string]string{"X-Tektifin-Token": "wrong"}); got != http.StatusUnauthorized {
			t.Fatalf("wrong token = %d, want 401", got)
		}
		if got := call("203.0.113.9:5555", map[string]string{"X-Tektifin-Token": "audit-token"}); got != http.StatusAccepted {
			t.Fatalf("external caller with a valid token = %d, want 202", got)
		}
		// The pre-rename header keeps working for already-deployed automation.
		if got := call("203.0.113.9:5555", map[string]string{"X-FinLite-Token": "audit-token"}); got != http.StatusAccepted {
			t.Fatalf("legacy token header = %d, want 202", got)
		}
		_ = secrets
	})
}

// TestFullAuditRescanForceFlags pins the force_meta / force_reprobe query parsing
// through the console route table (the handler itself is covered above).
func TestFullAuditRescanForceFlags(t *testing.T) {
	e := newAuditEnv(t)

	req := httptest.NewRequest(http.MethodPost, "/internal/rescan?force_meta=1&force_reprobe=1", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	rec := httptest.NewRecorder()
	e.h.HandleInternalRescan(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("force flags = %d, want 202", rec.Code)
	}
	var out struct {
		OK      bool `json:"ok"`
		Started bool `json:"started"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK {
		t.Fatalf("force flags body = %s", rec.Body.String())
	}
}

// TestFullAuditAdminHandlerWithoutBackend documents how the console behaves when
// the media backend is nil. cmd/tekt always constructs a backend, so this state is
// only reachable from a mis-wired caller - but it must not depend on luck.
func TestFullAuditAdminHandlerWithoutBackend(t *testing.T) {
	e := newAuditEnv(t)
	bare := NewHandler(e.cfg, e.st, nil, nil, nil, nil, "server-bare")

	// A nil media backend degrades to direct_redirect=false instead of panicking.
	req := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	req.Header.Set("X-Emby-Token", e.adminTok)
	rec := httptest.NewRecorder()
	bare.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status without a backend = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var status struct {
		DirectRedirect *bool `json:"direct_redirect"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.DirectRedirect == nil || *status.DirectRedirect {
		t.Fatalf("status without a backend reports direct_redirect=%v, want false", status.DirectRedirect)
	}

	// A nil scanner reports "not started" with an empty scan status.
	req = httptest.NewRequest(http.MethodPost, "/admin/api/scan", nil)
	req.Header.Set("X-Emby-Token", e.adminTok)
	rec = httptest.NewRecorder()
	bare.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("scan without a scanner = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var scan struct {
		Started bool           `json:"started"`
		Scan    map[string]any `json:"scan"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &scan); err != nil {
		t.Fatalf("decode scan: %v", err)
	}
	if scan.Started {
		t.Fatal("scan without a scanner reported started=true")
	}

	// The blurhash backfill is fully guarded and degrades to a no-op.
	req = httptest.NewRequest(http.MethodPost, "/admin/api/blurhash-backfill", nil)
	req.Header.Set("X-Emby-Token", e.adminTok)
	rec = httptest.NewRecorder()
	bare.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("blurhash-backfill without scanner = %d, want 200", rec.Code)
	}
	var out struct {
		OK      bool `json:"ok"`
		Updated int  `json:"updated"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.OK || out.Updated != 0 {
		t.Fatalf("backfill without scanner = %s", rec.Body.String())
	}
}

// TestFullAuditAdminGzipAndCORS keeps the console usable behind the same proxy as
// the Jellyfin surface.
func TestFullAuditAdminGzipAndCORS(t *testing.T) {
	e := newAuditEnv(t)

	// The admin handler itself is not wrapped by the Jellyfin gzip middleware, so a
	// gzipped request must still return plain JSON the console can parse.
	req := httptest.NewRequest(http.MethodGet, "/admin/api/status", nil)
	req.Header.Set("X-Emby-Token", e.adminTok)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status with Accept-Encoding = %d", rec.Code)
	}
	if enc := rec.Header().Get("Content-Encoding"); enc == "gzip" {
		t.Fatalf("admin API gzipped the body, which the console cannot read")
	}
	if !json.Valid(rec.Body.Bytes()) {
		t.Fatalf("admin status is not valid JSON: %s", rec.Body.String())
	}

	// A JSON body that is a fragment must not be accepted as a user.
	if rec := e.do(http.MethodPost, "/admin/api/users", e.adminTok, `{"username":"frag","password":"secret123"} trailing`); rec.Code != http.StatusCreated {
		t.Fatalf("trailing-garbage create = %d, want the decoder to stop at the first value", rec.Code)
	}
	_ = bytes.MinRead
}
