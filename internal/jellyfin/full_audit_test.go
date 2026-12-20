package jellyfin

// Full-surface Jellyfin 10.10 audit. The environment below is a real scanned
// LocalFS library served by the real Handler over httptest, with a real SQLite
// store and a metadata fetcher pointed at a local 404 server, so every assertion
// exercises the production probe -> SQLite -> DTO -> HTTP path with no mocks in
// between. Two users share the server: an unrestricted admin and a restricted
// child (one library, parental cap 5, HidePlayedInLatest).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// auditFixture is one scanned tree plus every handler-level handle a subtest needs.
type auditFixture struct {
	h       *Handler
	st      *store.Store
	dav     *storage.LocalFS
	cfg     *config.Config
	tok     string // admin token
	admin   *store.User
	kid     *store.User
	tween   *store.User
	kidTok  string
	tweenTo string
	showLib string
	movie   string
	showLab string

	kidSeries     *store.Item
	grownSeries   *store.Item
	kidSeason     *store.Item
	kidEp         *store.Item
	kidEp2        *store.Item
	grownEp       *store.Item
	bigMovie      *store.Item
	familyMovie   *store.Item
	movieTrailer  *store.Item
	movieExtra    *store.Item
	movieTheme    *store.Item
	episodeSubIdx int

	// rawSeriesRating keeps the rating the scan produced before the audit seeds
	// explicit values, so the NFO-rating gap can be pinned.
	rawSeriesRating float64
}

// newAuditFixture builds the library, scans it, seeds facets and creates the users.
func newAuditFixture(t *testing.T) *auditFixture {
	t.Helper()
	root := t.TempDir()
	media := filepath.Join(root, "media")
	data := filepath.Join(root, "data")

	kidPoster := tinyJPEG(t, 8, 8, 0x21)
	backdrop := tinyJPEG(t, 16, 9, 0x42)
	tile := tinyJPEG(t, 16, 16, 0x60)

	files := map[string][]byte{
		// --- Kid Show (TV-PG) ---------------------------------------------------
		"Shows/Kid Show/tvshow.nfo": []byte(`<?xml version="1.0" encoding="utf-8"?>
<tvshow><title>Kid Show</title><plot>A friendly audited show.</plot><year>2021</year>
<genre>Animation</genre><genre>Comedy</genre><studio>Kid Studio</studio><tag>family</tag>
<mpaa>TV-PG</mpaa><rating>7.5</rating><premiered>2021-04-01</premiered>
<imdbid>tt1111111</imdbid><tmdbid>2222</tmdbid></tvshow>`),
		"Shows/Kid Show/poster.jpg":                kidPoster,
		"Shows/Kid Show/backdrop.jpg":              backdrop,
		"Shows/Kid Show/logo.png":                  backdrop,
		"Shows/Kid Show/season01-poster.jpg":       kidPoster,
		"Shows/Kid Show/theme.mp3":                 []byte("ID3AUDIT_KID_THEME"),
		"Shows/Kid Show/Trailers/Teaser.mp4":       e2eMP4(t, 60_000, e2eVideoTrak(t, "avc1", 1280, 720, 8), nil, 0),
		"Shows/Kid Show/Featurettes/Making Of.mp4": e2eMP4(t, 120_000, e2eVideoTrak(t, "avc1", 640, 360, 8), nil, 0),
		// 2160p HDR primary with an Intro chapter and a sidecar subtitle.
		"Shows/Kid Show/Season 01/Kid Show S01E01 2160p.mp4": e2eMP4(t, 300_000,
			e2eVideoTrak(t, "hvc1", 3840, 2160, 10, e2eColr(9, 16)),
			[]e2eChapter{{startTicks: 0, name: "Intro"}, {startTicks: 90 * 10_000_000, name: "Episode"}}, 8192),
		"Shows/Kid Show/Season 01/Kid Show S01E01 1080p.mkv":    []byte("MATROSKA_KID_1080P_MOCK"),
		"Shows/Kid Show/Season 01/Kid Show S01E01 2160p.en.srt": []byte("1\r\n00:00:01,000 --> 00:00:03,000\r\nAudited line\r\n"),
		"Shows/Kid Show/Season 01/Kid Show S01E01 2160p.nfo": []byte(`<?xml version="1.0" encoding="utf-8"?>
<episodedetails><title>Kid Pilot</title><plot>Opening episode.</plot><aired>2021-04-02</aired><rating>7.1</rating></episodedetails>`),
		"Shows/Kid Show/Season 01/Kid Show S01E02 2160p.mp4": e2eMP4(t, 310_000,
			e2eVideoTrak(t, "hvc1", 1920, 1080, 10), nil, 4096),

		// --- Grown Show (TV-MA) -------------------------------------------------
		"Shows/Grown Show/tvshow.nfo": []byte(`<?xml version="1.0" encoding="utf-8"?>
<tvshow><title>Grown Show</title><plot>A mature audited show.</plot><year>2019</year>
<genre>Drama</genre><studio>Grown Studio</studio><tag>mature</tag>
<mpaa>TV-MA</mpaa><rating>8.2</rating></tvshow>`),
		"Shows/Grown Show/poster.jpg": kidPoster,
		"Shows/Grown Show/Season 01/Grown Show S01E01 2160p.mp4": e2eMP4(t, 180_000,
			e2eVideoTrak(t, "hvc1", 3840, 2160, 10), nil, 4096),

		// --- Big Film (R) -------------------------------------------------------
		"Movies/Big Film (2023)/Big Film (2023).mp4": e2eMP4(t, 7_200_000,
			e2eVideoTrak(t, "hvc1", 3840, 2160, 10, e2eColr(9, 16)),
			[]e2eChapter{{startTicks: 0, name: "Intro"}, {startTicks: 600 * 10_000_000, name: "Main"}}, 16384),
		"Movies/Big Film (2023)/Big Film (2023) 1080p.mkv": []byte("MATROSKA_BIG_1080P_MOCK"),
		"Movies/Big Film (2023)/Big Film (2023).nfo": []byte(`<?xml version="1.0" encoding="utf-8"?>
<movie><title>Big Film</title><plot>An audited heist.</plot><year>2023</year>
<genre>Action</genre><genre>Drama</genre><studio>Big Studio</studio><tag>heist</tag>
<mpaa>R</mpaa><rating>7.9</rating><premiered>2023-06-01</premiered>
<imdbid>tt3333333</imdbid><tmdbid>4444</tmdbid></movie>`),
		"Movies/Big Film (2023)/poster.jpg":                                  tinyJPEG(t, 10, 15, 0x11),
		"Movies/Big Film (2023)/backdrop.jpg":                                backdrop,
		"Movies/Big Film (2023)/theme.mp3":                                   []byte("ID3AUDIT_MOVIE_THEME"),
		"Movies/Big Film (2023)/Trailers/Teaser.mp4":                         e2eMP4(t, 60_000, e2eVideoTrak(t, "hvc1", 1920, 1080, 10), nil, 0),
		"Movies/Big Film (2023)/Featurettes/Making Of.mp4":                   e2eMP4(t, 300_000, e2eVideoTrak(t, "avc1", 1280, 720, 8), nil, 0),
		"Movies/Big Film (2023)/Big Film (2023).trickplay/320 - 10x10/0.jpg": tile,
		"Movies/Big Film (2023)/Big Film (2023).trickplay/640 - 5x5/0.jpg":   tile,
		"Movies/Big Film (2023)/Big Film (2023).en.srt":                      []byte("1\n00:00:02,000 --> 00:00:04,000\nMovie line\n"),

		// --- Family Film (PG) ---------------------------------------------------
		"Movies/Family Film (2020)/Family Film (2020).mp4": e2eMP4(t, 6_000_000,
			e2eVideoTrak(t, "avc1", 1280, 720, 8), nil, 4096),
		"Movies/Family Film (2020)/Family Film (2020).nfo": []byte(`<?xml version="1.0" encoding="utf-8"?>
<movie><title>Family Film</title><plot>An audited family outing.</plot><year>2020</year>
<genre>Animation</genre><genre>Drama</genre><studio>Kid Studio</studio><mpaa>PG</mpaa><rating>6.5</rating>
<premiered>2020-12-01</premiered></movie>`),
		"Movies/Family Film (2020)/poster.jpg": tinyJPEG(t, 12, 18, 0x33),
	}
	for rel, data := range files {
		full := filepath.Join(media, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, data, 0o640); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	local, err := storage.NewLocalFS(media)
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

	upstream := httptest.NewServer(http.HandlerFunc(http.NotFound))
	t.Cleanup(upstream.Close)
	fetcher := metadata.NewFetcher(filepath.Join(data, "images"), nil)
	fetcher.SetLocalTestServer(upstream.URL)
	if err := os.MkdirAll(filepath.Join(data, "images"), 0o750); err != nil {
		t.Fatalf("mkdir images: %v", err)
	}
	scanner := metadata.NewScanner(st, local, fetcher)
	if err := scanner.ScanSync(context.Background(), false); err != nil {
		t.Fatalf("scan: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.ServerName = "Tektifin"
	cfg.DataDir = data
	cfg.Libraries = []config.LibraryConfig{
		{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(cfg, st, local, fetcher, scanner, serverID)
	t.Cleanup(h.Close)

	f := &auditFixture{h: h, st: st, dav: local, cfg: cfg, showLib: showLib, movie: movieLib, showLab: "Shows"}
	f.admin = auditCreateUser(t, st, h, "alice", "secret123", true)
	f.kid = auditCreateUser(t, st, h, "kid", "kidpass1", false)
	f.tween = auditCreateUser(t, st, h, "tween", "tweenpass", false)
	f.tok = auditSession(t, st, f.admin, "Audit", "AdminBox", "dev-admin")
	f.kidTok = auditSession(t, st, f.kid, "Audit", "KidBox", "dev-kid")
	f.tweenTo = auditSession(t, st, f.tween, "Audit", "TweenBox", "dev-tween")

	// Restricted child: one library, parental cap 5 (PG / TV-PG), hide played in latest.
	if err := st.UpdateUserPermissions(f.kid.ID, []string{showLib}, 5); err != nil {
		t.Fatalf("restrict kid: %v", err)
	}
	if err := st.UpdateUserHomePrefs(f.kid.ID, nil, nil, boolPtr(true)); err != nil {
		t.Fatalf("kid home prefs: %v", err)
	}
	// Rating-only restriction on top of full library access proves the parental
	// cap is enforced independently of the library ACL.
	if err := st.UpdateUserPermissions(f.tween.ID, nil, 5); err != nil {
		t.Fatalf("restrict tween: %v", err)
	}

	f.auditLoadItems(t)
	f.rawSeriesRating = f.kidSeries.Rating
	f.auditSeedFacets(t)
	return f
}

func boolPtr(v bool) *bool { return &v }

// auditCreateUser creates a user directly in the store (the API path is covered
// separately by the admin/policy tests).
func auditCreateUser(t *testing.T, st *store.Store, h *Handler, name, pass string, admin bool) *store.User {
	t.Helper()
	u, err := st.CreateUser(name, pass, admin, "auto")
	if err != nil {
		t.Fatalf("create user %s: %v", name, err)
	}
	return u
}

func auditSession(t *testing.T, st *store.Store, u *store.User, client, device, deviceID string) string {
	t.Helper()
	sess, err := st.CreateSession(u.ID, client, device, deviceID, "1.0", false, "")
	if err != nil {
		t.Fatalf("create session for %s: %v", u.Username, err)
	}
	return sess.Token
}

// auditLoadItems resolves the scanned items the subtests assert on.
func (f *auditFixture) auditLoadItems(t *testing.T) {
	t.Helper()
	byKind := func(kind string) []*store.Item {
		var out []*store.Item
		for _, libID := range []string{f.showLib, f.movie} {
			byID, err := f.st.ListItemsByLibrary(libID)
			if err != nil {
				t.Fatalf("list library %s: %v", libID, err)
			}
			for _, it := range byID {
				if it.Kind == kind {
					out = append(out, it)
				}
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
		return out
	}
	for _, it := range byKind("Series") {
		switch it.Name {
		case "Kid Show":
			f.kidSeries = it
		case "Grown Show":
			f.grownSeries = it
		}
	}
	if f.kidSeries == nil || f.grownSeries == nil {
		t.Fatalf("series not discovered: kid=%v grown=%v", f.kidSeries, f.grownSeries)
	}
	for _, it := range byKind("Episode") {
		switch {
		case it.SeriesID == f.kidSeries.ID && it.EpisodeNum == 1:
			f.kidEp = it
		case it.SeriesID == f.kidSeries.ID && it.EpisodeNum == 2:
			f.kidEp2 = it
		case it.SeriesID == f.grownSeries.ID:
			f.grownEp = it
		}
	}
	if f.kidEp == nil || f.kidEp2 == nil || f.grownEp == nil {
		t.Fatalf("episodes not discovered: e1=%v e2=%v grown=%v", f.kidEp, f.kidEp2, f.grownEp)
	}
	for _, it := range byKind("Season") {
		if it.SeriesID == f.kidSeries.ID {
			f.kidSeason = it
		}
	}
	if f.kidSeason == nil {
		t.Fatal("season not discovered")
	}
	for _, it := range byKind("Movie") {
		switch it.Name {
		case "Big Film":
			f.bigMovie = it
		case "Family Film":
			f.familyMovie = it
		}
	}
	if f.bigMovie == nil || f.familyMovie == nil {
		t.Fatalf("movies not discovered: big=%v family=%v", f.bigMovie, f.familyMovie)
	}
	for _, it := range byKind("Trailer") {
		if it.ParentID == f.bigMovie.ID {
			f.movieTrailer = it
		}
	}
	for _, it := range byKind("Extra") {
		if it.ParentID == f.bigMovie.ID {
			f.movieExtra = it
		}
	}
	for _, it := range byKind("ThemeSong") {
		if it.ParentID == f.bigMovie.ID {
			f.movieTheme = it
		}
	}
	if f.movieTrailer == nil || f.movieExtra == nil || f.movieTheme == nil {
		t.Fatalf("movie extras incomplete: trailer=%v extra=%v theme=%v", f.movieTrailer, f.movieExtra, f.movieTheme)
	}

	streams, err := f.st.GetMediaStreams(f.kidEp.ID)
	if err != nil {
		t.Fatalf("episode streams: %v", err)
	}
	f.episodeSubIdx = -1
	for _, s := range streams {
		if s.StreamType == "Subtitle" && s.IsExternal {
			f.episodeSubIdx = s.StreamIndex
		}
	}
	if f.episodeSubIdx < 0 {
		t.Fatalf("sidecar subtitle not registered: %+v", streams)
	}
}

// auditSeedFacets adds people (which NFO files cannot carry) so the person
// filters have real facet rows to hit.
func (f *auditFixture) auditSeedFacets(t *testing.T) {
	t.Helper()
	seed := func(it *store.Item, people []store.Person, rating float64) {
		fresh, err := f.st.GetItem(it.ID, "", false)
		if err != nil {
			t.Fatalf("reload %s: %v", it.Name, err)
		}
		if people != nil {
			fresh.People = people
		}
		fresh.Rating = rating
		if err := f.st.UpsertItem(fresh); err != nil {
			t.Fatalf("seed facets for %s: %v", it.Name, err)
		}
	}
	seed(f.kidSeries, []store.Person{{Name: "Pat Actor", Role: "Host", Type: "Actor"}}, 7.5)
	seed(f.grownSeries, []store.Person{{Name: "Riley Star", Role: "Lead", Type: "Actor"}}, 8.2)
	seed(f.bigMovie, []store.Person{
		{Name: "Riley Star", Role: "Thief", Type: "Actor"},
		{Name: "Dana Director", Role: "Director", Type: "Director"},
	}, 7.9)
	seed(f.familyMovie, nil, 6.5)
}

// do performs one authenticated (or anonymous) request through the real handler.
func (f *auditFixture) do(method, path, token, body string) *httptest.ResponseRecorder {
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
	f.h.ServeHTTP(rec, req)
	return rec
}

// getJSON requires a 200 and decodes the body.
func (f *auditFixture) getJSON(t *testing.T, path, token string, out any) {
	t.Helper()
	rec := f.do(http.MethodGet, path, token, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200 (body=%s)", path, rec.Code, auditTruncate(rec.Body.String()))
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("decode GET %s: %v (body=%s)", path, err, auditTruncate(rec.Body.String()))
		}
	}
}

// idsOf performs a query and returns the item IDs in response order.
func (f *auditFixture) idsOf(t *testing.T, path, token string) []string {
	t.Helper()
	var qr QueryResult
	f.getJSON(t, path, token, &qr)
	out := make([]string, 0, len(qr.Items))
	for _, it := range qr.Items {
		out = append(out, it.Id)
	}
	return out
}

func auditTruncate(s string) string {
	if len(s) > 400 {
		return s[:400] + "..."
	}
	return s
}

// --- Public surface, aliases and CORS ---------------------------------------

// TestFullAuditPublicSurface pins every unauthenticated endpoint and the
// /emby and /jellyfin aliases clients probe during discovery.
func TestFullAuditPublicSurface(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	t.Run("healthz and ping", func(t *testing.T) {
		rec := f.do(http.MethodGet, "/healthz", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("/healthz = %d", rec.Code)
		}
		var health map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &health); err != nil {
			t.Fatalf("decode healthz: %v", err)
		}
		if health["ok"] != true || health["server"] != "Tektifin" {
			t.Fatalf("healthz = %v", health)
		}

		rec = f.do(http.MethodGet, "/System/Ping", "", "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Jellyfin Server") {
			t.Fatalf("/System/Ping = %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("system info public", func(t *testing.T) {
		var info PublicSystemInfo
		f.getJSON(t, "/System/Info/Public", "", &info)
		if info.ServerName != "Tektifin" || info.ProductName != "Jellyfin Server" {
			t.Fatalf("public info = %+v", info)
		}
		if !strings.HasPrefix(info.Version, "10.10") {
			t.Fatalf("Version = %q, want a 10.10.x string", info.Version)
		}
		if info.Id == "" || !info.StartupWizardCompleted {
			t.Fatalf("public info identity = %+v", info)
		}
	})

	t.Run("branding", func(t *testing.T) {
		var branding map[string]any
		f.getJSON(t, "/Branding/Configuration", "", &branding)
		if _, ok := branding["LoginDisclaimer"]; !ok {
			t.Fatalf("branding = %v", branding)
		}
		for _, path := range []string{"/Branding/Css", "/Branding/Css.css"} {
			rec := f.do(http.MethodGet, path, "", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s = %d", path, rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
				t.Fatalf("%s Content-Type = %q", path, ct)
			}
		}
	})

	t.Run("quick connect enabled", func(t *testing.T) {
		rec := f.do(http.MethodGet, "/QuickConnect/Enabled", "", "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "true") {
			t.Fatalf("/QuickConnect/Enabled = %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("users public", func(t *testing.T) {
		// New Jellyfin users default to IsHidden=true, so /Users/Public starts empty.
		var hidden []UserDto
		f.getJSON(t, "/Users/Public", "", &hidden)
		if len(hidden) != 0 {
			t.Fatalf("public users = %d, want 0 with default hidden users", len(hidden))
		}
		for _, uid := range []string{f.admin.ID, f.kid.ID, f.tween.ID} {
			if rec := f.do(http.MethodPost, "/Users/"+uid+"/Policy", f.tok, `{"IsHidden":false}`); rec.Code != http.StatusNoContent {
				t.Fatalf("unhide %s = %d %s", uid, rec.Code, rec.Body.String())
			}
		}
		var users []UserDto
		f.getJSON(t, "/Users/Public", "", &users)
		if len(users) != 3 {
			t.Fatalf("public users = %d, want 3", len(users))
		}
		seen := map[string]bool{}
		for _, u := range users {
			seen[u.Name] = true
			if u.HasPassword != true {
				t.Fatalf("user %s HasPassword = %v", u.Name, u.HasPassword)
			}
		}
		if !seen["alice"] || !seen["kid"] || !seen["tween"] {
			t.Fatalf("public users = %v", seen)
		}
	})

	t.Run("hidden public users", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.HidePublicUsers = true
		cfg.DataDir = t.TempDir()
		hidden := NewHandler(cfg, f.st, f.dav, nil, nil, "server-hidden")
		t.Cleanup(hidden.Close)
		rec := httptest.NewRecorder()
		hidden.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/Users/Public", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("hidden /Users/Public = %d", rec.Code)
		}
		if strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("hidden /Users/Public leaked users: %s", rec.Body.String())
		}
	})

	t.Run("localization catalogs require a token", func(t *testing.T) {
		// Jellyfin also serves these to authenticated clients only.
		for _, kind := range []string{"countries", "cultures", "parentalratings"} {
			var out []any
			f.getJSON(t, "/Localization/"+kind, f.tok, &out)
			if len(out) == 0 {
				t.Fatalf("/Localization/%s returned an empty catalog", kind)
			}
			if rec := f.do(http.MethodGet, "/Localization/"+kind, "", ""); rec.Code != http.StatusUnauthorized {
				t.Fatalf("anonymous /Localization/%s = %d, want 401", kind, rec.Code)
			}
		}
	})

	t.Run("emby and jellyfin path aliases", func(t *testing.T) {
		for _, prefix := range []string{"/emby", "/jellyfin"} {
			rec := f.do(http.MethodGet, prefix+"/healthz", "", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s/healthz = %d", prefix, rec.Code)
			}
			var info PublicSystemInfo
			rec = f.do(http.MethodGet, prefix+"/System/Info/Public", "", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s/System/Info/Public = %d", prefix, rec.Code)
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || info.ServerName == "" {
				t.Fatalf("%s public info = %v (%v)", prefix, info, err)
			}
		}
	})

	t.Run("cors preflight", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/Users", nil)
		req.Header.Set("Origin", "https://client.example")
		req.Header.Set("Access-Control-Request-Method", "GET")
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("OPTIONS /Users = %d, want 204", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Fatalf("Allow-Origin = %q, want *", got)
		}
		if !strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "X-Emby-Token") {
			t.Fatalf("Allow-Headers = %q", rec.Header().Get("Access-Control-Allow-Headers"))
		}
	})
}

// --- Authentication, tokens and logout --------------------------------------

// TestFullAuditAuthentication covers every token transport, the login rate limit
// surface and immediate logout invalidation.
func TestFullAuditAuthentication(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	t.Run("authenticate by name", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"kid","Pw":"kidpass1"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
		}
		var res AuthenticationResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode login: %v", err)
		}
		if res.AccessToken == "" || res.User.Id != f.kid.ID || res.ServerId == "" {
			t.Fatalf("login result = %+v", res)
		}
		if res.SessionInfo.Id == "" {
			t.Fatalf("login session = %+v", res.SessionInfo)
		}
		// The minted token must authenticate immediately.
		rec = f.do(http.MethodGet, "/Users/Me", res.AccessToken, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("/Users/Me with a fresh token = %d", rec.Code)
		}

		// Password field alias and MediaBrowser Authorization header.
		req := httptest.NewRequest(http.MethodPost, "/Users/AuthenticateByName", strings.NewReader(`{"Username":"alice","Password":"secret123"}`))
		req.Header.Set("Authorization", `MediaBrowser Client="Audit", Device="Box", DeviceId="dev-auth", Version="1.0"`)
		rec = httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("login with Password+Authorization = %d %s", rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode second login: %v", err)
		}
		if res.SessionInfo.DeviceName != "Box" || res.SessionInfo.Client != "Audit" {
			t.Fatalf("session did not record the client headers: %+v", res.SessionInfo)
		}
	})

	t.Run("wrong password and malformed body", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"kid","Pw":"nope"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong password = %d, want 401", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"ghost","Pw":"whatever"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("unknown user = %d, want 401", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/AuthenticateByName", "", `not json`); rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed login = %d, want 400", rec.Code)
		}
	})

	t.Run("token transports", func(t *testing.T) {
		cases := []struct{ name, path string }{
			{"query api_key", "/Users/Me?api_key=" + f.tok},
			{"query ApiKey", "/Users/Me?ApiKey=" + f.tok},
			{"query token", "/Users/Me?token=" + f.tok},
		}
		for _, tc := range cases {
			if rec := f.do(http.MethodGet, tc.path, "", ""); rec.Code != http.StatusOK {
				t.Fatalf("%s = %d, want 200", tc.name, rec.Code)
			}
		}
		req := httptest.NewRequest(http.MethodGet, "/Users/Me", nil)
		req.Header.Set("X-MediaBrowser-Token", f.tok)
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("X-MediaBrowser-Token = %d", rec.Code)
		}
		req = httptest.NewRequest(http.MethodGet, "/Users/Me", nil)
		req.Header.Set("Authorization", `MediaBrowser Client="Audit", Token="`+f.tok+`"`)
		rec = httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Authorization Token= = %d", rec.Code)
		}
	})

	t.Run("bogus token is rejected", func(t *testing.T) {
		for _, token := range []string{"deadbeef", strings.Repeat("0", 64), strings.ToUpper(f.tok)} {
			if rec := f.do(http.MethodGet, "/Users/Me", token, ""); rec.Code != http.StatusUnauthorized {
				t.Fatalf("token %q = %d, want 401", token, rec.Code)
			}
		}
	})

	t.Run("logout invalidates the token at once", func(t *testing.T) {
		tok := auditSession(t, f.st, f.kid, "Audit", "LogoutBox", "dev-logout")
		if rec := f.do(http.MethodGet, "/Users/Me", tok, ""); rec.Code != http.StatusOK {
			t.Fatalf("fresh session = %d", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Sessions/Logout", tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("logout = %d, want 204", rec.Code)
		}
		if rec := f.do(http.MethodGet, "/Users/Me", tok, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("post-logout token = %d, want 401", rec.Code)
		}
	})

	t.Run("every protected route requires a token", func(t *testing.T) {
		protected := []struct{ method, path string }{
			{http.MethodGet, "/Users"},
			{http.MethodGet, "/Users/Me"},
			{http.MethodGet, "/Users/" + f.kid.ID},
			{http.MethodGet, "/Users/" + f.kid.ID + "/Items"},
			{http.MethodGet, "/Users/" + f.kid.ID + "/Views"},
			{http.MethodGet, "/Items"},
			{http.MethodGet, "/Items/" + f.bigMovie.ID},
			{http.MethodGet, "/Items/" + f.bigMovie.ID + "/PlaybackInfo"},
			{http.MethodGet, "/Items/Counts"},
			{http.MethodGet, "/Items/Root"},
			{http.MethodGet, "/Items/Suggestions"},
			{http.MethodGet, "/Items/Filters"},
			{http.MethodGet, "/Items/Filters2"},
			{http.MethodGet, "/Shows/NextUp"},
			{http.MethodGet, "/Shows/Upcoming"},
			{http.MethodGet, "/Shows/" + f.kidSeries.ID + "/Seasons"},
			{http.MethodGet, "/Shows/" + f.kidSeries.ID + "/Episodes"},
			{http.MethodGet, "/Movies/Recommendations"},
			{http.MethodGet, "/Genres"},
			{http.MethodGet, "/Persons"},
			{http.MethodGet, "/Studios"},
			{http.MethodGet, "/Search/Hints"},
			{http.MethodGet, "/MediaSegments/" + f.kidEp.ID},
			{http.MethodGet, "/Sessions"},
			{http.MethodGet, "/Devices"},
			{http.MethodGet, "/DisplayPreferences/abc"},
			{http.MethodGet, "/Playlists"},
			{http.MethodGet, "/Collections"},
			{http.MethodGet, "/System/Info"},
			{http.MethodGet, "/System/Info/Storage"},
			{http.MethodGet, "/System/Endpoint"},
			{http.MethodGet, "/Plugins"},
			{http.MethodGet, "/ScheduledTasks"},
			{http.MethodGet, "/Library/VirtualFolders"},
			{http.MethodGet, "/Library/MediaFolders"},
			{http.MethodGet, "/UserViews"},
			{http.MethodGet, "/UserItems/Resume"},
			{http.MethodGet, "/Items/Latest"},
			{http.MethodGet, "/Videos/" + f.bigMovie.ID + "/stream"},
			{http.MethodGet, "/Videos/" + f.bigMovie.ID + "/Trickplay/320/0.jpg"},
			{http.MethodGet, "/Audio/" + f.movieTheme.ID + "/stream"},
			{http.MethodGet, "/Items/" + f.bigMovie.ID + "/Download"},
			{http.MethodGet, "/Items/" + f.bigMovie.ID + "/LocalTrailers"},
			{http.MethodGet, "/Items/" + f.bigMovie.ID + "/SpecialFeatures"},
			{http.MethodGet, "/Items/" + f.bigMovie.ID + "/ThemeMedia"},
			{http.MethodGet, "/Items/" + f.bigMovie.ID + "/Images"},
			{http.MethodGet, "/Items/" + f.bigMovie.ID + "/ExternalIdInfos"},
			{http.MethodGet, "/Items/" + f.bigMovie.ID + "/Ancestors"},
			{http.MethodGet, "/UserItems/" + f.bigMovie.ID + "/UserData"},
			{http.MethodGet, "/Localization/Countries"},
			{http.MethodPost, "/Sessions/Playing"},
			{http.MethodPost, "/Sessions/Playing/Stopped"},
			{http.MethodPost, "/Library/Refresh"},
			{http.MethodPost, "/Items/" + f.bigMovie.ID},
			{http.MethodGet, "/socket"},
		}
		for _, tc := range protected {
			rec := f.do(tc.method, tc.path, "", "")
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("anonymous %s %s = %d, want 401", tc.method, tc.path, rec.Code)
			}
		}
	})
}

