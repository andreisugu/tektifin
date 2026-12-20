package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// batch3Env is one movie with a trailer, an extra and a theme song, a pre-generated
// trickplay folder, and three libraries so library restrictions can be proven.
type batch3Env struct {
	h        *Handler
	st       *store.Store
	tok      string // admin session token
	adminID  string
	movie    string
	trailer  string
	extra    string
	theme    string
	movLib   string
	musLib   string
	photLib  string
	themeByt []byte
	tile0    []byte
	tile1    []byte
}

func newBatch3Env(t *testing.T) *batch3Env {
	t.Helper()
	root := t.TempDir()
	env := &batch3Env{
		themeByt: []byte("ID3TEKTIFIN_THEME_MP3_BYTES"),
		tile0:    append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x11}, 64)...),
		tile1:    append([]byte{0xFF, 0xD8, 0xFF, 0xE1}, bytes.Repeat([]byte{0x22}, 96)...),
	}
	files := map[string][]byte{
		"Movies/Film/Film.mkv":                         []byte("MATROSKA_MOCK_VIDEO"),
		"Movies/Film/Film-trailer.mp4":                 []byte("MP4_TRAILER_BYTES"),
		"Movies/Film/Film-makingof.mp4":                []byte("MP4_EXTRA_BYTES"),
		"Music/theme.mp3":                              env.themeByt,
		"Movies/Film/Film.trickplay/320 - 10x10/0.jpg": env.tile0,
		"Movies/Film/Film.trickplay/320 - 10x10/1.jpg": env.tile1,
	}
	for rel, data := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, data, 0o640); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	local, err := storage.NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, _ := st.GetOrCreateServerID()
	env.h = NewHandler(config.DefaultConfig(), st, local, metadata.NewFetcher(t.TempDir(), nil), nil, serverID)
	env.st = st

	admin, err := st.CreateUser("admin", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	if _, err := st.CreateUser("viewer", "secret456", false, "auto"); err != nil {
		t.Fatalf("create viewer: %v", err)
	}

	env.movLib = store.DeterministicID("library:Movies")
	env.musLib = store.DeterministicID("library:Music")
	env.photLib = store.DeterministicID("library:Photos")
	if err := st.SyncLibraries([]store.Library{
		{ID: env.movLib, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: env.musLib, Name: "Music", CollectionType: "music", Prefix: "Music"},
		{ID: env.photLib, Name: "Photos", CollectionType: "photos", Prefix: "Photos"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	env.movie = store.DeterministicID("movie:Movies/Film/Film.mkv")
	env.trailer = store.DeterministicID("trailer:Movies/Film/Film-trailer.mp4")
	env.extra = store.DeterministicID("extra:Movies/Film/Film-makingof.mp4")
	env.theme = store.DeterministicID("theme:Music/theme.mp3")
	seed := []*store.Item{
		{ID: env.movie, LibraryID: env.movLib, ParentID: env.movLib, Kind: "Movie", Name: "Film",
			RelPath: "Movies/Film/Film.mkv", Container: "mkv", SizeBytes: 19, Year: 2024},
		{ID: env.trailer, LibraryID: env.movLib, ParentID: env.movie, Kind: "Trailer", Name: "Film Trailer",
			RelPath: "Movies/Film/Film-trailer.mp4", Container: "mp4", SizeBytes: 17},
		{ID: env.extra, LibraryID: env.movLib, ParentID: env.movie, Kind: "Extra", Name: "Making Of",
			RelPath: "Movies/Film/Film-makingof.mp4", Container: "mp4", SizeBytes: 15},
		{ID: env.theme, LibraryID: env.musLib, ParentID: env.movie, Kind: "ThemeSong", Name: "Film Theme",
			RelPath: "Music/theme.mp3", Container: "mp3", SizeBytes: int64(len(env.themeByt))},
	}
	for _, it := range seed {
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Name, err)
		}
	}

	sess, err := st.CreateSession(admin.ID, "Test", "TestDevice", "dev-batch3", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	env.tok = sess.Token
	env.adminID = admin.ID
	return env
}

func (e *batch3Env) do(t *testing.T, method, path, token string, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	var req *http.Request
	if rdr == nil {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, rdr)
	}
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// sessionFor issues a token for a user created inside a test.
func (e *batch3Env) sessionFor(t *testing.T, userID, device string) string {
	t.Helper()
	sess, err := e.st.CreateSession(userID, "Test", "TestDevice", device, "1.0", false, "")
	if err != nil {
		t.Fatalf("create session for %s: %v", userID, err)
	}
	return sess.Token
}

// --- P1-16: native admin user CRUD ---

func TestAdminUserCRUD(t *testing.T) {
	t.Parallel()
	e := newBatch3Env(t)
	viewer, err := e.st.GetUserByUsername("viewer")
	if err != nil {
		t.Fatalf("get viewer: %v", err)
	}
	viewerTok := e.sessionFor(t, viewer.ID, "dev-viewer")

	t.Run("create", func(t *testing.T) {
		rec := e.do(t, http.MethodPost, "/Users/New", e.tok, `{"Name":"newbie","Password":"secret789"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /Users/New = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var dto UserDto
		if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
			t.Fatalf("decode UserDto: %v", err)
		}
		if dto.Name != "newbie" || dto.Id == "" {
			t.Fatalf("created UserDto = %+v", dto)
		}
		if dto.Policy.IsAdministrator {
			t.Fatal("new user must not be an administrator")
		}
		created, err := e.st.GetUserByID(dto.Id)
		if err != nil {
			t.Fatalf("created user not persisted: %v", err)
		}
		if created.Username != "newbie" || created.PasswordHash == "" {
			t.Fatalf("persisted user = %+v", created)
		}
		if _, err := e.st.AuthenticateUser("newbie", "secret789"); err != nil {
			t.Fatalf("new user cannot log in: %v", err)
		}
	})

	t.Run("create requires admin", func(t *testing.T) {
		rec := e.do(t, http.MethodPost, "/Users/New", viewerTok, `{"Name":"sneaky","Password":"secret789"}`, nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin create = %d, want 403", rec.Code)
		}
		if _, err := e.st.GetUserByUsername("sneaky"); err == nil {
			t.Fatal("non-admin created a user")
		}
	})

	t.Run("short password accepted", func(t *testing.T) {
		rec := e.do(t, http.MethodPost, "/Users/New", e.tok, `{"Name":"shortpw","Password":"abc"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("short password = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		if _, err := e.st.AuthenticateUser("shortpw", "abc"); err != nil {
			t.Fatalf("short password cannot log in: %v", err)
		}
	})

	t.Run("empty name rejected", func(t *testing.T) {
		rec := e.do(t, http.MethodPost, "/Users/New", e.tok, `{"Name":"  ","Password":"secret789"}`, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("empty name = %d, want 400", rec.Code)
		}
	})

	t.Run("policy toggles admin flag", func(t *testing.T) {
		rec := e.do(t, http.MethodPost, "/Users/"+viewer.ID+"/Policy", e.tok, `{"IsAdministrator":true}`, nil)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("promote = %d, want 204 (body=%s)", rec.Code, rec.Body.String())
		}
		got, err := e.st.GetUserByID(viewer.ID)
		if err != nil {
			t.Fatalf("reload viewer: %v", err)
		}
		if !got.IsAdmin {
			t.Fatal("viewer was not promoted to administrator")
		}
		if got.StreamMode != viewer.StreamMode {
			t.Fatalf("promote changed stream mode to %q, want %q", got.StreamMode, viewer.StreamMode)
		}
		// Demote again through the same route.
		rec = e.do(t, http.MethodPost, "/Users/"+viewer.ID+"/Policy", e.tok, `{"IsAdministrator":false}`, nil)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("demote = %d, want 204", rec.Code)
		}
		if got, _ = e.st.GetUserByID(viewer.ID); got.IsAdmin {
			t.Fatal("viewer was not demoted")
		}
	})

	t.Run("policy restores access with EnableAllFolders", func(t *testing.T) {
		// Restricting to a library the movie does not live in must bite immediately.
		rec := e.do(t, http.MethodPost, "/Users/"+viewer.ID+"/Policy", e.tok, `{"EnabledFolders":["`+e.photLib+`"]}`, nil)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("restrict folders = %d, want 204 (body=%s)", rec.Code, rec.Body.String())
		}
		restricted, _ := e.st.GetUserByID(viewer.ID)
		if len(restricted.EnabledLibraries) != 1 || store.NormalizeID(restricted.EnabledLibraries[0]) != store.NormalizeID(e.photLib) {
			t.Fatalf("enabled libraries = %v, want [%s]", restricted.EnabledLibraries, e.photLib)
		}
		if rec := e.do(t, http.MethodGet, "/Items/"+e.movie, viewerTok, "", nil); rec.Code != http.StatusForbidden {
			t.Fatalf("restricted user item read = %d, want 403", rec.Code)
		}

		rec = e.do(t, http.MethodPost, "/Users/"+viewer.ID+"/Policy", e.tok, `{"EnableAllFolders":true}`, nil)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("enable all folders = %d, want 204", rec.Code)
		}
		restored, _ := e.st.GetUserByID(viewer.ID)
		if len(restored.EnabledLibraries) != 0 {
			t.Fatalf("enabled libraries after EnableAllFolders = %v, want empty", restored.EnabledLibraries)
		}
		if rec := e.do(t, http.MethodGet, "/Items/"+e.movie, viewerTok, "", nil); rec.Code != http.StatusOK {
			t.Fatalf("unrestricted user item read = %d, want 200", rec.Code)
		}
	})

	t.Run("policy sets max parental rating", func(t *testing.T) {
		rec := e.do(t, http.MethodPost, "/Users/"+viewer.ID+"/Policy", e.tok, `{"MaxParentalRating":7}`, nil)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("set rating = %d, want 204", rec.Code)
		}
		got, _ := e.st.GetUserByID(viewer.ID)
		if got.MaxParentalRating != 7 {
			t.Fatalf("max parental rating = %d, want 7", got.MaxParentalRating)
		}
		dtoRec := e.do(t, http.MethodGet, "/Users/"+viewer.ID, e.tok, "", nil)
		if dtoRec.Code != http.StatusOK {
			t.Fatalf("get user = %d", dtoRec.Code)
		}
		var dto UserDto
		if err := json.Unmarshal(dtoRec.Body.Bytes(), &dto); err != nil {
			t.Fatalf("decode user: %v", err)
		}
		if dto.Policy.MaxParentalRating == nil || *dto.Policy.MaxParentalRating != 7 {
			t.Fatalf("UserDto MaxParentalRating = %v", dto.Policy.MaxParentalRating)
		}
	})

	t.Run("policy rejects self demotion", func(t *testing.T) {
		rec := e.do(t, http.MethodPost, "/Users/"+e.adminID+"/Policy", e.tok, `{"IsAdministrator":false}`, nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("self demotion = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
		}
		admin, _ := e.st.GetUserByUsername("admin")
		if !admin.IsAdmin {
			t.Fatal("self demotion went through")
		}
	})

	t.Run("policy requires admin", func(t *testing.T) {
		rec := e.do(t, http.MethodPost, "/Users/"+viewer.ID+"/Policy", viewerTok, `{"IsAdministrator":true}`, nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin policy update = %d, want 403", rec.Code)
		}
		got, _ := e.st.GetUserByID(viewer.ID)
		if got.IsAdmin {
			t.Fatal("non-admin promoted itself")
		}
	})

	t.Run("delete", func(t *testing.T) {
		rec := e.do(t, http.MethodPost, "/Users/New", e.tok, `{"Name":"disposable","Password":"secret789"}`, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("create disposable = %d", rec.Code)
		}
		var dto UserDto
		if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
			t.Fatalf("decode: %v", err)
		}
		rec = e.do(t, http.MethodDelete, "/Users/"+dto.Id, e.tok, "", nil)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("delete = %d, want 204 (body=%s)", rec.Code, rec.Body.String())
		}
		if _, err := e.st.GetUserByID(dto.Id); err == nil {
			t.Fatal("user survived DELETE /Users/{uid}")
		}
	})

	t.Run("delete rejects self", func(t *testing.T) {
		rec := e.do(t, http.MethodDelete, "/Users/"+e.adminID, e.tok, "", nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("self delete = %d, want 400", rec.Code)
		}
		if _, err := e.st.GetUserByUsername("admin"); err != nil {
			t.Fatalf("admin account disappeared: %v", err)
		}
	})

	t.Run("delete requires admin", func(t *testing.T) {
		rec := e.do(t, http.MethodDelete, "/Users/"+viewer.ID, viewerTok, "", nil)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin delete = %d, want 403", rec.Code)
		}
		if _, err := e.st.GetUserByID(viewer.ID); err != nil {
			t.Fatalf("viewer was deleted by a non-admin: %v", err)
		}
	})

	t.Run("delete missing", func(t *testing.T) {
		rec := e.do(t, http.MethodDelete, "/Users/"+store.DeterministicID("user:ghost"), e.tok, "", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("delete missing = %d, want 404", rec.Code)
		}
	})
}