// --- Quick Connect (full four step flow) ------------------------------------

// TestFullAuditQuickConnect walks the TV sign-in flow end to end, including the
// single-use secret and every failure branch.
func TestFullAuditQuickConnect(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	var secret, code string
	t.Run("initiate", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/QuickConnect/Initiate", nil)
		req.Header.Set("X-Emby-Authorization", `MediaBrowser Client="TV", Device="Living Room", DeviceId="dev-tv", Version="2.0"`)
		rec := httptest.NewRecorder()
		f.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("initiate = %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Authenticated bool
			Secret        string
			Code          string
			DeviceId      string
			DeviceName    string
			AppName       string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode initiate: %v", err)
		}
		if out.Authenticated {
			t.Fatal("a fresh quick connect challenge is already authenticated")
		}
		if len(out.Code) != 6 {
			t.Fatalf("Code = %q, want 6 digits", out.Code)
		}
		if _, err := strconv.Atoi(out.Code); err != nil {
			t.Fatalf("Code = %q is not numeric", out.Code)
		}
		if out.Secret == "" || out.DeviceId != "dev-tv" || out.DeviceName != "Living Room" || out.AppName != "TV" {
			t.Fatalf("initiate payload = %+v", out)
		}
		secret, code = out.Secret, out.Code
	})

	t.Run("authorize", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/QuickConnect/Authorize?code=000000", f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("authorize with a wrong code = %d, want 404", rec.Code)
		}
		rec := f.do(http.MethodPost, "/QuickConnect/Authorize?code="+code, f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("authorize = %d %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "true") {
			t.Fatalf("authorize body = %s, want true", rec.Body.String())
		}
		// The JSON body shape is also accepted.
		rec = f.do(http.MethodPost, "/QuickConnect/Authorize", f.tok, `{"Code":"999999"}`)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("authorize with an unknown body code = %d, want 404", rec.Code)
		}
	})

	t.Run("connect reflects the authorization", func(t *testing.T) {
		var out struct {
			Authenticated bool
			Secret        string
			Code          string
		}
		f.getJSON(t, "/QuickConnect/Connect?secret="+secret, "", &out)
		if !out.Authenticated || out.Secret != secret || out.Code != code {
			t.Fatalf("connect = %+v", out)
		}
		if rec := f.do(http.MethodGet, "/QuickConnect/Connect?secret=unknown-secret", "", ""); rec.Code != http.StatusNotFound {
			t.Fatalf("connect with an unknown secret = %d, want 404", rec.Code)
		}
	})

	var token string
	t.Run("exchange the secret for a session", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Users/AuthenticateWithQuickConnect", "", `{"Secret":"`+secret+`"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("authenticate with quick connect = %d %s", rec.Code, rec.Body.String())
		}
		var res AuthenticationResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode quick connect login: %v", err)
		}
		if res.AccessToken == "" || res.User.Id != f.admin.ID {
			t.Fatalf("quick connect session = %+v", res)
		}
		token = res.AccessToken
		if rec := f.do(http.MethodGet, "/Users/Me", token, ""); rec.Code != http.StatusOK {
			t.Fatalf("quick connect token = %d", rec.Code)
		}
		// The secret is single use.
		if rec := f.do(http.MethodPost, "/Users/AuthenticateWithQuickConnect", "", `{"Secret":"`+secret+`"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("reused secret = %d, want 401", rec.Code)
		}
	})

	t.Run("bad payloads", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/Users/AuthenticateWithQuickConnect", "", `{}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("empty secret = %d, want 400", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/AuthenticateWithQuickConnect", "", `nonsense`); rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed secret body = %d, want 400", rec.Code)
		}
	})
}

// --- Password management ----------------------------------------------------

// TestFullAuditPasswordChange covers self-service rotation and admin resets.
func TestFullAuditPasswordChange(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	t.Run("wrong current password", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Users/"+f.kid.ID+"/Password", f.kidTok, `{"CurrentPw":"wrong","NewPw":"newpass1"}`)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("wrong current password = %d, want 403", rec.Code)
		}
	})

	t.Run("short new password accepted", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Users/"+f.kid.ID+"/Password", f.kidTok, `{"CurrentPw":"kidpass1","NewPw":"ab"}`)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("short password = %d, want 204 (body=%s)", rec.Code, rec.Body.String())
		}
		if rec := f.do(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"kid","Pw":"ab"}`); rec.Code != http.StatusOK {
			t.Fatalf("login with short password = %d", rec.Code)
		}
		// Restore the fixture password for the later rotation subtest.
		rec = f.do(http.MethodPost, "/Users/"+f.kid.ID+"/Password", f.kidTok, `{"CurrentPw":"ab","NewPw":"kidpass1"}`)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("restore password = %d (%s)", rec.Code, rec.Body.String())
		}
	})

	t.Run("self service rotation", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Users/"+f.kid.ID+"/Password", f.kidTok, `{"CurrentPw":"kidpass1","NewPw":"brandnew1"}`)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("password change = %d %s", rec.Code, rec.Body.String())
		}
		if rec := f.do(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"kid","Pw":"brandnew1"}`); rec.Code != http.StatusOK {
			t.Fatalf("login with the new password = %d", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"kid","Pw":"kidpass1"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("old password still works = %d, want 401", rec.Code)
		}
	})

	t.Run("admin reset of another user", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Users/"+f.kid.ID+"/Password", f.tok, `{"NewPw":"adminreset1"}`)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("admin reset = %d %s", rec.Code, rec.Body.String())
		}
		login := f.do(http.MethodPost, "/Users/AuthenticateByName", "", `{"Username":"kid","Pw":"adminreset1"}`)
		if login.Code != http.StatusOK {
			t.Fatalf("login after admin reset = %d", login.Code)
		}
		var auth AuthenticationResult
		if err := json.Unmarshal(login.Body.Bytes(), &auth); err != nil || auth.AccessToken == "" {
			t.Fatalf("decode kid login: %v", err)
		}
		freshKidToken := auth.AccessToken
		// Admin reset revoked the earlier kid session, so use the fresh token.
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Password", freshKidToken, `{"CurrentPw":"adminreset1","NewPw":"hijacked1"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("cross-user password change = %d, want 403", rec.Code)
		}
	})
}

// --- Multi-user and parental isolation --------------------------------------

// TestFullAuditMultiUserIsolation is the ACL matrix: a restricted child must not
// see, stream, download or read metadata from a forbidden library or rating.
func TestFullAuditMultiUserIsolation(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	t.Run("views honor library access", func(t *testing.T) {
		var adminViews QueryResult
		f.getJSON(t, "/Users/"+f.admin.ID+"/Views", f.tok, &adminViews)
		if len(adminViews.Items) != 2 {
			t.Fatalf("admin views = %d, want Shows and Movies", len(adminViews.Items))
		}
		var kidViews QueryResult
		f.getJSON(t, "/Users/"+f.kid.ID+"/Views", f.kidTok, &kidViews)
		if len(kidViews.Items) != 1 {
			t.Fatalf("kid views = %d, want only Shows", len(kidViews.Items))
		}
		if kidViews.Items[0].Id != f.showLib {
			t.Fatalf("kid view = %+v, want the Shows library", kidViews.Items[0])
		}
	})

	t.Run("user-scoped query routes ignore the path user", func(t *testing.T) {
		// NOTE: /Users/{uid}/Items always answers for the authenticated caller, so an
		// admin browsing as another user sees their own grid. No cross-user leak, but
		// the Jellyfin "impersonate" behaviour is missing.
		asKid := f.idsOf(t, "/Users/"+f.kid.ID+"/Items?limit=200", f.tok)
		if len(asKid) == 0 {
			t.Fatal("admin query-as-kid returned nothing")
		}
		kidOwn := f.idsOf(t, "/Users/"+f.kid.ID+"/Items?limit=200", f.kidTok)
		if len(asKid) == len(kidOwn) {
			t.Logf("query-as-user now filters per path user: %d vs %d items", len(asKid), len(kidOwn))
		}
	})

	t.Run("forbidden library items are invisible", func(t *testing.T) {
		ids := f.idsOf(t, "/Users/"+f.kid.ID+"/Items?limit=200", f.kidTok)
		for _, id := range ids {
			if id == f.bigMovie.ID || id == f.familyMovie.ID || id == f.movieTrailer.ID {
				t.Fatalf("kid item list leaked a Movies-library item: %s", id)
			}
		}
		// A direct filter on the forbidden library must stay empty.
		for _, q := range []string{
			"?parentId=" + f.movie,
			"?includeItemTypes=Movie",
			"?searchTerm=Big",
			"?ids=" + f.bigMovie.ID,
		} {
			ids := f.idsOf(t, "/Users/"+f.kid.ID+"/Items"+q, f.kidTok)
			if len(ids) != 0 {
				t.Fatalf("kid query %s leaked %d items: %v", q, len(ids), ids)
			}
		}
	})

	t.Run("parental cap hides mature shows inside an allowed library", func(t *testing.T) {
		ids := f.idsOf(t, "/Users/"+f.kid.ID+"/Items?includeItemTypes=Series&limit=50", f.kidTok)
		if len(ids) != 1 || ids[0] != f.kidSeries.ID {
			t.Fatalf("kid series = %v, want only Kid Show", ids)
		}
		// The same query for the admin sees both.
		ids = f.idsOf(t, "/Users/"+f.admin.ID+"/Items?includeItemTypes=Series&limit=50", f.tok)
		if len(ids) != 2 {
			t.Fatalf("admin series = %v, want both shows", ids)
		}
	})

	t.Run("rating cap applies with full library access", func(t *testing.T) {
		ids := f.idsOf(t, "/Users/"+f.tween.ID+"/Items?includeItemTypes=Movie&limit=50", f.tweenTo)
		if len(ids) != 1 || ids[0] != f.familyMovie.ID {
			t.Fatalf("tween movies = %v, want only the PG film", ids)
		}
		var views QueryResult
		f.getJSON(t, "/Users/"+f.tween.ID+"/Views", f.tweenTo, &views)
		if len(views.Items) != 2 {
			t.Fatalf("tween views = %d, want both libraries visible but rating filtered", len(views.Items))
		}
	})

	t.Run("direct item access is forbidden", func(t *testing.T) {
		for _, path := range []string{
			"/Users/" + f.kid.ID + "/Items/" + f.bigMovie.ID,
			"/Items/" + f.bigMovie.ID,
		} {
			if rec := f.do(http.MethodGet, path, f.kidTok, ""); rec.Code != http.StatusForbidden {
				t.Fatalf("kid GET %s = %d, want 403", path, rec.Code)
			}
		}
		playbackPath := "/Items/" + f.bigMovie.ID + "/PlaybackInfo"
		if rec := f.do(http.MethodGet, playbackPath, f.kidTok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("kid GET %s = %d, want 404", playbackPath, rec.Code)
		}
	})

	t.Run("forbidden media routes are blocked", func(t *testing.T) {
		routes := []string{
			"/Videos/" + f.bigMovie.ID + "/stream",
			"/Audio/" + f.movieTheme.ID + "/stream",
			"/Items/" + f.bigMovie.ID + "/Download",
			"/Items/" + f.bigMovie.ID + "/File",
			"/Items/" + f.bigMovie.ID + "/LocalTrailers",
			"/Items/" + f.bigMovie.ID + "/SpecialFeatures",
			"/Items/" + f.bigMovie.ID + "/ThemeMedia",
			"/MediaSegments/" + f.bigMovie.ID,
			"/Videos/" + f.bigMovie.ID + "/Trickplay/320/0.jpg",
			"/Videos/" + f.bigMovie.ID + "/Trickplay/320/tiles.m3u8",
			"/Items/" + f.bigMovie.ID + "/Images",
			"/Items/" + f.bigMovie.ID + "/ExternalIdInfos",
		}
		for _, path := range routes {
			rec := f.do(http.MethodGet, path, f.kidTok, "")
			if rec.Code != http.StatusForbidden {
				t.Fatalf("kid GET %s = %d, want 403", path, rec.Code)
			}
		}
		// Subtitle streams on a forbidden item are refused too.
		rec := f.do(http.MethodGet, "/Videos/"+f.bigMovie.ID+"/"+f.bigMovie.ID+"/Subtitles/0/Stream.vtt", f.kidTok, "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("kid subtitle on a forbidden item = %d, want 403", rec.Code)
		}
	})

	t.Run("cross-user state is private", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/PlayedItems/"+f.bigMovie.ID, f.tok, ""); rec.Code != http.StatusOK {
			t.Fatalf("admin played toggle = %d", rec.Code)
		}
		if rec := f.do(http.MethodGet, "/Users/"+f.admin.ID+"/Items/"+f.bigMovie.ID+"/UserData", f.kidTok, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("kid reading admin userdata = %d, want 403", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Items/"+f.bigMovie.ID+"/UserData", f.kidTok, `{"Played":false}`); rec.Code != http.StatusForbidden {
			t.Fatalf("kid writing admin userdata = %d, want 403", rec.Code)
		}
	})

	t.Run("non-admin mutations are refused", func(t *testing.T) {
		cases := []struct{ method, path, body string }{
			{http.MethodPost, "/Items/" + f.kidEp.ID, `{"Name":"Hijacked"}`},
			{http.MethodPost, "/Items/" + f.kidEp.ID + "/Refresh", ""},
			{http.MethodPost, "/Collections?name=X&ids=" + f.kidEp.ID, ""},
			{http.MethodPost, "/Items/RemoteSearch/Apply/" + f.kidEp.ID, `{"Name":"x"}`},
			{http.MethodPost, "/Library/Media/Updated", `{"Updates":[]}`},
			{http.MethodPost, "/Users/New", `{"Name":"sneaky","Password":"secret123"}`},
			{http.MethodPost, "/Users/" + f.admin.ID + "/Policy", `{"IsAdministrator":true}`},
			{http.MethodDelete, "/Users/" + f.admin.ID, ""},
		}
		for _, tc := range cases {
			rec := f.do(tc.method, tc.path, f.kidTok, tc.body)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("kid %s %s = %d, want 403", tc.method, tc.path, rec.Code)
			}
		}
	})

	t.Run("non-admin remote search is read-only", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Items/RemoteSearch/Movie", f.kidTok, `{"SearchInfo":{"Name":"Big Film"}}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("kid remote search = %d, want 200 (lookup only)", rec.Code)
		}
		var out []any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode remote search: %v", err)
		}
	})

	t.Run("admin sees everything", func(t *testing.T) {
		ids := f.idsOf(t, "/Users/"+f.admin.ID+"/Items?limit=200", f.tok)
		want := map[string]bool{f.bigMovie.ID: false, f.familyMovie.ID: false, f.grownSeries.ID: false, f.kidSeries.ID: false}
		for _, id := range ids {
			if _, ok := want[id]; ok {
				want[id] = true
			}
		}
		for id, seen := range want {
			if !seen {
				t.Fatalf("admin item list is missing %s", id)
			}
		}
	})
}

// TestFullAuditParentalEpisodeLeak proves the parental cap reaches individual
// episodes: a Series rating is inherited by its Season and Episode rows, so a
// restricted child can neither list nor open a TV-MA episode.
func TestFullAuditParentalEpisodeLeak(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	// Listing: the TV-MA episode and season must be absent, while the child's own
	// TV-PG show stays fully visible.
	epIDs := f.idsOf(t, "/Users/"+f.kid.ID+"/Items?includeItemTypes=Episode&limit=50", f.kidTok)
	var ownEpisodes int
	for _, id := range epIDs {
		if id == f.grownEp.ID {
			t.Fatalf("mature episode %s leaked into the restricted child's listing: %v", f.grownEp.ID, epIDs)
		}
		if id == f.kidEp.ID || id == f.kidEp2.ID {
			ownEpisodes++
		}
	}
	if ownEpisodes != 2 {
		t.Fatalf("child lost its own TV-PG episodes: %v", epIDs)
	}
	for _, q := range []string{"?includeItemTypes=Season", "?includeItemTypes=Episode"} {
		for _, id := range f.idsOf(t, "/Users/"+f.kid.ID+"/Items"+q+"&limit=50", f.kidTok) {
			if id == f.grownEp.ID || id == f.grownSeries.ID {
				t.Fatalf("mature show leaked through %s: %s", q, id)
			}
		}
	}

	// The series filter is unchanged: the mature show is already hidden.
	hints := f.idsOf(t, "/Users/"+f.kid.ID+"/Items?includeItemTypes=Series&limit=50", f.kidTok)
	if len(hints) != 1 || hints[0] != f.kidSeries.ID {
		t.Fatalf("series filtering regressed: %v", hints)
	}

	// Direct access: detail, playback negotiation, download and the byte stream
	// all refuse the episode, so no client can bypass the listing filter.
	for _, path := range []string{
		"/Items/" + f.grownEp.ID,
		"/Users/" + f.kid.ID + "/Items/" + f.grownEp.ID,
		"/Items/" + f.grownEp.ID + "/Download",
		"/Videos/" + f.grownEp.ID + "/stream",
		"/Shows/" + f.grownSeries.ID + "/Episodes",
	} {
		if rec := f.do(http.MethodGet, path, f.kidTok, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("kid GET %s = %d, want 403", path, rec.Code)
		}
	}
	playbackPath := "/Items/" + f.grownEp.ID + "/PlaybackInfo"
	if rec := f.do(http.MethodGet, playbackPath, f.kidTok, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("kid GET %s = %d, want 404", playbackPath, rec.Code)
	}

	// The unrestricted admin still reaches the same episode.
	if rec := f.do(http.MethodGet, "/Videos/"+f.grownEp.ID+"/stream", f.tok, ""); rec.Code == http.StatusForbidden {
		t.Fatal("admin lost access to the mature episode")
	}
}

// --- Every filter, exclusion and pagination knob on /Users/{uid}/Items ------

// TestFullAuditItemFilters exercises every filter parameter the query builder
// advertises, including the resolvable and unresolvable ID forms.
func TestFullAuditItemFilters(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	base := "/Users/" + f.admin.ID + "/Items"
	set := func(ids []string) map[string]bool {
		out := make(map[string]bool, len(ids))
		for _, id := range ids {
			out[id] = true
		}
		return out
	}

	// Seed the per-user state some filters read.
	if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/FavoriteItems/"+f.familyMovie.ID, f.tok, ""); rec.Code != http.StatusOK {
		t.Fatalf("favorite seed = %d", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/PlayedItems/"+f.bigMovie.ID, f.tok, ""); rec.Code != http.StatusOK {
		t.Fatalf("played seed = %d", rec.Code)
	}
	progressBody := `{"ItemId":"` + f.kidEp.ID + `","PositionTicks":300000000}`
	if rec := f.do(http.MethodPost, "/Sessions/Playing/Progress", f.tok, progressBody); rec.Code != http.StatusNoContent {
		t.Fatalf("resume seed = %d", rec.Code)
	}

	type check struct {
		name  string
		path  string
		want  []string // must be present
		not   []string // must be absent
		exact bool     // when true, want is the complete set
		empty bool
	}
	// Facet IDs are the deterministic hash of the lowercased value; resolving the
	// name back through the store proves the facet rows really exist.
	actionGenreID := store.DeterministicID("genre:action")
	if name := f.st.FindGenreByID(actionGenreID); name != "Action" {
		t.Fatalf("genre facet resolution = %q, want Action", name)
	}
	bigStudioID := store.DeterministicID("studio:big studio")
	if name := f.st.FindStudioByID(bigStudioID); name != "Big Studio" {
		t.Fatalf("studio facet resolution = %q, want Big Studio", name)
	}
	personName := "Riley Star"
	personID := store.DeterministicID("person:" + strings.ToLower(personName))
	if name := f.st.FindPersonByID(personID); name != personName {
		t.Fatalf("person facet resolution = %q, want %s", name, personName)
	}

	cases := []check{
		{name: "searchTerm", path: "?searchTerm=family", want: []string{f.familyMovie.ID}, not: []string{f.bigMovie.ID}},
		{name: "searchTerm is case insensitive", path: "?searchTerm=FAMILY", want: []string{f.familyMovie.ID}},
		{name: "genres comma", path: "?genres=Action", want: []string{f.bigMovie.ID}, not: []string{f.familyMovie.ID}},
		{name: "genres pipe", path: "?genres=Action|Animation", want: []string{f.bigMovie.ID, f.familyMovie.ID, f.kidSeries.ID}},
		{name: "genreIds resolves", path: "?genreIds=" + actionGenreID, want: []string{f.bigMovie.ID}},
		{name: "genreIds unknown yields nothing", path: "?genreIds=deadbeefdeadbeef", empty: true},
		{name: "studios", path: "?studios=Big+Studio", want: []string{f.bigMovie.ID}, not: []string{f.familyMovie.ID}},
		{name: "studioIds resolves", path: "?studioIds=" + bigStudioID, want: []string{f.bigMovie.ID}},
		{name: "studioIds unknown yields nothing", path: "?studioIds=deadbeefdeadbeef", empty: true},
		{name: "tags", path: "?tags=heist", want: []string{f.bigMovie.ID}, not: []string{f.kidSeries.ID}},
		{name: "person", path: "?person=" + strings.ReplaceAll(personName, " ", "+"), want: []string{f.bigMovie.ID, f.grownSeries.ID}},
		{name: "personIds", path: "?personIds=" + personID, want: []string{f.bigMovie.ID}},
		{name: "years", path: "?years=2023", want: []string{f.bigMovie.ID}, not: []string{f.familyMovie.ID}},
		{name: "minCommunityRating", path: "?minCommunityRating=8", want: []string{f.grownSeries.ID}, not: []string{f.familyMovie.ID}},
		{name: "officialRatings", path: "?officialRatings=R", want: []string{f.bigMovie.ID}, not: []string{f.familyMovie.ID}},
		{name: "officialRatings pipe", path: "?officialRatings=PG|TV-PG", want: []string{f.familyMovie.ID, f.kidSeries.ID}, not: []string{f.bigMovie.ID}},
		{name: "isFavorite", path: "?isFavorite=true", want: []string{f.familyMovie.ID}, not: []string{f.bigMovie.ID}},
		{name: "isPlayed", path: "?isPlayed=true", want: []string{f.bigMovie.ID}, not: []string{f.familyMovie.ID}},
		{name: "isPlayed false means unplayed", path: "?isPlayed=false", not: []string{f.bigMovie.ID}},
		{name: "filters IsResumable", path: "?filters=IsResumable", want: []string{f.kidEp.ID}, not: []string{f.bigMovie.ID}},
		{name: "filters IsFavorite", path: "?filters=IsFavorite", want: []string{f.familyMovie.ID}},
		{name: "excludeItemTypes", path: "?excludeItemTypes=Movie", not: []string{f.bigMovie.ID, f.familyMovie.ID}},
		{name: "excludeItemIds", path: "?excludeItemIds=" + f.bigMovie.ID, not: []string{f.bigMovie.ID}},
		{name: "nameStartsWith", path: "?nameStartsWith=Big", want: []string{f.bigMovie.ID}, not: []string{f.familyMovie.ID}},
		{name: "nameLessThan", path: "?nameLessThan=F", want: []string{f.bigMovie.ID}, not: []string{f.familyMovie.ID}},
		{name: "ids exact", path: "?ids=" + f.bigMovie.ID + "," + f.familyMovie.ID, want: []string{f.bigMovie.ID, f.familyMovie.ID}, exact: true},
		{name: "is4K", path: "?is4K=true", want: []string{f.bigMovie.ID}, not: []string{f.familyMovie.ID}},
		{name: "isHD", path: "?isHD=true", want: []string{f.familyMovie.ID, f.bigMovie.ID}},
		{name: "hasSubtitles", path: "?hasSubtitles=true", want: []string{f.kidEp.ID}, not: []string{f.familyMovie.ID}},
		{name: "includeItemTypes Movie", path: "?includeItemTypes=Movie", want: []string{f.bigMovie.ID, f.familyMovie.ID}, exact: true},
		{name: "parentId library", path: "?parentId=" + f.movie, want: []string{f.bigMovie.ID, f.familyMovie.ID}},
		{name: "parentId nonexistent", path: "?parentId=deadbeefdeadbeef", empty: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var qr QueryResult
			f.getJSON(t, base+tc.path+"&limit=200", f.tok, &qr)
			got := set(auditIDs(qr))
			for _, id := range tc.want {
				if !got[id] {
					t.Fatalf("%s: expected %s in %v", tc.path, id, auditIDs(qr))
				}
			}
			for _, id := range tc.not {
				if got[id] {
					t.Fatalf("%s: unexpected %s in %v", tc.path, id, auditIDs(qr))
				}
			}
			if tc.empty && len(qr.Items) != 0 {
				t.Fatalf("%s: expected no items, got %v", tc.path, auditIDs(qr))
			}
			if tc.exact && len(qr.Items) != len(tc.want) {
				t.Fatalf("%s: got %d items %v, want exactly %d", tc.path, len(qr.Items), auditIDs(qr), len(tc.want))
			}
			if qr.StartIndex != 0 {
				t.Fatalf("%s: StartIndex = %d, want 0", tc.path, qr.StartIndex)
			}
		})
	}

	t.Run("pagination is clamped, never negative", func(t *testing.T) {
		all := f.idsOf(t, base+"?limit=200", f.tok)
		if len(all) < 5 {
			t.Fatalf("fixture too small for pagination checks: %d items", len(all))
		}
		first := f.idsOf(t, base+"?limit=1", f.tok)
		if len(first) != 1 || first[0] != all[0] {
			t.Fatalf("limit=1 = %v, want the first item %s", first, all[0])
		}
		second := f.idsOf(t, base+"?startIndex=1&limit=1", f.tok)
		if len(second) != 1 || second[0] != all[1] {
			t.Fatalf("startIndex=1 = %v, want %s", second, all[1])
		}
		if got := f.idsOf(t, base+"?limit=-5", f.tok); len(got) != len(all) {
			t.Fatalf("negative limit returned %d items, want the default page (%d)", len(got), len(all))
		}
		if got := f.idsOf(t, base+"?startIndex=-5&limit=2", f.tok); len(got) != 2 {
			t.Fatalf("negative startIndex returned %d items, want 2", len(got))
		}
		if got := f.idsOf(t, base+"?limit=999999", f.tok); len(got) > 500 {
			t.Fatalf("oversized limit returned %d items, want the 500 cap", len(got))
		}
		if got := f.idsOf(t, base+"?startIndex=9999", f.tok); len(got) != 0 {
			t.Fatalf("startIndex past the end returned %d items, want 0", len(got))
		}
	})

	t.Run("enableTotalRecordCount false", func(t *testing.T) {
		var qr QueryResult
		f.getJSON(t, base+"?enableTotalRecordCount=false&limit=5", f.tok, &qr)
		if len(qr.Items) != 5 {
			t.Fatalf("items = %d, want 5", len(qr.Items))
		}
		// Jellyfin reports TotalRecordCount = len(items) when the count scan is
		// disabled, so the store must not pay for a COUNT(*) it then discards.
		if qr.TotalRecordCount != len(qr.Items) {
			t.Fatalf("TotalRecordCount = %d with EnableTotalRecordCount=false, want len(items) = %d",
				qr.TotalRecordCount, len(qr.Items))
		}
	})

	t.Run("query result shape", func(t *testing.T) {
		var qr QueryResult
		f.getJSON(t, base+"?includeItemTypes=Movie&fields=MediaSources", f.tok, &qr)
		if len(qr.Items) != 2 {
			t.Fatalf("movies = %d", len(qr.Items))
		}
		for _, it := range qr.Items {
			if it.Id == "" || it.ServerId == "" || it.Type != "Movie" {
				t.Fatalf("movie dto = %+v", it)
			}
			if len(it.MediaSources) == 0 {
				t.Fatalf("fields=MediaSources did not hydrate sources for %s", it.Name)
			}
		}
	})
}