// --- P3-6: LocalTrailers, SpecialFeatures, ThemeMedia and /Audio/{id}/stream ---

func TestTrailersExtrasThemes(t *testing.T) {
	t.Parallel()
	e := newBatch3Env(t)
	viewer, err := e.st.GetUserByUsername("viewer")
	if err != nil {
		t.Fatalf("get viewer: %v", err)
	}
	// A user restricted to an unrelated library must be refused by every route.
	if err := e.st.UpdateUserPermissions(viewer.ID, []string{e.photLib}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	viewerTok := e.sessionFor(t, viewer.ID, "dev-viewer")

	decodeItems := func(t *testing.T, rec *httptest.ResponseRecorder) []BaseItemDto {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
		var out []BaseItemDto
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode []BaseItemDto: %v (body=%s)", err, rec.Body.String())
		}
		return out
	}

	t.Run("local trailers", func(t *testing.T) {
		for _, path := range []string{
			"/Items/" + e.movie + "/LocalTrailers",
			"/Users/" + e.adminID + "/Items/" + e.movie + "/LocalTrailers",
		} {
			items := decodeItems(t, e.do(t, http.MethodGet, path, e.tok, "", nil))
			if len(items) != 1 {
				t.Fatalf("%s returned %d trailers, want 1", path, len(items))
			}
			dto := items[0]
			if dto.Id != e.trailer || dto.Type != "Trailer" {
				t.Fatalf("%s dto = {Id:%s Type:%s}", path, dto.Id, dto.Type)
			}
			if dto.MediaType != "Video" {
				t.Fatalf("%s MediaType = %q, want Video", path, dto.MediaType)
			}
			if len(dto.MediaSources) != 1 {
				t.Fatalf("%s MediaSources = %d, want 1", path, len(dto.MediaSources))
			}
			if want := "/Videos/" + e.trailer + "/stream"; !strings.HasPrefix(dto.MediaSources[0].DirectStreamUrl, want) {
				t.Fatalf("%s DirectStreamUrl = %q, want prefix %q", path, dto.MediaSources[0].DirectStreamUrl, want)
			}
			if dto.MediaSources[0].Container != "mp4" {
				t.Fatalf("%s container = %q", path, dto.MediaSources[0].Container)
			}
		}
	})

	t.Run("special features", func(t *testing.T) {
		for _, path := range []string{
			"/Items/" + e.movie + "/SpecialFeatures",
			"/Users/" + e.adminID + "/Items/" + e.movie + "/SpecialFeatures",
		} {
			items := decodeItems(t, e.do(t, http.MethodGet, path, e.tok, "", nil))
			if len(items) != 1 {
				t.Fatalf("%s returned %d extras, want 1", path, len(items))
			}
			dto := items[0]
			if dto.Id != e.extra || dto.Type != "Video" {
				t.Fatalf("%s dto = {Id:%s Type:%s}, want the extra typed Video", path, dto.Id, dto.Type)
			}
			if dto.ExtraType != "Featurette" {
				t.Fatalf("%s ExtraType = %q, want Featurette", path, dto.ExtraType)
			}
			if dto.MediaType != "Video" || len(dto.MediaSources) != 1 {
				t.Fatalf("%s MediaType=%q MediaSources=%d", path, dto.MediaType, len(dto.MediaSources))
			}
		}
	})

	t.Run("theme media", func(t *testing.T) {
		rec := e.do(t, http.MethodGet, "/Items/"+e.movie+"/ThemeMedia", e.tok, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("ThemeMedia = %d (body=%s)", rec.Code, rec.Body.String())
		}
		var body struct {
			ThemeVideosResult     QueryResult
			ThemeSongsResult      QueryResult
			SoundtrackSongsResult QueryResult
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode ThemeMedia: %v (body=%s)", err, rec.Body.String())
		}
		if len(body.ThemeSongsResult.Items) != 1 {
			t.Fatalf("ThemeSongsResult = %d items, want 1 (body=%s)", len(body.ThemeSongsResult.Items), rec.Body.String())
		}
		song := body.ThemeSongsResult.Items[0]
		if song.Id != e.theme || song.Type != "Audio" || song.MediaType != "Audio" {
			t.Fatalf("theme song dto = {Id:%s Type:%s MediaType:%s}", song.Id, song.Type, song.MediaType)
		}
		if song.Container != "mp3" {
			t.Fatalf("theme song container = %q, want mp3", song.Container)
		}
		if len(song.MediaSources) != 1 {
			t.Fatalf("theme song MediaSources = %d, want 1", len(song.MediaSources))
		}
		if want := "/Audio/" + e.theme + "/stream?Static=true"; song.MediaSources[0].DirectStreamUrl != want {
			t.Fatalf("theme song DirectStreamUrl = %q, want %q", song.MediaSources[0].DirectStreamUrl, want)
		}
		if len(body.ThemeVideosResult.Items) != 0 || len(body.SoundtrackSongsResult.Items) != 0 {
			t.Fatal("ThemeVideosResult / SoundtrackSongsResult must stay empty")
		}

		rec = e.do(t, http.MethodGet, "/Items/"+e.movie+"/ThemeSongs", e.tok, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("ThemeSongs = %d", rec.Code)
		}
		var songs QueryResult
		if err := json.Unmarshal(rec.Body.Bytes(), &songs); err != nil {
			t.Fatalf("decode ThemeSongs: %v", err)
		}
		if len(songs.Items) != 1 || songs.Items[0].Id != e.theme {
			t.Fatalf("ThemeSongs items = %+v", songs.Items)
		}
	})

	t.Run("audio stream", func(t *testing.T) {
		rec := e.do(t, http.MethodGet, "/Audio/"+e.theme+"/stream?Static=true", e.tok, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("audio stream = %d (body=%s)", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "audio/mpeg" {
			t.Fatalf("audio Content-Type = %q, want audio/mpeg", ct)
		}
		if !bytes.Equal(rec.Body.Bytes(), e.themeByt) {
			t.Fatalf("audio body = %q, want %q", rec.Body.Bytes(), e.themeByt)
		}
		// The extension-suffixed form clients use for progressive playback routes the same way.
		rec = e.do(t, http.MethodGet, "/Audio/"+e.theme+"/stream.mp3", e.tok, "", nil)
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), e.themeByt) {
			t.Fatalf("stream.mp3 = %d body=%q", rec.Code, rec.Body.Bytes())
		}
	})

	t.Run("restricted user is refused everywhere", func(t *testing.T) {
		for _, path := range []string{
			"/Items/" + e.movie + "/LocalTrailers",
			"/Users/" + viewer.ID + "/Items/" + e.movie + "/LocalTrailers",
			"/Items/" + e.movie + "/SpecialFeatures",
			"/Items/" + e.movie + "/ThemeMedia",
			"/Items/" + e.movie + "/ThemeSongs",
			"/Audio/" + e.theme + "/stream?Static=true",
		} {
			if rec := e.do(t, http.MethodGet, path, viewerTok, "", nil); rec.Code != http.StatusForbidden {
				t.Fatalf("%s for restricted user = %d, want 403", path, rec.Code)
			}
		}
	})

	t.Run("missing parent is 404", func(t *testing.T) {
		ghost := store.DeterministicID("movie:Movies/Ghost/Ghost.mkv")
		for _, path := range []string{
			"/Items/" + ghost + "/LocalTrailers",
			"/Items/" + ghost + "/SpecialFeatures",
			"/Items/" + ghost + "/ThemeMedia",
		} {
			if rec := e.do(t, http.MethodGet, path, e.tok, "", nil); rec.Code != http.StatusNotFound {
				t.Fatalf("%s = %d, want 404", path, rec.Code)
			}
		}
	})
}