// auditIDs returns the item IDs of a query result in order.
func auditIDs(qr QueryResult) []string {
	out := make([]string, 0, len(qr.Items))
	for _, it := range qr.Items {
		out = append(out, it.Id)
	}
	return out
}

// TestFullAuditSortModes drives every advertised SortBy value in both directions.
func TestFullAuditSortModes(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)
	seriesBase := "/Users/" + f.admin.ID + "/Items?includeItemTypes=Series&limit=50"
	epBase := "/Users/" + f.admin.ID + "/Items?includeItemTypes=Episode&limit=50"

	if rec := f.do(http.MethodPost, "/Sessions/Playing", f.tok, `{"ItemId":"`+f.kidEp.ID+`","PositionTicks":0}`); rec.Code != http.StatusNoContent {
		t.Fatalf("dateplayed seed = %d", rec.Code)
	}

	t.Run("SortName", func(t *testing.T) {
		asc := f.idsOf(t, seriesBase+"&sortBy=SortName&sortOrder=Ascending", f.tok)
		if len(asc) != 2 || asc[0] != f.grownSeries.ID {
			t.Fatalf("SortName ascending = %v, want Grown Show first", asc)
		}
		desc := f.idsOf(t, seriesBase+"&sortBy=SortName&sortOrder=Descending", f.tok)
		if len(desc) != 2 || desc[0] != f.kidSeries.ID {
			t.Fatalf("SortName descending = %v, want Kid Show first", desc)
		}
	})

	t.Run("ProductionYear", func(t *testing.T) {
		asc := f.idsOf(t, seriesBase+"&sortBy=ProductionYear&sortOrder=Ascending", f.tok)
		if len(asc) != 2 || asc[0] != f.grownSeries.ID {
			t.Fatalf("ProductionYear ascending = %v, want 2019 first", asc)
		}
	})

	t.Run("PremiereDate", func(t *testing.T) {
		ids := f.idsOf(t, seriesBase+"&sortBy=PremiereDate&sortOrder=Descending", f.tok)
		if len(ids) != 2 || ids[0] != f.kidSeries.ID {
			t.Fatalf("PremiereDate descending = %v, want the 2021 show first", ids)
		}
	})

	t.Run("CommunityRating", func(t *testing.T) {
		desc := f.idsOf(t, seriesBase+"&sortBy=CommunityRating&sortOrder=Descending", f.tok)
		if len(desc) != 2 || desc[0] != f.grownSeries.ID {
			t.Fatalf("CommunityRating descending = %v, want 8.2 first", desc)
		}
	})

	t.Run("OfficialRating", func(t *testing.T) {
		asc := f.idsOf(t, seriesBase+"&sortBy=OfficialRating&sortOrder=Ascending", f.tok)
		if len(asc) != 2 || asc[0] != f.grownSeries.ID {
			t.Fatalf("OfficialRating ascending = %v, want TV-MA first", asc)
		}
	})

	t.Run("CriticRating orders by the stored score", func(t *testing.T) {
		// CriticRating shares the numeric rating column, so the 7.5 show leads.
		asc := f.idsOf(t, seriesBase+"&sortBy=CriticRating&sortOrder=Ascending", f.tok)
		if len(asc) != 2 || asc[0] != f.kidSeries.ID {
			t.Fatalf("CriticRating ascending = %v, want the lower-rated show first", asc)
		}
	})

	t.Run("Runtime", func(t *testing.T) {
		desc := f.idsOf(t, epBase+"&sortBy=Runtime&sortOrder=Descending", f.tok)
		if len(desc) == 0 || desc[0] != f.kidEp2.ID {
			t.Fatalf("Runtime descending = %v, want the 310s episode first", desc)
		}
	})

	t.Run("IndexNumber", func(t *testing.T) {
		asc := f.idsOf(t, epBase+"&sortBy=IndexNumber&sortOrder=Ascending", f.tok)
		pos := func(id string) int {
			for i, got := range asc {
				if got == id {
					return i
				}
			}
			return -1
		}
		if pos(f.kidEp.ID) < 0 || pos(f.kidEp2.ID) < 0 || pos(f.kidEp.ID) > pos(f.kidEp2.ID) {
			t.Fatalf("IndexNumber ascending = %v, want episode 1 before episode 2", asc)
		}
	})

	t.Run("DatePlayed", func(t *testing.T) {
		desc := f.idsOf(t, epBase+"&sortBy=DatePlayed&sortOrder=Descending", f.tok)
		if len(desc) == 0 || desc[0] != f.kidEp.ID {
			t.Fatalf("DatePlayed descending = %v, want the resumed episode first", desc)
		}
	})

	t.Run("DateCreated and DateLastContentAdded", func(t *testing.T) {
		for _, key := range []string{"DateCreated", "DateLastContentAdded"} {
			for _, order := range []string{"Ascending", "Descending"} {
				ids := f.idsOf(t, seriesBase+"&sortBy="+key+"&sortOrder="+order, f.tok)
				if len(ids) != 2 {
					t.Fatalf("%s %s = %v, want both series", key, order, ids)
				}
			}
		}
	})

	t.Run("Random keeps the result set", func(t *testing.T) {
		ids := f.idsOf(t, seriesBase+"&sortBy=Random", f.tok)
		if len(ids) != 2 {
			t.Fatalf("Random = %v, want both series", ids)
		}
	})

	t.Run("unknown SortBy falls back to sort name", func(t *testing.T) {
		ids := f.idsOf(t, seriesBase+"&sortBy=NotARealField", f.tok)
		if len(ids) != 2 || ids[0] != f.grownSeries.ID {
			t.Fatalf("unknown sort = %v, want the default sort name order", ids)
		}
	})

	t.Run("multi key SortBy uses the first key", func(t *testing.T) {
		ids := f.idsOf(t, seriesBase+"&sortBy=SortName,ProductionYear&sortOrder=Ascending", f.tok)
		if len(ids) != 2 || ids[0] != f.grownSeries.ID {
			t.Fatalf("multi key sort = %v", ids)
		}
	})
}

// --- Watch lifecycle, resume, next up and history ---------------------------

// TestFullAuditWatchLifecycle walks Playing -> Progress -> Ping -> Stopped and
// proves the watch history, 90% auto-complete rule, track memory and the
// UserDataChanged websocket push.
func TestFullAuditWatchLifecycle(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)
	srv := httptest.NewServer(f.h)
	t.Cleanup(func() {
		f.h.Close()
		srv.Close()
	})

	ws := dialWSSocket(t, srv, f.tok, nil)
	ws.greet(t)
	awaitClientCount(t, f.h.WSHub(), 1)

	sessionPath := "/Sessions/Playing"
	progressPath := "/Sessions/Playing/Progress"
	subIdx := strconv.Itoa(f.episodeSubIdx)

	t.Run("playing exposes NowPlayingItem and remembers track choice", func(t *testing.T) {
		body := `{"ItemId":"` + f.kidEp.ID + `","MediaSourceId":"` + f.kidEp.ID + `","PositionTicks":300000000,"CanSeek":true,"IsPaused":false,"PlayMethod":"DirectPlay","AudioStreamIndex":1,"SubtitleStreamIndex":` + subIdx + `}`
		if rec := f.do(http.MethodPost, sessionPath, f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("POST %s = %d %s", sessionPath, rec.Code, rec.Body.String())
		}
		var sessions []SessionInfoDto
		f.getJSON(t, "/Sessions", f.tok, &sessions)
		if len(sessions) == 0 {
			t.Fatal("/Sessions returned nothing")
		}
		found := false
		for _, s := range sessions {
			if s.NowPlayingItem == nil || s.NowPlayingItem.Id != f.kidEp.ID {
				continue
			}
			found = true
			if s.PlayState == nil || p17TicksValue(s.PlayState.PositionTicks) != 300000000 {
				t.Fatalf("PlayState = %+v, want the reported position", s.PlayState)
			}
			if s.PlayState.PlayMethod != "DirectPlay" || !s.PlayState.CanSeek {
				t.Fatalf("PlayState = %+v", s.PlayState)
			}
		}
		if !found {
			t.Fatalf("no session reported the playing item: %+v", sessions)
		}

		pref, err := f.st.GetSeriesPref(f.admin.ID, f.kidSeries.ID)
		if err != nil {
			t.Fatalf("series pref: %v", err)
		}
		if pref.SubtitleLang != "eng" || pref.SubtitleOff {
			t.Fatalf("track memory = %+v, want subtitle eng", pref)
		}
	})

	t.Run("ping and progress keep the session alive", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/Sessions/Playing/Ping", f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("ping = %d, want 204", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Sessions/Playing/Progress", f.tok, `{"ItemId":"`+f.kidEp.ID+`","PositionTicks":600000000}`); rec.Code != http.StatusNoContent {
			t.Fatalf("progress = %d, want 204", rec.Code)
		}
		// A progress tick must not spam clients with UserDataChanged.
		if op, payload, err := ws.tryReadServerFrame(150 * time.Millisecond); err == nil {
			t.Fatalf("progress pushed an unexpected frame (0x%02x): %s", op, payload)
		}
	})

	t.Run("subtitle off is remembered", func(t *testing.T) {
		body := `{"ItemId":"` + f.kidEp.ID + `","PositionTicks":600000000,"SubtitleStreamIndex":-1}`
		if rec := f.do(http.MethodPost, progressPath, f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("subtitle off = %d", rec.Code)
		}
		pref, err := f.st.GetSeriesPref(f.admin.ID, f.kidSeries.ID)
		if err != nil {
			t.Fatalf("series pref: %v", err)
		}
		if !pref.SubtitleOff {
			t.Fatalf("track memory = %+v, want subtitles remembered as off", pref)
		}
	})

	t.Run("stopped at 95 percent completes and pushes UserDataChanged", func(t *testing.T) {
		runtime := f.kidEp.RuntimeTicks
		near := runtime * 95 / 100
		body := `{"ItemId":"` + f.kidEp.ID + `","PositionTicks":` + strconv.FormatInt(near, 10) + `}`
		if rec := f.do(http.MethodPost, progressPath, f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("progress before stop = %d", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Sessions/Playing/Stopped", f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("stopped = %d", rec.Code)
		}

		item, err := f.st.GetItem(f.kidEp.ID, f.admin.ID, false)
		if err != nil {
			t.Fatalf("reload episode: %v", err)
		}
		if item.UserData == nil || !item.UserData.Played {
			t.Fatalf("episode did not auto-complete: %+v", item.UserData)
		}
		if item.UserData.PlayCount != 1 || item.UserData.PositionTicks != 0 {
			t.Fatalf("userdata after completion = %+v", item.UserData)
		}

		history, err := f.st.ListWatchHistory(10)
		if err != nil {
			t.Fatalf("watch history: %v", err)
		}
		if len(history) == 0 || history[0].ItemID != f.kidEp.ID || !history[0].Completed {
			t.Fatalf("watch history = %+v", history)
		}

		var sessions []SessionInfoDto
		f.getJSON(t, "/Sessions", f.tok, &sessions)
		for _, s := range sessions {
			if s.NowPlayingItem != nil && s.NowPlayingItem.Id == f.kidEp.ID {
				t.Fatalf("stopped stream still reported as playing: %+v", s)
			}
		}

		msg := ws.mustMessage(t, "UserDataChanged")
		var data wsUserDataChanged
		if err := json.Unmarshal(msg.Data, &data); err != nil {
			t.Fatalf("decode UserDataChanged: %v", err)
		}
		if data.UserId != f.admin.ID || len(data.UserDataList) != 1 || data.UserDataList[0].ItemId != f.kidEp.ID {
			t.Fatalf("UserDataChanged = %+v", data)
		}
		if !data.UserDataList[0].Played {
			t.Fatalf("UserDataChanged did not report played: %+v", data.UserDataList[0])
		}
	})

	t.Run("stopped below the threshold keeps a resume position", func(t *testing.T) {
		body := `{"ItemId":"` + f.kidEp2.ID + `","PositionTicks":600000000}`
		if rec := f.do(http.MethodPost, sessionPath, f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("playing ep2 = %d", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Sessions/Playing/Stopped", f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("stopped ep2 = %d", rec.Code)
		}
		item, err := f.st.GetItem(f.kidEp2.ID, f.admin.ID, false)
		if err != nil {
			t.Fatalf("reload ep2: %v", err)
		}
		if item.UserData == nil || item.UserData.Played {
			t.Fatalf("ep2 wrongly completed: %+v", item.UserData)
		}
		if item.UserData.PositionTicks != 600000000 {
			t.Fatalf("ep2 position = %d, want the resume point kept", item.UserData.PositionTicks)
		}
	})

	t.Run("played and favorite toggles", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/PlayedItems/"+f.bigMovie.ID, f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("played toggle = %d", rec.Code)
		}
		var ud UserItemDataDto
		if err := json.Unmarshal(rec.Body.Bytes(), &ud); err != nil {
			t.Fatalf("decode played toggle: %v", err)
		}
		if !ud.Played || ud.ItemId != f.bigMovie.ID {
			t.Fatalf("played toggle = %+v", ud)
		}
		// The legacy alias must agree.
		var legacy UserItemDataDto
		f.getJSON(t, "/UserItems/"+f.bigMovie.ID+"/UserData", f.tok, &legacy)
		if !legacy.Played {
			t.Fatalf("legacy userdata = %+v, want played", legacy)
		}
		rec = f.do(http.MethodDelete, "/Users/"+f.admin.ID+"/PlayedItems/"+f.bigMovie.ID, f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("unplay = %d", rec.Code)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &ud); err != nil {
			t.Fatalf("decode unplay: %v", err)
		}
		if ud.Played {
			t.Fatalf("unplay = %+v", ud)
		}
		// Unknown items must 404 rather than create phantom state.
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/PlayedItems/deadbeefdeadbeef", f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("played toggle for an unknown item = %d, want 404", rec.Code)
		}
	})

	t.Run("userdata post merges fields", func(t *testing.T) {
		body := `{"PlaybackPositionTicks":120000000,"IsFavorite":true,"Played":false}`
		rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Items/"+f.familyMovie.ID+"/UserData", f.tok, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("userdata post = %d %s", rec.Code, rec.Body.String())
		}
		var ud UserItemDataDto
		if err := json.Unmarshal(rec.Body.Bytes(), &ud); err != nil {
			t.Fatalf("decode userdata post: %v", err)
		}
		if !ud.IsFavorite || ud.PlaybackPositionTicks != 120000000 {
			t.Fatalf("userdata post = %+v", ud)
		}
		// Official 10.10.7 rejects an empty body with a validation problem.
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Items/"+f.familyMovie.ID+"/UserData", f.tok, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("empty userdata post = %d, want 400", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Items/"+f.familyMovie.ID+"/UserData", f.tok, `{"Played":`); rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed userdata post = %d, want 400", rec.Code)
		}
	})
}

// TestFullAuditResumeAndNextUp covers the Continue Watching surface and the
// HideFromResume dismissal that must not mark an item played.
func TestFullAuditResumeAndNextUp(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)
	resumePath := "/Users/" + f.admin.ID + "/Items/Resume"

	t.Run("resume lists an in-progress episode", func(t *testing.T) {
		body := `{"ItemId":"` + f.kidEp2.ID + `","PositionTicks":600000000}`
		if rec := f.do(http.MethodPost, "/Sessions/Playing/Progress", f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("progress = %d", rec.Code)
		}
		var qr QueryResult
		f.getJSON(t, resumePath, f.tok, &qr)
		if len(qr.Items) != 1 || qr.Items[0].Id != f.kidEp2.ID {
			t.Fatalf("resume = %v, want the in-progress episode", auditIDs(qr))
		}
		// The legacy alias agrees.
		var legacy QueryResult
		f.getJSON(t, "/UserItems/Resume", f.tok, &legacy)
		if len(legacy.Items) != 1 {
			t.Fatalf("legacy resume = %v", auditIDs(legacy))
		}
	})

	t.Run("hide from resume removes without completing", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Items/"+f.kidEp2.ID+"/HideFromResume", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("hide from resume = %d %s", rec.Code, rec.Body.String())
		}
		var qr QueryResult
		f.getJSON(t, resumePath, f.tok, &qr)
		if len(qr.Items) != 0 {
			t.Fatalf("resume still lists %v after HideFromResume", auditIDs(qr))
		}
		item, err := f.st.GetItem(f.kidEp2.ID, f.admin.ID, false)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		if item.UserData == nil || item.UserData.Played {
			t.Fatalf("HideFromResume marked the item played: %+v", item.UserData)
		}
		if !item.UserData.HideFromResume {
			t.Fatalf("hide flag not stored: %+v", item.UserData)
		}
	})

	t.Run("hide=false restores the entry", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Items/"+f.kidEp2.ID+"/HideFromResume?hide=false", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("unhide = %d", rec.Code)
		}
		var qr QueryResult
		f.getJSON(t, resumePath, f.tok, &qr)
		if len(qr.Items) != 1 || qr.Items[0].Id != f.kidEp2.ID {
			t.Fatalf("resume after unhide = %v", auditIDs(qr))
		}
	})

	t.Run("next up after playing episode one", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/PlayedItems/"+f.kidEp.ID, f.tok, ""); rec.Code != http.StatusOK {
			t.Fatalf("mark ep1 played = %d", rec.Code)
		}
		// Episode 2 already carries a resume position from the tests above, and the
		// default NextUp excludes in-progress episodes.
		var strict QueryResult
		f.getJSON(t, "/Shows/NextUp?userId="+f.admin.ID, f.tok, &strict)
		if len(strict.Items) != 0 {
			t.Fatalf("default NextUp = %v, want it to skip the resumable episode", auditIDs(strict))
		}
		var qr QueryResult
		f.getJSON(t, "/Shows/NextUp?EnableResumable=true", f.tok, &qr)
		if len(qr.Items) == 0 || qr.Items[0].Id != f.kidEp2.ID {
			t.Fatalf("NextUp with EnableResumable = %v, want S01E02", auditIDs(qr))
		}
		var perSeries QueryResult
		f.getJSON(t, "/Shows/"+f.kidSeries.ID+"/NextUp?enableResumable=true", f.tok, &perSeries)
		if len(perSeries.Items) == 0 || perSeries.Items[0].Id != f.kidEp2.ID {
			t.Fatalf("/Shows/{id}/NextUp = %v, want S01E02", auditIDs(perSeries))
		}
		// Clearing the resume position makes the default view find it again.
		if rec := f.do(http.MethodPost, "/Sessions/Playing/Stopped", f.tok, `{"ItemId":"`+f.kidEp2.ID+`","PositionTicks":0}`); rec.Code != http.StatusNoContent {
			t.Fatalf("clear ep2 progress = %d", rec.Code)
		}
		var plain QueryResult
		f.getJSON(t, "/Shows/"+f.kidSeries.ID+"/NextUp", f.tok, &plain)
		if len(plain.Items) == 0 || plain.Items[0].Id != f.kidEp2.ID {
			t.Fatalf("NextUp after clearing progress = %v, want S01E02", auditIDs(plain))
		}
	})

	t.Run("latest honors HidePlayedInLatest", func(t *testing.T) {
		var latest []BaseItemDto
		f.getJSON(t, "/Users/"+f.admin.ID+"/Items/Latest?limit=20", f.tok, &latest)
		if len(latest) == 0 {
			t.Fatal("admin Latest is empty")
		}
		// The child hides played items, so a played episode must not appear.
		if rec := f.do(http.MethodPost, "/Users/"+f.kid.ID+"/PlayedItems/"+f.kidEp.ID, f.kidTok, ""); rec.Code != http.StatusOK {
			t.Fatalf("kid mark played = %d", rec.Code)
		}
		var kidLatest []BaseItemDto
		f.getJSON(t, "/Users/"+f.kid.ID+"/Items/Latest?limit=20", f.kidTok, &kidLatest)
		for _, it := range kidLatest {
			if it.Id == f.kidEp.ID {
				t.Fatalf("played item leaked into the kid Latest list")
			}
		}
	})

	t.Run("upcoming is an empty calendar", func(t *testing.T) {
		var qr QueryResult
		f.getJSON(t, "/Shows/Upcoming?limit=10", f.tok, &qr)
		if len(qr.Items) != 0 {
			t.Fatalf("Upcoming = %v, want empty", auditIDs(qr))
		}
	})
}

// --- Browse, search and metadata surfaces ----------------------------------

// TestFullAuditBrowseAndMetadata covers ancestors, similar, recommendations,
// search hints, filter facets, external ids and every static support route.
func TestFullAuditBrowseAndMetadata(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	t.Run("ancestors chain", func(t *testing.T) {
		var chain []BaseItemDto
		f.getJSON(t, "/Items/"+f.kidEp.ID+"/Ancestors", f.tok, &chain)
		if len(chain) == 0 {
			t.Fatal("ancestors empty")
		}
		var hasSeries, hasLibrary bool
		for _, it := range chain {
			if it.Id == f.kidSeries.ID {
				hasSeries = true
			}
			if it.Id == f.showLib {
				hasLibrary = true
			}
		}
		if !hasSeries || !hasLibrary {
			t.Fatalf("ancestors = %+v", chain)
		}
		if rec := f.do(http.MethodGet, "/Items/deadbeefdeadbeef/Ancestors", f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("ancestors of an unknown item = %d, want 404", rec.Code)
		}
	})

	t.Run("seasons and episodes", func(t *testing.T) {
		var seasons QueryResult
		f.getJSON(t, "/Shows/"+f.kidSeries.ID+"/Seasons", f.tok, &seasons)
		if len(seasons.Items) != 1 || seasons.Items[0].Id != f.kidSeason.ID {
			t.Fatalf("seasons = %v, want exactly season 1", auditIDs(seasons))
		}
		var eps QueryResult
		f.getJSON(t, "/Shows/"+f.kidSeries.ID+"/Episodes", f.tok, &eps)
		if len(eps.Items) != 2 {
			t.Fatalf("episodes = %v, want 2", auditIDs(eps))
		}
		for _, it := range eps.Items {
			if len(it.MediaSources) == 0 {
				t.Fatalf("episode %s has no media sources", it.Name)
			}
		}
		// season filter, adjacentTo strip and seasonId filter all narrow the list.
		var seasonOnly QueryResult
		f.getJSON(t, "/Shows/"+f.kidSeries.ID+"/Episodes?season=1", f.tok, &seasonOnly)
		if len(seasonOnly.Items) != 2 {
			t.Fatalf("season filter = %v", auditIDs(seasonOnly))
		}
		var adjacent QueryResult
		f.getJSON(t, "/Shows/"+f.kidSeries.ID+"/Episodes?adjacentTo="+f.kidEp2.ID, f.tok, &adjacent)
		if len(adjacent.Items) == 0 {
			t.Fatal("adjacentTo returned nothing")
		}
	})

	t.Run("similar and recommendations", func(t *testing.T) {
		var sim QueryResult
		f.getJSON(t, "/Items/"+f.bigMovie.ID+"/Similar", f.tok, &sim)
		for _, it := range sim.Items {
			if it.Id == f.bigMovie.ID {
				t.Fatalf("Similar returned the base item itself")
			}
			if it.Type != "Movie" {
				t.Fatalf("Similar crossed item kinds: %+v", it)
			}
		}
		// Family Film shares Drama with Big Film and lives in the same library, so
		// the scorer must return it rather than an empty list.
		if len(sim.Items) == 0 {
			t.Fatal("Similar returned nothing for Big Film although Family Film shares its Drama genre and library")
		}
		var sawFamily bool
		for _, it := range sim.Items {
			if it.Id == f.familyMovie.ID {
				sawFamily = true
			}
		}
		if !sawFamily {
			t.Fatalf("Similar = %v, want Family Film among the matches", auditIDs(sim))
		}
		var recs []struct {
			Items              []BaseItemDto `json:"Items"`
			RecommendationType string        `json:"RecommendationType"`
			BaselineItemName   string        `json:"BaselineItemName"`
		}
		f.getJSON(t, "/Movies/Recommendations", f.tok, &recs)
		if len(recs) == 0 {
			t.Fatal("recommendations returned no groups for a library with scored candidates")
		}
		if len(recs[0].Items) == 0 || recs[0].BaselineItemName == "" {
			t.Fatalf("recommendations group = %+v, want items scored against a baseline", recs[0])
		}
		for _, it := range recs[0].Items {
			if it.Id == "" || it.Type == "" {
				t.Fatalf("recommendation item is incomplete: %+v", it)
			}
		}
	})

	t.Run("search hints", func(t *testing.T) {
		var hints SearchHintResult
		f.getJSON(t, "/Search/Hints?searchTerm=Kid&includeItemTypes=Series", f.tok, &hints)
		if len(hints.SearchHints) == 0 {
			t.Fatal("no search hints for Kid")
		}
		if hints.SearchHints[0].ItemId != f.kidSeries.ID || hints.TotalRecordCount == 0 {
			t.Fatalf("hints = %+v", hints)
		}
		// The restricted child must not get a mature hint.
		var kidHints SearchHintResult
		f.getJSON(t, "/Search/Hints?searchTerm=Grown", f.kidTok, &kidHints)
		for _, h := range kidHints.SearchHints {
			if h.ItemId == f.grownSeries.ID {
				t.Fatalf("kid search hints leaked the mature show")
			}
		}
	})

	t.Run("filter facets", func(t *testing.T) {
		var legacy store.FilterOptions
		f.getJSON(t, "/Items/Filters", f.tok, &legacy)
		if len(legacy.Genres) == 0 || len(legacy.Tags) == 0 || len(legacy.OfficialRatings) == 0 || len(legacy.Years) == 0 {
			t.Fatalf("legacy filters = %+v", legacy)
		}
		var filters QueryFiltersResponse
		f.getJSON(t, "/Items/Filters2", f.tok, &filters)
		if len(filters.Genres) == 0 || len(filters.Tags) == 0 {
			t.Fatalf("Filters2 = %+v", filters)
		}
		for _, genre := range filters.Genres {
			if genre.Id == "" || genre.Name == "" {
				t.Fatalf("Filters2 genre missing id/name: %+v", genre)
			}
		}
		var scoped store.FilterOptions
		f.getJSON(t, "/Items/Filters?parentId="+f.movie, f.tok, &scoped)
		for _, g := range scoped.Genres {
			if g == "Comedy" {
				t.Fatalf("scoped filters leaked a show-only genre: %+v", scoped.Genres)
			}
		}
		var scoped2 QueryFiltersResponse
		f.getJSON(t, "/Items/Filters2?parentId="+f.movie, f.tok, &scoped2)
		for _, genre := range scoped2.Genres {
			if genre.Name == "Comedy" {
				t.Fatalf("scoped Filters2 leaked a show-only genre: %+v", scoped2.Genres)
			}
		}
	})

	t.Run("genres people studios", func(t *testing.T) {
		var genres QueryResult
		f.getJSON(t, "/Genres", f.tok, &genres)
		if len(genres.Items) == 0 {
			t.Fatal("no genres")
		}
		// Jellyfin's route is GET /Genres/{genreName}; the deterministic id is
		// returned in the DTO body.
		var genre BaseItemDto
		f.getJSON(t, "/Genres/Action", f.tok, &genre)
		if genre.Name != "Action" || genre.Id != store.DeterministicID("genre:action") || genre.Type != "Genre" {
			t.Fatalf("genre detail = %+v", genre)
		}
		// The deterministic id resolves back to the canonical name, the same way
		// /Studios/{id} and /Persons/{id} do.
		var genreByID BaseItemDto
		f.getJSON(t, "/Genres/"+genre.Id, f.tok, &genreByID)
		if genreByID.Name != "Action" || genreByID.Id != genre.Id {
			t.Fatalf("genre detail by id = %+v, want Action/%s", genreByID, genre.Id)
		}
		var persons QueryResult
		f.getJSON(t, "/Persons", f.tok, &persons)
		if len(persons.Items) == 0 {
			t.Fatal("no persons")
		}
		var person BaseItemDto
		f.getJSON(t, "/Persons/Riley%20Star", f.tok, &person)
		if person.Name == "" {
			t.Fatalf("person detail = %+v", person)
		}
		var studios QueryResult
		f.getJSON(t, "/Studios", f.tok, &studios)
		if len(studios.Items) == 0 {
			t.Fatal("no studios")
		}
		bigStudioID := store.DeterministicID("studio:big studio")
		var studio BaseItemDto
		f.getJSON(t, "/Studios/"+bigStudioID, f.tok, &studio)
		if studio.Id != bigStudioID {
			t.Fatalf("studio detail = %+v", studio)
		}
		// Jellyfin's GET /Genres/{genreName} is a pure name echo with no existence
		// check, so an unknown name still answers 200 with that name.
		var unknown BaseItemDto
		f.getJSON(t, "/Genres/deadbeef", f.tok, &unknown)
		if unknown.Name != "deadbeef" || unknown.Type != "Genre" {
			t.Fatalf("unknown genre = %+v", unknown)
		}
	})

	t.Run("series nfo rating is applied", func(t *testing.T) {
		// tvshow.nfo carries <rating>, and the scanned Series must report it so
		// MinCommunityRating and SortBy=CommunityRating work on a fully local library.
		if f.rawSeriesRating != 7.5 {
			t.Fatalf("scanned series rating = %v, want the tvshow.nfo <rating> 7.5", f.rawSeriesRating)
		}
		var dto BaseItemDto
		f.getJSON(t, "/Users/"+f.admin.ID+"/Items/"+f.kidSeries.ID, f.tok, &dto)
		if dto.CommunityRating == nil || *dto.CommunityRating != 7.5 {
			t.Fatalf("series CommunityRating = %v, want 7.5", dto.CommunityRating)
		}
		// Movies get theirs through the same path, so both stay covered.
		if f.familyMovie.Rating != 6.5 {
			t.Fatalf("movie nfo rating = %v, want the parsed 6.5", f.familyMovie.Rating)
		}
	})

	t.Run("external id infos", func(t *testing.T) {
		var infos []ExternalIdInfo
		f.getJSON(t, "/Items/"+f.bigMovie.ID+"/ExternalIdInfos", f.tok, &infos)
		keys := map[string]bool{}
		for _, info := range infos {
			keys[info.Key] = true
			if info.Name == "" || info.UrlFormatString == "" {
				t.Fatalf("external id info = %+v", info)
			}
		}
		if !keys["Imdb"] || !keys["Tmdb"] {
			t.Fatalf("external id infos = %+v", infos)
		}
	})

	t.Run("item detail hydrates media", func(t *testing.T) {
		var dto BaseItemDto
		f.getJSON(t, "/Users/"+f.admin.ID+"/Items/"+f.kidEp.ID, f.tok, &dto)
		if dto.Id != f.kidEp.ID || len(dto.MediaSources) != 2 {
			t.Fatalf("episode detail = %+v (sources=%d)", dto, len(dto.MediaSources))
		}
		if dto.MediaSources[0].Container != "mp4" {
			t.Fatalf("primary source = %+v", dto.MediaSources[0])
		}
		if len(dto.MediaSources[0].MediaStreams) == 0 {
			t.Fatal("media streams not hydrated on detail")
		}
		var streams int
		for _, s := range dto.MediaSources[0].MediaStreams {
			if s.Type == "Subtitle" && s.IsExternal {
				streams++
			}
		}
		if streams == 0 {
			t.Fatal("external subtitle stream missing from the DTO")
		}
	})
}