// --- P3-7: pre-generated trickplay ---

func TestTrickplay(t *testing.T) {
	t.Parallel()
	e := newBatch3Env(t)
	admin, err := e.st.GetUserByUsername("admin")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	viewer, err := e.st.GetUserByUsername("viewer")
	if err != nil {
		t.Fatalf("get viewer: %v", err)
	}
	if err := e.st.UpdateUserPermissions(viewer.ID, []string{e.photLib}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	viewerTok := e.sessionFor(t, viewer.ID, "dev-viewer")

	t.Run("detail advertises tile sets", func(t *testing.T) {
		rec := e.do(t, http.MethodGet, "/Users/"+admin.ID+"/Items/"+e.movie, e.tok, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("item detail = %d (body=%s)", rec.Code, rec.Body.String())
		}
		var dto BaseItemDto
		if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
			t.Fatalf("decode BaseItemDto: %v", err)
		}
		byWidth, ok := dto.Trickplay[e.movie]
		if !ok {
			t.Fatalf("Trickplay has no entry for the movie: %+v", dto.Trickplay)
		}
		info, ok := byWidth["320"]
		if !ok {
			t.Fatalf("Trickplay[%s] = %+v, want a 320 entry", e.movie, byWidth)
		}
		if info.Width != 320 || info.TileWidth != 10 || info.TileHeight != 10 {
			t.Fatalf("TrickplayInfo = %+v, want width 320 tiles 10x10", info)
		}
		if info.Interval <= 0 {
			t.Fatalf("TrickplayInfo.Interval = %d, want a positive interval", info.Interval)
		}
	})

	t.Run("list queries stay trickplay-free", func(t *testing.T) {
		rec := e.do(t, http.MethodGet, "/Items?ParentId="+e.movLib+"&IncludeItemTypes=Movie", e.tok, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("list = %d", rec.Code)
		}
		var qr QueryResult
		if err := json.Unmarshal(rec.Body.Bytes(), &qr); err != nil {
			t.Fatalf("decode QueryResult: %v", err)
		}
		for _, it := range qr.Items {
			if len(it.Trickplay) != 0 {
				t.Fatalf("list DTO for %s carries Trickplay: %+v", it.Name, it.Trickplay)
			}
		}
	})

	t.Run("tile is served verbatim", func(t *testing.T) {
		// Accept-Encoding is set to prove the JPEG is never gzipped.
		rec := e.do(t, http.MethodGet, "/Videos/"+e.movie+"/Trickplay/320/0.jpg", e.tok, "",
			map[string]string{"Accept-Encoding": "gzip"})
		if rec.Code != http.StatusOK {
			t.Fatalf("tile = %d (body=%s)", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
			t.Fatalf("tile Content-Type = %q, want image/jpeg", ct)
		}
		if enc := rec.Header().Get("Content-Encoding"); enc != "" {
			t.Fatalf("tile Content-Encoding = %q, want none", enc)
		}
		if !bytes.Equal(rec.Body.Bytes(), e.tile0) {
			t.Fatalf("tile body = %d bytes, want the exact %d stored bytes", rec.Body.Len(), len(e.tile0))
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "max-age=86400") {
			t.Fatalf("tile Cache-Control = %q", cc)
		}
		// HEAD must not carry a body but keeps the content type.
		rec = e.do(t, http.MethodHead, "/Videos/"+e.movie+"/Trickplay/320/1.jpg", e.tok, "", nil)
		if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Fatalf("HEAD tile = %d body=%d bytes", rec.Code, rec.Body.Len())
		}
	})

	t.Run("playlist lists the tiles", func(t *testing.T) {
		rec := e.do(t, http.MethodGet, "/Videos/"+e.movie+"/Trickplay/320/tiles.m3u8", e.tok, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("playlist = %d (body=%s)", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if !strings.HasPrefix(body, "#EXTM3U") {
			t.Fatalf("playlist does not start with #EXTM3U: %q", body)
		}
		for _, want := range []string{"0.jpg", "1.jpg", "#EXT-X-ENDLIST", "#EXTINF:"} {
			if !strings.Contains(body, want) {
				t.Fatalf("playlist missing %q: %q", want, body)
			}
		}
	})

	t.Run("invalid tile names are refused", func(t *testing.T) {
		if isTrickplayTileName("../secret.jpg") || isTrickplayTileName("0.jpg/../x") || isTrickplayTileName("a.jpg") || isTrickplayTileName("") {
			t.Fatal("isTrickplayTileName accepted a traversal or non-numeric name")
		}
		if !isTrickplayTileName("12.jpg") {
			t.Fatal("isTrickplayTileName rejected a valid tile")
		}
		// A traversal inside one path segment never reaches storage.
		if rec := e.do(t, http.MethodGet, "/Videos/"+e.movie+"/Trickplay/320/%2e%2e%2fsecret.jpg", e.tok, "", nil); rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
			t.Fatalf("traversal tile = %d, want 400 or 404", rec.Code)
		}
		if rec := e.do(t, http.MethodGet, "/Videos/"+e.movie+"/Trickplay/320/0.png", e.tok, "", nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("0.png = %d, want 400", rec.Code)
		}
	})

	t.Run("unknown width and item are 404", func(t *testing.T) {
		if rec := e.do(t, http.MethodGet, "/Videos/"+e.movie+"/Trickplay/640/0.jpg", e.tok, "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("unknown width = %d, want 404", rec.Code)
		}
		if rec := e.do(t, http.MethodGet, "/Videos/"+e.movie+"/Trickplay/320/9.jpg", e.tok, "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("missing tile = %d, want 404", rec.Code)
		}
		ghost := store.DeterministicID("movie:Movies/Ghost/Ghost.mkv")
		if rec := e.do(t, http.MethodGet, "/Videos/"+ghost+"/Trickplay/320/0.jpg", e.tok, "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("missing item = %d, want 404", rec.Code)
		}
	})

	t.Run("restricted user is refused", func(t *testing.T) {
		if rec := e.do(t, http.MethodGet, "/Videos/"+e.movie+"/Trickplay/320/0.jpg", viewerTok, "", nil); rec.Code != http.StatusForbidden {
			t.Fatalf("restricted tile = %d, want 403", rec.Code)
		}
		if rec := e.do(t, http.MethodGet, "/Videos/"+e.movie+"/Trickplay/320/tiles.m3u8", viewerTok, "", nil); rec.Code != http.StatusForbidden {
			t.Fatalf("restricted playlist = %d, want 403", rec.Code)
		}
	})

	t.Run("item without trickplay folder", func(t *testing.T) {
		if rec := e.do(t, http.MethodGet, "/Videos/"+e.trailer+"/Trickplay/320/0.jpg", e.tok, "", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("trailer trickplay = %d, want 404", rec.Code)
		}
		rec := e.do(t, http.MethodGet, "/Users/"+admin.ID+"/Items/"+e.trailer, e.tok, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("trailer detail = %d", rec.Code)
		}
		var dto BaseItemDto
		if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(dto.Trickplay) != 0 {
			t.Fatalf("trailer advertises trickplay: %+v", dto.Trickplay)
		}
	})
}