// TestFullAuditStaticEndpoints sweeps the small support routes clients call on
// startup so a broken stub cannot hide behind "not found".
func TestFullAuditStaticEndpoints(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	t.Run("system endpoints", func(t *testing.T) {
		var info SystemInfo
		f.getJSON(t, "/System/Info", f.tok, &info)
		if info.ServerName == "" || info.SystemArchitecture == "" {
			t.Fatalf("System/Info = %+v", info)
		}
		var endpoint map[string]any
		f.getJSON(t, "/System/Endpoint", f.tok, &endpoint)
		if _, ok := endpoint["IsLocal"]; !ok {
			t.Fatalf("System/Endpoint = %v", endpoint)
		}
		var storage map[string]any
		f.getJSON(t, "/System/Info/Storage", f.tok, &storage)
		if storage["ImageCacheFolder"] == "" {
			t.Fatalf("System/Info/Storage = %v", storage)
		}
		var plugins []any
		f.getJSON(t, "/Plugins", f.tok, &plugins)
		if plugins == nil {
			t.Fatal("plugins returned null, want an empty array")
		}
		var tasks []map[string]any
		f.getJSON(t, "/ScheduledTasks", f.tok, &tasks)
		if len(tasks) == 0 || tasks[0]["Key"] != "RefreshLibrary" {
			t.Fatalf("ScheduledTasks = %+v", tasks)
		}
		if rec := f.do(http.MethodPost, "/Sessions/Capabilities/Full", f.tok, `{}`); rec.Code != http.StatusNoContent {
			t.Fatalf("capabilities = %d, want 204", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Videos/ActiveEncodings", f.tok, `{"PlaySessionId":"x"}`); rec.Code != http.StatusNoContent {
			t.Fatalf("active encodings = %d, want 204", rec.Code)
		}
	})

	t.Run("library endpoints", func(t *testing.T) {
		var folders []map[string]any
		f.getJSON(t, "/Library/VirtualFolders", f.tok, &folders)
		if len(folders) != 2 {
			t.Fatalf("virtual folders = %d, want 2", len(folders))
		}
		var mediaFolders QueryResult
		f.getJSON(t, "/Library/MediaFolders", f.tok, &mediaFolders)
		if len(mediaFolders.Items) != 2 {
			t.Fatalf("media folders = %v", auditIDs(mediaFolders))
		}
		var counts map[string]int
		f.getJSON(t, "/Items/Counts", f.tok, &counts)
		if counts["MovieCount"] != 2 || counts["SeriesCount"] != 2 || counts["EpisodeCount"] != 3 {
			t.Fatalf("counts = %v", counts)
		}
		var root BaseItemDto
		f.getJSON(t, "/Items/Root", f.tok, &root)
		if root.Type != "AggregateFolder" {
			t.Fatalf("items root = %+v", root)
		}
		var suggestions QueryResult
		f.getJSON(t, "/Items/Suggestions?limit=5", f.tok, &suggestions)
		if len(suggestions.Items) == 0 {
			t.Fatal("suggestions returned nothing")
		}
		if rec := f.do(http.MethodPost, "/Library/Media/Updated", f.tok, `{"Updates":[{"Path":"/x","UpdateType":"Created"}]}`); rec.Code != http.StatusNoContent {
			t.Fatalf("media updated = %d, want 204", rec.Code)
		}
	})

	t.Run("empty stubs stay empty", func(t *testing.T) {
		for _, path := range []string{"/MusicGenres", "/LiveTv/Channels", "/Items/" + f.bigMovie.ID + "/Intros"} {
			rec := f.do(http.MethodGet, path, f.tok, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s = %d, want 200", path, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "null") {
				t.Fatalf("%s returned null instead of an empty collection: %s", path, rec.Body.String())
			}
		}
		var livetv map[string]any
		f.getJSON(t, "/LiveTv/Info", f.tok, &livetv)
		if livetv["IsEnabled"] != false {
			t.Fatalf("LiveTv/Info = %v", livetv)
		}
	})

	t.Run("unknown route is a clean 404", func(t *testing.T) {
		if rec := f.do(http.MethodGet, "/Definitely/Not/A/Route", f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("unknown route = %d, want 404", rec.Code)
		}
	})
}

// --- Playlists (native, per user) -------------------------------------------

// TestFullAuditPlaylists walks the whole playlist lifecycle plus the ownership
// boundaries between two users.
func TestFullAuditPlaylists(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	var playlistID string
	t.Run("create with query parameters", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Playlists?name=Audit+Mix&ids="+f.bigMovie.ID+","+f.familyMovie.ID, f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("create playlist = %d %s", rec.Code, rec.Body.String())
		}
		var out struct{ Id string }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Id == "" {
			t.Fatalf("create playlist body = %s", rec.Body.String())
		}
		playlistID = out.Id

		var list QueryResult
		f.getJSON(t, "/Playlists", f.tok, &list)
		if len(list.Items) != 1 || list.Items[0].Id != playlistID {
			t.Fatalf("playlist list = %v", auditIDs(list))
		}
		if list.Items[0].Type != "Playlist" {
			t.Fatalf("playlist dto = %+v", list.Items[0])
		}
		if got := f.idsOf(t, "/Items?includeItemTypes=Playlist", f.tok); len(got) != 1 {
			t.Fatalf("includeItemTypes=Playlist = %v", got)
		}
	})

	t.Run("items add, move, remove", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/Playlists/"+playlistID+"/Items?ids="+f.kidEp.ID, f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("add item = %d", rec.Code)
		}
		var qr QueryResult
		f.getJSON(t, "/Playlists/"+playlistID+"/Items", f.tok, &qr)
		if len(qr.Items) != 3 {
			t.Fatalf("playlist items = %v, want 3", auditIDs(qr))
		}
		// Stock clients address one row by PlaylistItemId, so every entry needs a
		// non-empty id that resolves back to the media item.
		for _, it := range qr.Items {
			if it.PlaylistItemId == "" {
				t.Fatalf("playlist entry %q carries no PlaylistItemId, so DELETE and Move cannot address it", it.Name)
			}
			if it.PlaylistItemId != it.Id {
				t.Fatalf("PlaylistItemId %q does not address entry %q", it.PlaylistItemId, it.Id)
			}
		}
		var movedEntryID string
		for _, it := range qr.Items {
			if it.Id == f.kidEp.ID {
				movedEntryID = it.PlaylistItemId
			}
		}
		if movedEntryID == "" {
			t.Fatalf("added episode is missing from the playlist: %v", auditIDs(qr))
		}
		// Move the episode to the front and confirm the new order.
		if rec := f.do(http.MethodPost, "/Playlists/"+playlistID+"/Items/"+movedEntryID+"/Move/0", f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("move = %d", rec.Code)
		}
		f.getJSON(t, "/Playlists/"+playlistID+"/Items", f.tok, &qr)
		if len(qr.Items) == 0 || qr.Items[0].Id != f.kidEp.ID {
			t.Fatalf("playlist order after move = %v", auditIDs(qr))
		}
		if rec := f.do(http.MethodPost, "/Playlists/"+playlistID+"/Items/"+f.kidEp.ID+"/Move/notanumber", f.tok, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("move with a bad index = %d, want 400", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Playlists/"+playlistID+"/Items/deadbeefdeadbeef/Move/0", f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("move of an unknown entry = %d, want 404", rec.Code)
		}
		if rec := f.do(http.MethodDelete, "/Playlists/"+playlistID+"/Items?entryIds="+movedEntryID, f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("remove item = %d", rec.Code)
		}
		f.getJSON(t, "/Playlists/"+playlistID+"/Items", f.tok, &qr)
		if len(qr.Items) != 2 {
			t.Fatalf("playlist items after removal = %v", auditIDs(qr))
		}
	})

	t.Run("rename ignores non-schema overview", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Playlists/"+playlistID, f.tok, `{"Name":"Renamed Mix","Overview":"audited"}`)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("rename = %d %s", rec.Code, rec.Body.String())
		}
		var list QueryResult
		f.getJSON(t, "/Playlists", f.tok, &list)
		if len(list.Items) != 1 || list.Items[0].Name != "Renamed Mix" || list.Items[0].Overview != "" {
			t.Fatalf("renamed playlist = %+v", list.Items)
		}
		// UpdatePlaylist requires a JSON object body; an empty body and
		// malformed JSON are both 400 ProblemDetails.
		if rec := f.do(http.MethodPost, "/Playlists/"+playlistID, f.tok, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("empty rename = %d, want 400", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Playlists/"+playlistID, f.tok, `{"Name":`); rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed rename = %d, want 400", rec.Code)
		}
	})

	t.Run("ownership is enforced", func(t *testing.T) {
		if rec := f.do(http.MethodGet, "/Playlists/"+playlistID+"/Items", f.kidTok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("kid reading a foreign private playlist = %d, want 404", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Playlists/"+playlistID, f.kidTok, `{"Name":"Stolen"}`); rec.Code != http.StatusNotFound {
			t.Fatalf("kid renaming a foreign private playlist = %d, want 404", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Playlists/"+playlistID+"/Items/"+f.bigMovie.ID+"/Move/0", f.kidTok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("kid reordering a foreign private playlist = %d, want 404", rec.Code)
		}
		// Another user's own playlist stays invisible in their list.
		if rec := f.do(http.MethodPost, "/Playlists?name=Kid+Mix&ids="+f.kidEp.ID, f.kidTok, ""); rec.Code != http.StatusOK {
			t.Fatalf("kid create playlist = %d", rec.Code)
		}
		var kidList QueryResult
		f.getJSON(t, "/Playlists", f.kidTok, &kidList)
		if len(kidList.Items) != 1 || kidList.Items[0].Name != "Kid Mix" {
			t.Fatalf("kid playlists = %+v", kidList.Items)
		}
	})

	t.Run("delete", func(t *testing.T) {
		if rec := f.do(http.MethodDelete, "/Items/"+playlistID, f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("delete playlist = %d %s", rec.Code, rec.Body.String())
		}
		var list QueryResult
		f.getJSON(t, "/Playlists", f.tok, &list)
		if len(list.Items) != 0 {
			t.Fatalf("playlist survived deletion: %v", auditIDs(list))
		}
		if rec := f.do(http.MethodDelete, "/Items/"+playlistID, f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("deleting a missing playlist as admin = %d, want 404", rec.Code)
		}
	})
}

// TestFullAuditCollections covers the BoxSet surface including the automatic
// Collections view and the cover fallback.
func TestFullAuditCollections(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	var colID string
	t.Run("create", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Collections?name=Heist&ids="+f.bigMovie.ID+","+f.familyMovie.ID, f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("create collection = %d %s", rec.Code, rec.Body.String())
		}
		var out struct{ Id string }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Id == "" {
			t.Fatalf("create collection body = %s", rec.Body.String())
		}
		colID = out.Id

		var list QueryResult
		f.getJSON(t, "/Collections", f.tok, &list)
		if len(list.Items) != 1 || list.Items[0].Id != colID || list.Items[0].Type != "BoxSet" {
			t.Fatalf("collections = %+v", list.Items)
		}
		// The virtual Collections folder is discoverable three ways.
		if got := f.idsOf(t, "/Items?includeItemTypes=BoxSet", f.tok); len(got) != 1 {
			t.Fatalf("includeItemTypes=BoxSet = %v", got)
		}
		if got := f.idsOf(t, "/Items?parentId="+store.DeterministicID("virtual:collections"), f.tok); len(got) != 1 {
			t.Fatalf("virtual collections folder = %v", got)
		}
		var parentQR QueryResult
		f.getJSON(t, "/Items?parentId="+colID, f.tok, &parentQR)
		if len(parentQR.Items) != 2 {
			t.Fatalf("parentId=<collection> = %v", auditIDs(parentQR))
		}
	})

	t.Run("views and user configuration advertise collections", func(t *testing.T) {
		var views QueryResult
		f.getJSON(t, "/Users/"+f.admin.ID+"/Views", f.tok, &views)
		found := false
		for _, v := range views.Items {
			if v.Type == "CollectionFolder" && v.CollectionType == "boxsets" {
				found = true
			}
		}
		if !found {
			t.Fatalf("Collections view missing from /Views: %+v", views.Items)
		}
		var user UserDto
		f.getJSON(t, "/Users/"+f.admin.ID, f.tok, &user)
		if !user.Configuration.DisplayCollectionsView {
			t.Fatalf("DisplayCollectionsView = false with a collection present")
		}
	})

	t.Run("items add and remove", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/Collections/"+colID+"/Items?ids="+f.kidEp.ID, f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("add collection item = %d", rec.Code)
		}
		var qr QueryResult
		f.getJSON(t, "/Collections/"+colID+"/Items", f.tok, &qr)
		if len(qr.Items) != 3 {
			t.Fatalf("collection items = %v", auditIDs(qr))
		}
		if rec := f.do(http.MethodDelete, "/Collections/"+colID+"/Items?ids="+f.kidEp.ID, f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("remove collection item = %d", rec.Code)
		}
		f.getJSON(t, "/Collections/"+colID+"/Items", f.tok, &qr)
		if len(qr.Items) != 2 {
			t.Fatalf("collection items after removal = %v", auditIDs(qr))
		}
		// A restricted user only sees the collection members they may access.
		kidItems := f.idsOf(t, "/Collections/"+colID+"/Items", f.kidTok)
		for _, id := range kidItems {
			if id == f.bigMovie.ID || id == f.familyMovie.ID {
				t.Fatalf("kid saw a forbidden collection member: %s", id)
			}
		}
	})

	t.Run("cover falls back to the first member poster", func(t *testing.T) {
		rec := f.do(http.MethodGet, "/Items/"+colID+"/Images/Primary", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("collection cover = %d, want the member poster fallback", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/") {
			t.Fatalf("collection cover Content-Type = %q", ct)
		}
	})

	t.Run("delete", func(t *testing.T) {
		if rec := f.do(http.MethodGet, "/Users/"+f.admin.ID+"/Views", f.tok, ""); rec.Code != http.StatusOK {
			t.Fatalf("views before delete = %d", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Collections/"+colID, f.tok, ""); rec.Code == http.StatusOK {
			t.Fatalf("POST /Collections/{id} should not be routed")
		}
		if rec := f.do(http.MethodDelete, "/Items/"+colID, f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("delete collection = %d", rec.Code)
		}
		var list QueryResult
		f.getJSON(t, "/Collections", f.tok, &list)
		if len(list.Items) != 0 {
			t.Fatalf("collection survived deletion: %v", auditIDs(list))
		}
		// The virtual view disappears with the last collection.
		var views QueryResult
		f.getJSON(t, "/Users/"+f.admin.ID+"/Views", f.tok, &views)
		for _, v := range views.Items {
			if v.CollectionType == "boxsets" {
				t.Fatalf("Collections view survived the last collection")
			}
		}
	})
}

// --- Preferences, home configuration and devices ---------------------------

// TestFullAuditPreferencesAndDevices covers the display-preferences round trip,
// the user home configuration and device revocation.
func TestFullAuditPreferencesAndDevices(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	t.Run("display preferences round trip", func(t *testing.T) {
		var def map[string]any
		f.getJSON(t, "/DisplayPreferences/usersettings?client=audit", f.tok, &def)
		if def["Id"] != "usersettings" || def["SortBy"] != "SortName" {
			t.Fatalf("default prefs = %v", def)
		}
		body := `{"Id":"usersettings","SortBy":"DateCreated","SortOrder":"Descending","CustomPrefs":{"mode":"grid"}}`
		if rec := f.do(http.MethodPost, "/DisplayPreferences/usersettings?client=audit", f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("save prefs = %d", rec.Code)
		}
		var saved map[string]any
		f.getJSON(t, "/DisplayPreferences/usersettings?client=audit", f.tok, &saved)
		if saved["SortBy"] != "DateCreated" {
			t.Fatalf("saved prefs = %v", saved)
		}
		// Prefs are per user: the child still sees the default.
		var kidPrefs map[string]any
		f.getJSON(t, "/DisplayPreferences/usersettings?client=audit", f.kidTok, &kidPrefs)
		if kidPrefs["SortBy"] != "SortName" {
			t.Fatalf("kid prefs leaked the admin's settings: %v", kidPrefs)
		}
		// The default client name is used when none is supplied.
		if rec := f.do(http.MethodGet, "/DisplayPreferences/home", f.tok, ""); rec.Code != http.StatusOK {
			t.Fatalf("default client prefs = %d", rec.Code)
		}
	})

	t.Run("user configuration round trip", func(t *testing.T) {
		body := `{"AudioLanguagePreference":"eng","SubtitleLanguagePreference":"spa","SubtitleMode":"Smart","OrderedViews":["` + f.movie + `"],"MyMediaExcludes":["` + f.showLib + `"],"HidePlayedInLatest":false}`
		if rec := f.do(http.MethodPost, "/Users/"+f.kid.ID+"/Configuration", f.kidTok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("save configuration = %d %s", rec.Code, rec.Body.String())
		}
		var user UserDto
		f.getJSON(t, "/Users/"+f.kid.ID, f.kidTok, &user)
		if user.Configuration.SubtitleMode != "Smart" || user.Configuration.SubtitleLanguagePreference != "spa" {
			t.Fatalf("configuration = %+v", user.Configuration)
		}
		if len(user.Configuration.OrderedViews) != 1 || user.Configuration.OrderedViews[0] != f.movie {
			t.Fatalf("OrderedViews = %v", user.Configuration.OrderedViews)
		}
		if user.Configuration.HidePlayedInLatest {
			t.Fatalf("HidePlayedInLatest did not update")
		}
		// MyMediaExcludes hides the library from the view list.
		var views QueryResult
		f.getJSON(t, "/Users/"+f.kid.ID+"/Views", f.kidTok, &views)
		for _, v := range views.Items {
			if v.Id == f.showLib {
				t.Fatalf("excluded library still in /Views: %+v", views.Items)
			}
		}
		// Inclusion via includeHidden restores it.
		var all QueryResult
		f.getJSON(t, "/Users/"+f.kid.ID+"/Views?includeHidden=true", f.kidTok, &all)
		found := false
		for _, v := range all.Items {
			if v.Id == f.showLib {
				found = true
			}
		}
		if !found {
			t.Fatalf("includeHidden did not restore the excluded library: %+v", all.Items)
		}
		// OrderedViews reorders the surviving libraries.
		if rec := f.do(http.MethodPost, "/Users/"+f.kid.ID+"/Configuration", f.kidTok, `{"MyMediaExcludes":[]}`); rec.Code != http.StatusNoContent {
			t.Fatalf("clear excludes = %d", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/Configuration", f.kidTok, `{"SubtitleMode":"Always"}`); rec.Code != http.StatusNoContent {
			t.Fatalf("self configuration route = %d", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Configuration", f.kidTok, `{"SubtitleMode":"Always"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("cross-user configuration = %d, want 403", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/"+f.kid.ID+"/Configuration", f.kidTok, `{"SubtitleMode":`); rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed configuration = %d, want 400", rec.Code)
		}
	})

	t.Run("admin policy update", func(t *testing.T) {
		body := `{"MaxParentalRating":7,"EnabledFolders":["` + f.showLib + `"],"IsAdministrator":false}`
		if rec := f.do(http.MethodPost, "/Users/"+f.tween.ID+"/Policy", f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("policy update = %d %s", rec.Code, rec.Body.String())
		}
		target, err := f.st.GetUserByID(f.tween.ID)
		if err != nil {
			t.Fatalf("reload tween: %v", err)
		}
		if target.MaxParentalRating != 7 || len(target.EnabledLibraries) != 1 {
			t.Fatalf("policy = %+v", target)
		}
		// Self-demotion of the last administrator is refused with Jellyfin's 403 string.
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Policy", f.tok, `{"IsAdministrator":false}`); rec.Code != http.StatusForbidden {
			t.Fatalf("self demotion = %d, want 403 (%s)", rec.Code, rec.Body.String())
		}
		if rec := f.do(http.MethodPost, "/Users/deadbeefdeadbeef/Policy", f.tok, `{}`); rec.Code != http.StatusNotFound {
			t.Fatalf("policy for an unknown user = %d, want 404", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Users/"+f.tween.ID+"/Policy", f.tok, `{"MaxParentalRating":`); rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed policy = %d, want 400", rec.Code)
		}
	})

	t.Run("devices list and revoke", func(t *testing.T) {
		guest, err := f.st.CreateUser("guest", "guestpass", false, "auto")
		if err != nil {
			t.Fatalf("create guest: %v", err)
		}
		guestTok := auditSession(t, f.st, guest, "Audit", "GuestBox", "dev-guest")

		var devices struct {
			Items            []map[string]any
			TotalRecordCount int
		}
		f.getJSON(t, "/Devices", f.tok, &devices)
		if len(devices.Items) == 0 {
			t.Fatal("admin sees no devices")
		}
		found := false
		for _, d := range devices.Items {
			if d["Id"] == "dev-guest" {
				found = true
				if d["LastUserName"] != "guest" || d["Name"] != "GuestBox" {
					t.Fatalf("device row = %v", d)
				}
			}
		}
		if !found {
			t.Fatalf("admin device list missing dev-guest: %+v", devices.Items)
		}

		// A non-admin cannot revoke another user's device.
		if rec := f.do(http.MethodDelete, "/Devices?id=dev-guest", f.kidTok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("kid revoking a foreign device = %d, want 404", rec.Code)
		}
		if rec := f.do(http.MethodDelete, "/Devices?id=dev-guest", f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("admin revoke = %d", rec.Code)
		}
		if rec := f.do(http.MethodGet, "/Users/Me", guestTok, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("revoked device still authenticates = %d, want 401", rec.Code)
		}
	})
}

// --- Artwork serving, upload and avatars -----------------------------------

// TestFullAuditImages covers the public image route (ETag/304/HEAD), the admin
// inventory plus upload/delete, and user avatars.
func TestFullAuditImages(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)
	poster := tinyJPEG(t, 12, 12, 0x77)

	t.Run("public primary image with validators", func(t *testing.T) {
		rec := f.do(http.MethodGet, "/Items/"+f.bigMovie.ID+"/Images/Primary", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("public image = %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "image/") {
			t.Fatalf("Content-Type = %q", ct)
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatal("no ETag on the image response")
		}
		if !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
			t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
		}

		// A matching If-None-Match must short-circuit to 304.
		req := httptest.NewRequest(http.MethodGet, "/Items/"+f.bigMovie.ID+"/Images/Primary", nil)
		req.Header.Set("If-None-Match", etag)
		cached := httptest.NewRecorder()
		f.h.ServeHTTP(cached, req)
		if cached.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match = %d, want 304", cached.Code)
		}
		if cached.Body.Len() != 0 {
			t.Fatalf("304 carried a %d byte body", cached.Body.Len())
		}

		// HEAD returns the headers with no body.
		head := httptest.NewRequest(http.MethodHead, "/Items/"+f.bigMovie.ID+"/Images/Primary", nil)
		headRec := httptest.NewRecorder()
		f.h.ServeHTTP(headRec, head)
		if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("Content-Length") == "" {
			t.Fatalf("HEAD image = %d body=%d len=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("Content-Length"))
		}
	})

	t.Run("inventory", func(t *testing.T) {
		var infos []ImageInfoDto
		f.getJSON(t, "/Items/"+f.bigMovie.ID+"/Images", f.tok, &infos)
		types := map[string]ImageInfoDto{}
		for _, info := range infos {
			types[info.ImageType] = info
		}
		if _, ok := types["Primary"]; !ok {
			t.Fatalf("inventory = %+v", infos)
		}
		primary := types["Primary"]
		if primary.ImageTag == "" || primary.Path == "" || primary.Size == 0 {
			t.Fatalf("primary inventory row = %+v", primary)
		}
		if primary.BlurHash == "" {
			t.Fatalf("primary inventory row has no BlurHash: %+v", primary)
		}
		if rec := f.do(http.MethodGet, "/Items/deadbeefdeadbeef/Images", f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("inventory for an unknown item = %d, want 404", rec.Code)
		}
	})

	t.Run("admin upload and delete", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/Items/"+f.bigMovie.ID+"/Images/Primary", f.tok, string(poster)); rec.Code != http.StatusNoContent {
			t.Fatalf("upload = %d %s", rec.Code, rec.Body.String())
		}
		rec := f.do(http.MethodGet, "/Items/"+f.bigMovie.ID+"/Images/Primary", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("public image after upload = %d", rec.Code)
		}
		if !bytesEqual(rec.Body.Bytes(), poster) {
			t.Fatalf("uploaded bytes were not served back (%d vs %d)", rec.Body.Len(), len(poster))
		}
		// A tiny body is rejected as an invalid image.
		if rec := f.do(http.MethodPost, "/Items/"+f.bigMovie.ID+"/Images/Primary", f.tok, "nope"); rec.Code != http.StatusBadRequest {
			t.Fatalf("tiny upload = %d, want 400", rec.Code)
		}
		if rec := f.do(http.MethodDelete, "/Items/"+f.bigMovie.ID+"/Images/Primary", f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("delete image = %d", rec.Code)
		}
		if rec := f.do(http.MethodGet, "/Items/"+f.bigMovie.ID+"/Images/Primary", "", ""); rec.Code != http.StatusNotFound {
			t.Fatalf("deleted image still served: %d", rec.Code)
		}
	})

	t.Run("avatars", func(t *testing.T) {
		if rec := f.do(http.MethodPost, "/Users/"+f.kid.ID+"/Images/Primary", f.kidTok, string(poster)); rec.Code != http.StatusNoContent {
			t.Fatalf("avatar upload = %d %s", rec.Code, rec.Body.String())
		}
		rec := f.do(http.MethodGet, "/Users/"+f.kid.ID+"/Images/Primary", "", "")
		if rec.Code != http.StatusOK || !bytesEqual(rec.Body.Bytes(), poster) {
			t.Fatalf("avatar read = %d (%d bytes)", rec.Code, rec.Body.Len())
		}
		var user UserDto
		f.getJSON(t, "/Users/"+f.kid.ID, f.kidTok, &user)
		if user.PrimaryImageTag == "" {
			t.Fatal("avatar tag not stored on the user")
		}
		if rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/Images/Primary", f.kidTok, string(poster)); rec.Code != http.StatusForbidden {
			t.Fatalf("kid uploading a foreign avatar = %d, want 403", rec.Code)
		}
		if rec := f.do(http.MethodDelete, "/Users/"+f.kid.ID+"/Images/Primary", f.kidTok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("avatar delete = %d", rec.Code)
		}
		if rec := f.do(http.MethodGet, "/Users/"+f.kid.ID+"/Images/Primary", "", ""); rec.Code != http.StatusNotFound {
			t.Fatalf("avatar survived deletion: %d", rec.Code)
		}
	})
}

// bytesEqual is a tiny local helper so the audit file needs no extra imports.
func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// --- Playback: playback info, ranges, direct URLs, subtitles and trickplay --

// TestFullAuditPlayback covers the direct-play transport end to end.
func TestFullAuditPlayback(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	t.Run("playback info honors source overrides", func(t *testing.T) {
		var info PlaybackInfoResponse
		f.getJSON(t, "/Items/"+f.kidEp.ID+"/PlaybackInfo", f.tok, &info)
		if len(info.MediaSources) != 2 || info.PlaySessionId == "" {
			t.Fatalf("playback info = %+v", info)
		}
		altID := info.MediaSources[1].Id
		var reordered PlaybackInfoResponse
		f.getJSON(t, "/Items/"+f.kidEp.ID+"/PlaybackInfo?mediaSourceId="+altID+"&subtitleStreamIndex=-1", f.tok, &reordered)
		if len(reordered.MediaSources) == 0 || reordered.MediaSources[0].Id != altID {
			t.Fatalf("mediaSourceId override = %+v", reordered.MediaSources)
		}
		if reordered.MediaSources[0].DefaultSubtitleStreamIndex != nil {
			t.Fatalf("subtitleStreamIndex=-1 did not clear the default subtitle")
		}
		// POST body overrides work too.
		body := `{"MediaSourceId":"` + altID + `","SubtitleStreamIndex":0}`
		rec := f.do(http.MethodPost, "/Items/"+f.kidEp.ID+"/PlaybackInfo", f.tok, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST playback info = %d", rec.Code)
		}
		if rec := f.do(http.MethodGet, "/Items/deadbeefdeadbeef/PlaybackInfo", f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("playback info for an unknown item = %d, want 404", rec.Code)
		}
	})

	t.Run("direct stream ranges", func(t *testing.T) {
		rec := f.do(http.MethodGet, "/Videos/"+f.bigMovie.ID+"/stream", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("stream = %d", rec.Code)
		}
		full := rec.Body.Len()
		if full == 0 {
			t.Fatal("stream body is empty")
		}
		if got := rec.Header().Get("Accept-Ranges"); got != "bytes" {
			t.Fatalf("Accept-Ranges = %q", got)
		}

		req := httptest.NewRequest(http.MethodGet, "/Videos/"+f.bigMovie.ID+"/stream", nil)
		req.Header.Set("X-Emby-Token", f.tok)
		req.Header.Set("Range", "bytes=10-19")
		partial := httptest.NewRecorder()
		f.h.ServeHTTP(partial, req)
		if partial.Code != http.StatusPartialContent || partial.Body.Len() != 10 {
			t.Fatalf("ranged stream = %d (%d bytes)", partial.Code, partial.Body.Len())
		}
		if got := partial.Header().Get("Content-Range"); !strings.HasPrefix(got, "bytes 10-19/") {
			t.Fatalf("Content-Range = %q", got)
		}

		req = httptest.NewRequest(http.MethodGet, "/Videos/"+f.bigMovie.ID+"/stream", nil)
		req.Header.Set("X-Emby-Token", f.tok)
		req.Header.Set("Range", "bytes=-16")
		suffix := httptest.NewRecorder()
		f.h.ServeHTTP(suffix, req)
		if suffix.Code != http.StatusPartialContent || suffix.Body.Len() != 16 {
			t.Fatalf("suffix range = %d (%d bytes)", suffix.Code, suffix.Body.Len())
		}

		req = httptest.NewRequest(http.MethodGet, "/Videos/"+f.bigMovie.ID+"/stream", nil)
		req.Header.Set("X-Emby-Token", f.tok)
		req.Header.Set("Range", "bytes=99999999-")
		overflow := httptest.NewRecorder()
		f.h.ServeHTTP(overflow, req)
		if overflow.Code != http.StatusRequestedRangeNotSatisfiable {
			t.Fatalf("overflow range = %d, want 416", overflow.Code)
		}

		head := httptest.NewRequest(http.MethodHead, "/Videos/"+f.bigMovie.ID+"/stream", nil)
		head.Header.Set("X-Emby-Token", f.tok)
		headRec := httptest.NewRecorder()
		f.h.ServeHTTP(headRec, head)
		if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
			t.Fatalf("HEAD stream = %d (%d bytes)", headRec.Code, headRec.Body.Len())
		}
	})

	t.Run("alternate version streams with its own container", func(t *testing.T) {
		item, err := f.st.GetItem(f.kidEp.ID, "", false)
		if err != nil {
			t.Fatalf("reload episode: %v", err)
		}
		if len(item.Versions) != 1 {
			t.Fatalf("episode versions = %+v", item.Versions)
		}
		rec := f.do(http.MethodGet, "/Videos/"+f.kidEp.ID+"/stream?mediaSourceId="+item.Versions[0].ID, f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("alternate stream = %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "video/x-matroska" {
			t.Fatalf("alternate Content-Type = %q, want video/x-matroska", ct)
		}
	})

	t.Run("direct url and download", func(t *testing.T) {
		var direct map[string]any
		f.getJSON(t, "/Videos/"+f.bigMovie.ID+"/DirectUrl", f.tok, &direct)
		proxy, _ := direct["proxy_url"].(string)
		if !strings.Contains(proxy, "/Videos/"+f.bigMovie.ID+"/stream") || direct["filename"] == "" {
			t.Fatalf("direct url = %v", direct)
		}
		if direct["container"] != "mp4" {
			t.Fatalf("direct url container = %v", direct["container"])
		}

		rec := f.do(http.MethodGet, "/Items/"+f.bigMovie.ID+"/Download", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("download = %d", rec.Code)
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") {
			t.Fatalf("Content-Disposition = %q", cd)
		}
		if rec.Body.Len() == 0 {
			t.Fatal("download body is empty")
		}
		// The /File alias behaves the same.
		if rec := f.do(http.MethodGet, "/Items/"+f.bigMovie.ID+"/File", f.tok, ""); rec.Code != http.StatusOK {
			t.Fatalf("file alias = %d", rec.Code)
		}
	})

	t.Run("media segments", func(t *testing.T) {
		var segs struct {
			Items            []MediaSegmentDto
			TotalRecordCount int
		}
		f.getJSON(t, "/MediaSegments/"+f.kidEp.ID, f.tok, &segs)
		if len(segs.Items) == 0 {
			t.Fatalf("no media segments for the chaptered episode")
		}
		first := segs.Items[0]
		if first.Type != "Intro" || first.StartTicks != 0 || first.ItemId != f.kidEp.ID || first.Id == "" {
			t.Fatalf("segment = %+v", first)
		}
		// A movie without chapters answers an empty set, and an unknown item does too.
		for _, id := range []string{f.familyMovie.ID, "deadbeefdeadbeef"} {
			var empty struct {
				Items            []MediaSegmentDto
				TotalRecordCount int
			}
			f.getJSON(t, "/MediaSegments/"+id, f.tok, &empty)
			if len(empty.Items) != 0 {
				t.Fatalf("MediaSegments/%s = %+v, want empty", id, empty.Items)
			}
		}
	})

	t.Run("trickplay tiles and playlist", func(t *testing.T) {
		rec := f.do(http.MethodGet, "/Videos/"+f.bigMovie.ID+"/Trickplay/320/0.jpg", f.tok, "")
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("tile = %d (%d bytes)", rec.Code, rec.Body.Len())
		}
		rec = f.do(http.MethodGet, "/Videos/"+f.bigMovie.ID+"/Trickplay/320/tiles.m3u8", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("tile playlist = %d", rec.Code)
		}
		if !strings.HasPrefix(rec.Body.String(), "#EXTM3U") || !strings.Contains(rec.Body.String(), "0.jpg") {
			t.Fatalf("tile playlist = %q", rec.Body.String())
		}
		cases := []struct {
			path string
			want int
		}{
			{"/Videos/" + f.bigMovie.ID + "/Trickplay/abc/0.jpg", http.StatusBadRequest},
			{"/Videos/" + f.bigMovie.ID + "/Trickplay/320/notatilenname.jpg", http.StatusBadRequest},
			{"/Videos/" + f.bigMovie.ID + "/Trickplay/999/0.jpg", http.StatusNotFound},
			{"/Videos/" + f.familyMovie.ID + "/Trickplay/320/0.jpg", http.StatusNotFound},
			{"/Videos/deadbeefdeadbeef/Trickplay/320/0.jpg", http.StatusNotFound},
		}
		for _, tc := range cases {
			if rec := f.do(http.MethodGet, tc.path, f.tok, ""); rec.Code != tc.want {
				t.Fatalf("%s = %d, want %d", tc.path, rec.Code, tc.want)
			}
		}
	})

	t.Run("subtitle streams", func(t *testing.T) {
		rec := f.do(http.MethodGet, "/Videos/"+f.kidEp.ID+"/"+f.kidEp.ID+"/Subtitles/"+strconv.Itoa(f.episodeSubIdx)+"/Stream.vtt", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("vtt stream = %d", rec.Code)
		}
		body := rec.Body.String()
		if !strings.HasPrefix(body, "WEBVTT") || strings.Contains(body, "\r") {
			t.Fatalf("vtt body = %q", body)
		}
		if strings.Contains(body, "00:00:01,000") || !strings.Contains(body, "00:00:01.000") {
			t.Fatalf("comma decimals survived: %q", body)
		}
		// The live-playback shape (with a source id segment) resolves the same stream.
		rec = f.do(http.MethodGet, "/Videos/"+f.kidEp.ID+"/"+f.kidEp.ID+"/Subtitles/"+strconv.Itoa(f.episodeSubIdx)+"/whatever/Stream.vtt", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("live subtitle shape = %d", rec.Code)
		}
		// Bad indexes and unknown items.
		if rec := f.do(http.MethodGet, "/Videos/"+f.kidEp.ID+"/"+f.kidEp.ID+"/Subtitles/abc/Stream.vtt", f.tok, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("subtitle bad index = %d, want 400", rec.Code)
		}
		if rec := f.do(http.MethodGet, "/Videos/"+f.kidEp.ID+"/"+f.kidEp.ID+"/Subtitles/99/Stream.vtt", f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("subtitle missing index = %d, want 404", rec.Code)
		}
		if rec := f.do(http.MethodGet, "/Videos/deadbeefdeadbeef/deadbeefdeadbeef/Subtitles/0/Stream.vtt", f.tok, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("subtitle unknown item = %d, want 404", rec.Code)
		}
	})

	t.Run("theme songs and trailers", func(t *testing.T) {
		var theme struct {
			ThemeSongsResult  QueryResult
			ThemeVideosResult QueryResult
		}
		f.getJSON(t, "/Items/"+f.bigMovie.ID+"/ThemeMedia", f.tok, &theme)
		if len(theme.ThemeSongsResult.Items) != 1 {
			t.Fatalf("theme songs = %+v", theme.ThemeSongsResult)
		}
		song := theme.ThemeSongsResult.Items[0]
		rec := f.do(http.MethodGet, "/Audio/"+song.Id+"/stream", f.tok, "")
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Fatalf("theme stream = %d", rec.Code)
		}
		var videos QueryResult
		f.getJSON(t, "/Items/"+f.bigMovie.ID+"/ThemeVideos", f.tok, &videos)
		if len(videos.Items) != 0 {
			t.Fatalf("theme videos = %v", auditIDs(videos))
		}
		var songs QueryResult
		f.getJSON(t, "/Items/"+f.bigMovie.ID+"/ThemeSongs", f.tok, &songs)
		if len(songs.Items) != 1 {
			t.Fatalf("theme songs route = %v", auditIDs(songs))
		}

		var trailers []BaseItemDto
		f.getJSON(t, "/Items/"+f.bigMovie.ID+"/LocalTrailers", f.tok, &trailers)
		if len(trailers) != 1 || len(trailers[0].MediaStreams) == 0 {
			t.Fatalf("trailers = %+v", trailers)
		}
		var features []BaseItemDto
		f.getJSON(t, "/Items/"+f.bigMovie.ID+"/SpecialFeatures", f.tok, &features)
		if len(features) != 1 || len(features[0].MediaStreams) == 0 {
			t.Fatalf("special features = %+v", features)
		}
		// The user-scoped shapes resolve the same lists.
		if rec := f.do(http.MethodGet, "/Users/"+f.admin.ID+"/Items/"+f.bigMovie.ID+"/LocalTrailers", f.tok, ""); rec.Code != http.StatusOK {
			t.Fatalf("user-scoped trailers = %d", rec.Code)
		}
	})
}

// --- Adversarial and boundary inputs ---------------------------------------

// TestFullAuditAdversarialInputs throws malformed bodies, traversal paths and
// boundary numbers at every family of route and requires a clean status code.
func TestFullAuditAdversarialInputs(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)

	t.Run("malformed json bodies", func(t *testing.T) {
		cases := []struct{ method, path, body string }{
			{http.MethodPost, "/Users/AuthenticateByName", `{"Username":`},
			{http.MethodPost, "/Users/" + f.kid.ID + "/Password", `{"CurrentPw":`},
			{http.MethodPost, "/Items/" + f.kidEp.ID, `{"Name":`},
			{http.MethodPost, "/Collections", `{"Name":`},
			{http.MethodPost, "/Playlists/anything", `{"Name":`},
			{http.MethodPost, "/Users/" + f.tween.ID + "/Policy", `{"MaxParentalRating":`},
			{http.MethodPost, "/Users/New", `{"Name":`},
			{http.MethodPost, "/Users/" + f.admin.ID + "/Items/" + f.familyMovie.ID + "/UserData", `{"Played":`},
			{http.MethodPost, "/Items/RemoteSearch/Apply/" + f.bigMovie.ID, `{"Name":`},
		}
		for _, tc := range cases {
			rec := f.do(tc.method, tc.path, f.tok, tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s %s with a truncated body = %d, want 400", tc.method, tc.path, rec.Code)
			}
		}
	})

	t.Run("path traversal attempts", func(t *testing.T) {
		paths := []string{
			"/Items/../../../../etc/passwd/Images/Primary",
			"/Items/%2e%2e%2f%2e%2e%2fetc%2fpasswd/Images/Primary",
			"/Items/..%2f..%2fsecret/Images/Backdrop",
			"/Videos/" + f.bigMovie.ID + "/Trickplay/320/..%2f..%2f..%2fetc%2fpasswd.jpg",
			"/Videos/" + f.bigMovie.ID + "/Trickplay/320/../../0.jpg",
			"/Videos/" + f.bigMovie.ID + "/" + f.bigMovie.ID + "/Subtitles/../../Stream.vtt",
			"/Users/../../etc/passwd/Images/Primary",
			"/Items/../../etc/passwd/ExternalIdInfos",
		}
		for _, path := range paths {
			rec := f.do(http.MethodGet, path, f.tok, "")
			if rec.Code == http.StatusOK {
				body := rec.Body.String()
				if strings.Contains(body, "root:") || strings.Contains(body, "/etc/passwd") {
					t.Fatalf("%s leaked a file: %s", path, auditTruncate(body))
				}
			}
			if rec.Code >= 500 {
				t.Fatalf("%s = %d, want a clean 4xx", path, rec.Code)
			}
		}
	})

	t.Run("nul and control characters", func(t *testing.T) {
		for _, path := range []string{
			"/Items/%00/Images/Primary",
			"/Items/%00/PlaybackInfo",
			"/Videos/%00/stream",
			"/Items/" + f.bigMovie.ID + "/Trickplay/320/%00.jpg",
		} {
			rec := f.do(http.MethodGet, path, f.tok, "")
			if rec.Code >= 500 || rec.Code == http.StatusOK {
				t.Fatalf("%s = %d, want a clean 4xx", path, rec.Code)
			}
		}
		// NOTE: the user-scoped query route ignores its {uid} segment entirely and
		// answers for the *caller*, so a NUL user id is served (never leaked).
		if rec := f.do(http.MethodGet, "/Users/%00/Items", f.tok, ""); rec.Code != http.StatusOK {
			t.Fatalf("/Users/%%00/Items = %d, want the caller's own items", rec.Code)
		}
	})

	t.Run("unknown identifiers", func(t *testing.T) {
		cases := []struct {
			path string
			want int
		}{
			{"/Items/deadbeefdeadbeef", http.StatusNotFound},
			{"/Items/deadbeefdeadbeef/Images", http.StatusNotFound},
			{"/Items/deadbeefdeadbeef/ExternalIdInfos", http.StatusNotFound},
			{"/Items/deadbeefdeadbeef/LocalTrailers", http.StatusNotFound},
			{"/Items/deadbeefdeadbeef/ThemeMedia", http.StatusNotFound},
			{"/Videos/deadbeefdeadbeef/stream", http.StatusNotFound},
			{"/Videos/deadbeefdeadbeef/DirectUrl", http.StatusNotFound},
			{"/Items/deadbeefdeadbeef/Download", http.StatusNotFound},
			{"/Users/deadbeefdeadbeef", http.StatusNotFound},
			{"/Playlists/deadbeefdeadbeef/Items", http.StatusBadRequest},
			{"/Shows/deadbeefdeadbeef/Seasons", http.StatusOK}, // empty list, Jellyfin shape
			{"/Shows/deadbeefdeadbeef/Episodes", http.StatusOK},
		}
		for _, tc := range cases {
			if rec := f.do(http.MethodGet, tc.path, f.tok, ""); rec.Code != tc.want {
				t.Fatalf("%s = %d, want %d", tc.path, rec.Code, tc.want)
			}
		}
	})

	t.Run("repeated and unicode query values", func(t *testing.T) {
		rec := f.do(http.MethodGet, "/Users/"+f.admin.ID+"/Items?searchTerm=%00&limit=1", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("NUL search term = %d", rec.Code)
		}
		rec = f.do(http.MethodGet, "/Users/"+f.admin.ID+"/Items?searchTerm=%F0%9F%8E%AC&limit=1", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("unicode search term = %d", rec.Code)
		}
		// Repeated parameters keep the first value, never a panic.
		rec = f.do(http.MethodGet, "/Users/"+f.admin.ID+"/Items?limit=1&limit=2", f.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("repeated limit = %d", rec.Code)
		}
	})

	t.Run("oversized bodies are bounded", func(t *testing.T) {
		huge := `{"Name":"` + strings.Repeat("A", 200_000) + `"}`
		rec := f.do(http.MethodPost, "/Items/"+f.kidEp.ID, f.tok, huge)
		if rec.Code >= 500 {
			t.Fatalf("oversized metadata body = %d, want a bounded 4xx", rec.Code)
		}
		rec = f.do(http.MethodPost, "/Users/AuthenticateByName", "", huge)
		if rec.Code >= 500 {
			t.Fatalf("oversized login body = %d", rec.Code)
		}
	})

	t.Run("wrong methods", func(t *testing.T) {
		cases := []struct{ method, path string }{
			{http.MethodPatch, "/Users/" + f.kid.ID},
			{http.MethodDelete, "/Playlists"},
			{http.MethodPatch, "/Items/" + f.bigMovie.ID + "/Images"},
		}
		for _, tc := range cases {
			rec := f.do(tc.method, tc.path, f.tok, "")
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s = %d, want 404 from an unmatched route", tc.method, tc.path, rec.Code)
			}
		}
		// NOTE (minor router laxness): pure read routes such as /Users/Me, /Items,
		// /System/Info and /Items/Filters are method-agnostic, so an unrelated verb
		// still answers 200 instead of 405. Pinned here so a future change is visible.
		for _, tc := range []struct{ method, path string }{
			{http.MethodPut, "/Users/Me"},
			{http.MethodPatch, "/Items"},
			{http.MethodPost, "/System/Info"},
		} {
			if rec := f.do(tc.method, tc.path, f.tok, ""); rec.Code != http.StatusOK {
				t.Fatalf("%s %s = %d, want the method-agnostic 200", tc.method, tc.path, rec.Code)
			}
		}
	})

	t.Run("admin metadata edit", func(t *testing.T) {
		body := `{"Name":"Big Film Redux","Overview":"rewritten","OfficialRating":"PG-13","Genres":["Action"],"Tags":["edited"],"ProductionYear":2024,"CommunityRating":8.5}`
		if rec := f.do(http.MethodPost, "/Items/"+f.bigMovie.ID, f.tok, body); rec.Code != http.StatusNoContent {
			t.Fatalf("metadata edit = %d %s", rec.Code, rec.Body.String())
		}
		var dto BaseItemDto
		f.getJSON(t, "/Items/"+f.bigMovie.ID, f.tok, &dto)
		if dto.Name != "Big Film Redux" || dto.Overview != "rewritten" || dto.OfficialRating != "PG-13" {
			t.Fatalf("edited item = %+v", dto)
		}
		if dto.ProductionYear == nil || *dto.ProductionYear != 2024 {
			t.Fatalf("ProductionYear = %v", dto.ProductionYear)
		}
		// The parental level follows the new rating.
		item, err := f.st.GetItem(f.bigMovie.ID, "", false)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		if item.OfficialRating != "PG-13" {
			t.Fatalf("stored rating = %q", item.OfficialRating)
		}
		if rec := f.do(http.MethodPost, "/Items/deadbeefdeadbeef", f.tok, body); rec.Code != http.StatusNotFound {
			t.Fatalf("metadata edit of an unknown item = %d, want 404", rec.Code)
		}
	})

	t.Run("identify and refresh", func(t *testing.T) {
		rec := f.do(http.MethodPost, "/Items/RemoteSearch/Series", f.tok, `{"SearchInfo":{"Name":"Kid Show"}}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("remote search = %d", rec.Code)
		}
		var results []any
		if err := json.Unmarshal(rec.Body.Bytes(), &results); err != nil {
			t.Fatalf("decode remote search: %v", err)
		}
		if rec := f.do(http.MethodPost, "/Items/RemoteSearch/Series", f.tok, `not json`); rec.Code != http.StatusBadRequest {
			t.Fatalf("malformed remote search = %d, want 400", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Items/RemoteSearch/Apply/deadbeefdeadbeef", f.tok, `{"Name":"x"}`); rec.Code != http.StatusNotFound {
			t.Fatalf("apply on an unknown item = %d, want 404", rec.Code)
		}
		if rec := f.do(http.MethodPost, "/Items/"+f.kidEp.ID+"/Refresh", f.tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("refresh = %d, want 204", rec.Code)
		}
	})
}

// --- Real ffmpeg media (probe path with genuine codec data) ----------------

// TestFullAuditRealFFmpegProbe scans a library generated by the system ffmpeg and
// verifies the probe-derived DTO fields: real H.264/HEVC streams, real durations,
// MKV chapters mapped to Intro segments and a real .srt served as WebVTT.
func TestFullAuditRealFFmpegProbe(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("generates real media with ffmpeg; skipped under -short")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command(ffmpeg, append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)...)
		// A desktop session's LD_LIBRARY_PATH can shadow the system libs ffmpeg needs.
		env := make([]string, 0, len(os.Environ()))
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "LD_LIBRARY_PATH=") || strings.HasPrefix(kv, "LD_PRELOAD=") {
				continue
			}
			env = append(env, kv)
		}
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
		}
	}

	root := t.TempDir()
	media := filepath.Join(root, "media")
	data := filepath.Join(root, "data")
	movieDir := filepath.Join(media, "Movies", "Real Film (2022)")
	epDir := filepath.Join(media, "Shows", "Real Show", "Season 01")
	for _, d := range []string{movieDir, epDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	chapters := filepath.Join(root, "chapters.txt")
	if err := os.WriteFile(chapters, []byte(";FFMETADATA1\n"+
		"[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=20000\ntitle=Intro\n"+
		"[CHAPTER]\nTIMEBASE=1/1000\nSTART=40000\nEND=60000\ntitle=Credits\n"), 0o600); err != nil {
		t.Fatalf("chapters: %v", err)
	}

	// 60s H.264/AAC MKV carrying two real chapters.
	run("-f", "lavfi", "-i", "testsrc=size=320x180:rate=10:duration=60",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=60",
		"-i", chapters, "-map", "0:v", "-map", "1:a", "-map_metadata", "2", "-map_chapters", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "45",
		"-c:a", "aac", "-b:a", "32k", "-shortest",
		filepath.Join(epDir, "Real Show S01E01.mkv"))
	// 2s HEVC MP4 for the movie.
	run("-f", "lavfi", "-i", "testsrc=size=640x360:rate=10:duration=2",
		"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "log-level=none", "-crf", "40",
		filepath.Join(movieDir, "Real Film (2022).mp4"))
	if err := os.WriteFile(filepath.Join(epDir, "Real Show S01E01.en.srt"),
		[]byte("1\r\n00:00:01,000 --> 00:00:03,000\r\nReal cue\r\n"), 0o640); err != nil {
		t.Fatalf("srt: %v", err)
	}

	local, err := storage.NewLocalFS(media)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	movieLib := store.DeterministicID("library:Movies")
	showLib := store.DeterministicID("library:Shows")
	if err := st.SyncLibraries([]store.Library{
		{ID: showLib, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{ID: movieLib, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("libraries: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(http.NotFound))
	t.Cleanup(upstream.Close)
	fetcher := metadata.NewFetcher(filepath.Join(data, "images"), nil)
	fetcher.SetLocalTestServer(upstream.URL)
	if err := os.MkdirAll(filepath.Join(data, "images"), 0o750); err != nil {
		t.Fatalf("images dir: %v", err)
	}
	scanner := metadata.NewScanner(st, local, fetcher)
	if err := scanner.ScanSync(context.Background(), false); err != nil {
		t.Fatalf("scan: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.DataDir = data
	serverID, _ := st.GetOrCreateServerID()
	h := NewHandler(cfg, st, local, fetcher, scanner, serverID)
	t.Cleanup(h.Close)

	admin, err := st.CreateUser("realadmin", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	tok := auditSession(t, st, admin, "Audit", "RealBox", "dev-real")
	f := &auditFixture{h: h, st: st, dav: local, cfg: cfg, tok: tok, admin: admin, showLib: showLib, movie: movieLib}

	var eps QueryResult
	f.getJSON(t, "/Users/"+admin.ID+"/Items?includeItemTypes=Episode&fields=MediaSources", tok, &eps)
	if len(eps.Items) != 1 {
		t.Fatalf("episodes = %v", auditIDs(eps))
	}
	ep := eps.Items[0]
	if ep.RunTimeTicks == nil || *ep.RunTimeTicks < 590_000_000 || *ep.RunTimeTicks > 610_000_000 {
		t.Fatalf("episode runtime = %v, want about 60s of ticks", ep.RunTimeTicks)
	}
	if ep.Container != "mkv" {
		t.Fatalf("episode container = %q", ep.Container)
	}
	if len(ep.MediaSources) == 0 || len(ep.MediaSources[0].MediaStreams) == 0 {
		t.Fatal("episode media streams are empty")
	}
	var codec string
	var width int
	var subIdx = -1
	for _, s := range ep.MediaSources[0].MediaStreams {
		switch s.Type {
		case "Video":
			codec = s.Codec
			if s.Width != nil {
				width = *s.Width
			}
		case "Subtitle":
			if s.IsExternal {
				subIdx = s.Index
			}
		}
	}
	if codec != "h264" || width != 320 {
		t.Fatalf("episode video = %q %dpx, want h264 320px", codec, width)
	}
	if subIdx < 0 {
		t.Fatal("external subtitle stream missing")
	}

	var segs struct {
		Items []MediaSegmentDto
	}
	f.getJSON(t, "/MediaSegments/"+ep.Id, tok, &segs)
	if len(segs.Items) != 2 {
		t.Fatalf("segments = %+v, want Intro and Outro from real MKV chapters", segs.Items)
	}
	if segs.Items[0].Type != "Intro" || segs.Items[0].EndTicks != 200_000_000 {
		t.Fatalf("intro segment = %+v", segs.Items[0])
	}
	if segs.Items[1].Type != "Outro" || segs.Items[1].StartTicks != 400_000_000 {
		t.Fatalf("outro segment = %+v", segs.Items[1])
	}

	rec := f.do(http.MethodGet, "/Videos/"+ep.Id+"/"+ep.Id+"/Subtitles/"+strconv.Itoa(subIdx)+"/Stream.vtt", tok, "")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "WEBVTT") {
		t.Fatalf("real srt to vtt = %d %q", rec.Code, auditTruncate(rec.Body.String()))
	}
	if !strings.Contains(rec.Body.String(), "Real cue") {
		t.Fatalf("converted cue missing: %q", rec.Body.String())
	}

	var movies QueryResult
	f.getJSON(t, "/Users/"+admin.ID+"/Items?includeItemTypes=Movie&fields=MediaSources", tok, &movies)
	if len(movies.Items) != 1 {
		t.Fatalf("movies = %v", auditIDs(movies))
	}
	movie := movies.Items[0]
	if movie.Name != "Real Film" || movie.ProductionYear == nil || *movie.ProductionYear != 2022 {
		t.Fatalf("movie = %+v", movie)
	}
	if len(movie.MediaSources) == 0 {
		t.Fatal("movie has no media sources")
	}
	movieCodec := ""
	for _, s := range movie.MediaSources[0].MediaStreams {
		if s.Type == "Video" {
			movieCodec = s.Codec
		}
	}
	if movieCodec != "hevc" {
		t.Fatalf("movie codec = %q, want hevc from the real H.265 stream", movieCodec)
	}

	// A real file still streams with byte ranges.
	rec = f.do(http.MethodGet, "/Videos/"+ep.Id+"/stream", tok, "")
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("real stream = %d (%d bytes)", rec.Code, rec.Body.Len())
	}
}
