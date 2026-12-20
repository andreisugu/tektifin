package jellyfin

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// batch1SRT is a SubRip sidecar carrying a UTF-8 BOM, CRLF endings and
// comma-decimal timestamps: exactly what the browser-facing converter must fix.
const batch1SRT = "\xEF\xBB\xBF1\r\n00:00:01,000 --> 00:00:04,000\r\nHello, Tektifin\r\n\r\n2\r\n00:00:05,500 --> 00:00:07,250\r\nSecond cue\r\n"

const batch1SRTAsVTT = "WEBVTT\n\n1\n00:00:01.000 --> 00:00:04.000\nHello, Tektifin\n\n2\n00:00:05.500 --> 00:00:07.250\nSecond cue\n"

type batch1Env struct {
	t   *testing.T
	h   *Handler
	st  *store.Store
	cfg *config.Config

	admin     *store.User
	viewer    *store.User
	friend    *store.User
	adminTok  string
	viewerTok string
	friendTok string

	showsLibID string
	movieLibID string
	serID      string
	seaID      string
	epID       string
	movieID    string
	versionID  string
}

// newBatch1Env builds an in-memory Jellyfin API fixture with a Shows library
// (Series/Season/Episode + sidecar SRT) and a Movies library (multi-version).
func newBatch1Env(t *testing.T) *batch1Env {
	t.Helper()

	davSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, ".eng.srt"):
			w.Header().Set("Content-Type", "application/x-subrip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(batch1SRT))
		case strings.HasSuffix(r.URL.Path, ".eng.vtt"):
			w.Header().Set("Content-Type", "text/vtt")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:04.000\nSidecar VTT\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(davSrv.Close)

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	serverID, err := st.GetOrCreateServerID()
	if err != nil {
		t.Fatalf("server id: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.StreamBaseURL = "http://192.0.2.10:8080"
	cfg.LANStreamBaseURL = "http://192.168.1.1:8080"
	cfg.Secrets.StreamSecret = "0123456789abcdef0123456789abcdef"

	dav, err := storage.NewClient(davSrv.URL+"/Media", "u", "p", cfg.StreamBaseURL, cfg.Secrets.StreamSecret, time.Hour)
	if err != nil {
		t.Fatalf("dav client: %v", err)
	}
	fetcher := metadata.NewFetcher(t.TempDir(), nil)
	h := NewHandler(cfg, st, dav, fetcher, nil, serverID)

	admin, err := st.CreateUser("admin", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	viewer, err := st.CreateUser("viewer", "secret456", false, "auto")
	if err != nil {
		t.Fatalf("viewer: %v", err)
	}
	friend, err := st.CreateUser("raluca", "secret789", false, "auto")
	if err != nil {
		t.Fatalf("friend: %v", err)
	}

	adminSess, err := st.CreateSession(admin.ID, "Fladder", "Pixel", "px1", "0.7.0", false, "")
	if err != nil {
		t.Fatalf("admin session: %v", err)
	}
	viewerSess, err := st.CreateSession(viewer.ID, "Findroid", "Tablet", "tb1", "0.7.0", false, "")
	if err != nil {
		t.Fatalf("viewer session: %v", err)
	}
	friendSess, err := st.CreateSession(friend.ID, "Infuse", "AppleTV", "atv1", "7.8", false, "")
	if err != nil {
		t.Fatalf("friend session: %v", err)
	}

	env := &batch1Env{
		t:          t,
		h:          h,
		st:         st,
		cfg:        cfg,
		admin:      admin,
		viewer:     viewer,
		friend:     friend,
		adminTok:   adminSess.Token,
		viewerTok:  viewerSess.Token,
		friendTok:  friendSess.Token,
		showsLibID: store.DeterministicID("library:Shows"),
		movieLibID: store.DeterministicID("library:Movies"),
		serID:      store.DeterministicID("series:Shows/The Mentalist"),
		seaID:      store.DeterministicID("season:Shows/The Mentalist:S1"),
		epID:       store.DeterministicID("episode:Shows/The Mentalist/Season 01/S01E01.mkv"),
		movieID:    store.DeterministicID("movie:Movies/Dune/Dune 4K.mkv"),
		versionID:  store.DeterministicID("version:Movies/Dune/Dune 1080p.mkv"),
	}

	if err := st.SyncLibraries([]store.Library{
		{ID: env.showsLibID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{ID: env.movieLibID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("libraries: %v", err)
	}

	mustUpsert(t, st, &store.Item{
		ID: env.serID, LibraryID: env.showsLibID, ParentID: env.showsLibID, Kind: "Series", Name: "The Mentalist",
		SortName:    "mentalist",
		ProviderIDs: map[string]string{"Imdb": "tt1196946", "Tvdb": "82459"},
		Genres:      []string{"Crime", "Science Fiction"},
		Studios:     []string{"CBS"},
		People:      []store.Person{{Name: "Simon Baker", Role: "Patrick Jane", Type: "Actor"}},
	})
	mustUpsert(t, st, &store.Item{
		ID: env.seaID, LibraryID: env.showsLibID, ParentID: env.serID, SeriesID: env.serID,
		Kind: "Season", Name: "Season 1", SeasonNum: 1,
	})
	mustUpsert(t, st, &store.Item{
		ID: env.epID, LibraryID: env.showsLibID, ParentID: env.seaID, SeriesID: env.serID, SeasonID: env.seaID,
		Kind: "Episode", Name: "Pilot", SortName: "pilot",
		RelPath: "Shows/The Mentalist/Season 01/S01E01.mkv", SizeBytes: 4096, Container: "mkv",
		SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 10_000_000,
	})
	mustStreams(t, st, env.epID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080, IsDefault: true},
		{StreamIndex: 1, StreamType: "Audio", Codec: "aac", Language: "eng", Channels: 2, IsDefault: true},
		{StreamIndex: 2, StreamType: "Audio", Codec: "opus", Language: "jpn", Channels: 2},
		{StreamIndex: 3, StreamType: "Subtitle", Codec: "subrip", Language: "eng", IsExternal: true, ExternalRelPath: "Shows/The Mentalist/Season 01/S01E01.eng.srt"},
		{StreamIndex: 4, StreamType: "Subtitle", Codec: "subrip", Language: "ron"},
		{StreamIndex: 5, StreamType: "Subtitle", Codec: "subrip", Language: "eng", IsForced: true},
	})

	mustUpsert(t, st, &store.Item{
		ID: env.movieID, LibraryID: env.movieLibID, ParentID: env.movieLibID, Kind: "Movie", Name: "Dune",
		SortName: "dune", RelPath: "Movies/Dune/Dune 4K.mkv", SizeBytes: 2000, Container: "mkv",
		Genres: []string{"Science Fiction"}, Studios: []string{"Legendary"},
		Overview: strings.Repeat("Spice, sandworms and dynastic politics. ", 12),
		Versions: []store.MediaVersion{{ID: env.versionID, Name: "Dune 1080p", RelPath: "Movies/Dune/Dune 1080p.mkv", SizeBytes: 1000, Container: "mkv"}},
	})
	mustStreams(t, st, env.movieID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 3840, Height: 2160, IsDefault: true},
		{StreamIndex: 1, StreamType: "Audio", Codec: "truehd", Language: "eng", Channels: 8, IsDefault: true},
		{StreamIndex: 2, StreamType: "Audio", Codec: "aac", Language: "ron", Channels: 2},
	})
	// Extra movies so list responses are comfortably larger than gzipMinBytes.
	for i := 1; i <= 8; i++ {
		id := store.DeterministicID(fmt.Sprintf("movie:Movies/Filler/Filler %02d.mkv", i))
		mustUpsert(t, st, &store.Item{
			ID: id, LibraryID: env.movieLibID, ParentID: env.movieLibID, Kind: "Movie",
			Name: fmt.Sprintf("Filler %02d", i), SortName: fmt.Sprintf("filler %02d", i),
			RelPath:  fmt.Sprintf("Movies/Filler/Filler %02d.mkv", i),
			Overview: strings.Repeat("Filler overview for gzip coverage. ", 8),
			Genres:   []string{"Drama"},
		})
	}
	return env
}

func mustUpsert(t *testing.T, st *store.Store, it *store.Item) {
	t.Helper()
	if err := st.UpsertItem(it); err != nil {
		t.Fatalf("upsert %s: %v", it.ID, err)
	}
}

func mustStreams(t *testing.T, st *store.Store, itemID string, streams []store.MediaStream) {
	t.Helper()
	if err := st.ReplaceMediaStreams(itemID, streams); err != nil {
		t.Fatalf("streams %s: %v", itemID, err)
	}
}

func (e *batch1Env) do(method, path, token string, body []byte) *httptest.ResponseRecorder {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *batch1Env) getJSON(path, token string, out any) *httptest.ResponseRecorder {
	e.t.Helper()
	rec := e.do(http.MethodGet, path, token, nil)
	if rec.Code != http.StatusOK {
		e.t.Fatalf("GET %s = %d body=%s", path, rec.Code, rec.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			e.t.Fatalf("GET %s decode: %v body=%s", path, err, rec.Body.String())
		}
	}
	return rec
}

// --- 1. Pooled gzip middleware ---

func TestGzipMiddlewareCompression(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)

	req := httptest.NewRequest(http.MethodGet, "/Users/"+e.admin.ID+"/Items?includeItemTypes=Movie&limit=50", nil)
	req.Header.Set("X-Emby-Token", e.adminTok)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", got)
	}
	if got := rec.Header().Get("Content-Length"); got != "" {
		t.Fatalf("Content-Length = %q, want stripped before gzip", got)
	}
	gz, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	plain, err := io.ReadAll(gz)
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	if len(plain) < gzipMinBytes {
		t.Fatalf("payload %d bytes never reached the %d byte threshold", len(plain), gzipMinBytes)
	}
	var qr QueryResult
	if err := json.Unmarshal(plain, &qr); err != nil {
		t.Fatalf("decoded body is not JSON: %v", err)
	}
	if qr.TotalRecordCount < 9 {
		t.Fatalf("TotalRecordCount = %d, want the 9 movies", qr.TotalRecordCount)
	}
}

func TestGzipMiddlewareSkipsTinyBodies(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	req := httptest.NewRequest(http.MethodGet, "/System/Ping", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want none below %d bytes", got, gzipMinBytes)
	}
	if !strings.Contains(rec.Body.String(), "Jellyfin Server") {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

func TestGzipMiddlewareSkipsIneligibleRequests(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	bigPath := "/Users/" + e.admin.ID + "/Items?includeItemTypes=Movie&limit=50"

	cases := []struct {
		name    string
		method  string
		path    string
		headers map[string]string
	}{
		{name: "no accept-encoding", method: http.MethodGet, path: bigPath},
		{name: "head", method: http.MethodHead, path: bigPath, headers: map[string]string{"Accept-Encoding": "gzip"}},
		{name: "websocket upgrade", method: http.MethodGet, path: bigPath, headers: map[string]string{"Accept-Encoding": "gzip", "Upgrade": "websocket"}},
		{name: "q=0 refusal", method: http.MethodGet, path: bigPath, headers: map[string]string{"Accept-Encoding": "gzip;q=0"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			req.Header.Set("X-Emby-Token", e.adminTok)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)
			if got := rec.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("Content-Encoding = %q, want none", got)
			}
		})
	}
}

func TestGzipMiddlewareSkipsMediaPaths(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	req := httptest.NewRequest(http.MethodGet, "/Videos/"+e.epID+"/DirectUrl", nil)
	req.Header.Set("X-Emby-Token", e.adminTok)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.Len() < gzipMinBytes {
		t.Fatalf("DirectUrl payload %d bytes is too small to prove the media-path skip", rec.Body.Len())
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, media paths must stream verbatim", got)
	}
}

func TestGzipMiddlewareLeavesNoContentAlone(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	req := httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Ping", nil)
	req.Header.Set("X-Emby-Token", e.adminTok)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("code = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q on a 204", got)
	}
}

// --- 2. Subtitle routes & SRT -> WebVTT ---

func TestSRTToWebVTTConversion(t *testing.T) {
	t.Parallel()
	got := string(srtToWebVTT([]byte(batch1SRT)))
	if got != batch1SRTAsVTT {
		t.Fatalf("converted cue block mismatch\n got=%q\nwant=%q", got, batch1SRTAsVTT)
	}
	if strings.Contains(got, "\xEF\xBB\xBF") {
		t.Fatal("BOM survived conversion")
	}
	if strings.Contains(got, "\r") {
		t.Fatal("CRLF survived conversion")
	}
	if !strings.HasPrefix(got, "WEBVTT\n\n") {
		t.Fatal("missing WEBVTT header")
	}
	if strings.Contains(got, "00:00:01,000") {
		t.Fatal("comma-decimal timestamp survived conversion")
	}
	if !strings.Contains(got, "Hello, Tektifin") {
		t.Fatal("cue text punctuation was rewritten")
	}
}

func TestSubtitleRouteShapes(t *testing.T) {
	t.Parallel()
	// 5, 6 and 7 segment forms must all resolve to the same sidecar cue stream.
	cases := map[string]string{
		"5 segments": "/Videos/%s/Subtitles/3/Stream.vtt",
		"6 segments": "/Videos/%s/%s/Subtitles/3/Stream.vtt",
		"7 segments": "/Videos/%s/%s/Subtitles/3/0/Stream.vtt",
	}
	for name, pattern := range cases {
		t.Run(name, func(t *testing.T) {
			env := newBatch1Env(t)
			path := strings.ReplaceAll(pattern, "%s", env.epID)
			rec := env.do(http.MethodGet, path, env.adminTok, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d body=%s", path, rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Content-Type"); got != "text/vtt; charset=utf-8" {
				t.Fatalf("Content-Type = %q", got)
			}
			if got := rec.Header().Get("Cache-Control"); got != "public, max-age=3600" {
				t.Fatalf("Cache-Control = %q", got)
			}
			if rec.Body.String() != batch1SRTAsVTT {
				t.Fatalf("body = %q, want converted WebVTT", rec.Body.String())
			}
		})
	}
}

func TestSubtitleStreamEnforcesLibraryACL(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("permissions: %v", err)
	}
	rec := e.do(http.MethodGet, "/Videos/"+e.epID+"/"+e.epID+"/Subtitles/3/0/Stream.vtt", e.viewerTok, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403 for a library the user cannot access", rec.Code)
	}
}

// --- 3. Smart subtitle mode ---

func TestLangMatchesAliases(t *testing.T) {
	t.Parallel()
	matches := [][2]string{
		{"en", "eng"}, {"eng", "EN"}, {"ja", "jpn"}, {"ro", "rum"}, {"ro", "ron"},
		{"es", "spa"}, {"fr", "fre"}, {"de", "ger"}, {"de", "deu"}, {"zh", "chi"},
		{"nl", "dut"}, {"el", "gre"}, {"en-US", "eng"}, {"pt-BR", "por"},
	}
	for _, pair := range matches {
		if !langMatches(pair[0], pair[1]) {
			t.Fatalf("langMatches(%q, %q) = false, want true", pair[0], pair[1])
		}
	}
	mismatches := [][2]string{{"en", "ro"}, {"ja", "en"}, {"", "eng"}, {"eng", ""}, {"xx", "en"}}
	for _, pair := range mismatches {
		if langMatches(pair[0], pair[1]) {
			t.Fatalf("langMatches(%q, %q) = true, want false", pair[0], pair[1])
		}
	}
}

func batch1Streams() []store.MediaStream {
	return []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", IsDefault: true},
		{StreamIndex: 1, StreamType: "Audio", Codec: "aac", Language: "eng", IsDefault: true},
		{StreamIndex: 2, StreamType: "Audio", Codec: "opus", Language: "jpn"},
		{StreamIndex: 3, StreamType: "Subtitle", Codec: "subrip", Language: "eng", IsExternal: true},
		{StreamIndex: 4, StreamType: "Subtitle", Codec: "subrip", Language: "eng", IsForced: true},
	}
}

func TestSmartSubtitleMode(t *testing.T) {
	t.Parallel()
	streams := batch1Streams()

	// English audio already matches: Smart must not enable full dialogue subs.
	u := &store.User{AudioLang: "en", SubtitleLang: "eng", SubtitleMode: "Smart"}
	audio, sub := pickPreferredStreams(streams, u, nil)
	if audio == nil || *audio != 1 {
		t.Fatalf("audio = %v, want English track 1", audio)
	}
	if sub == nil || *sub != 4 {
		t.Fatalf("sub = %v, want forced English track 4 (no full dialogue subs)", sub)
	}

	// Japanese-only audio when the user wants English: pick the full English
	// subtitle, preferring the external sidecar over an embedded track.
	jpnOnly := []store.MediaStream{
		streams[0],
		{StreamIndex: 2, StreamType: "Audio", Codec: "opus", Language: "jpn", IsDefault: true},
		{StreamIndex: 3, StreamType: "Subtitle", Codec: "subrip", Language: "eng", IsExternal: true},
		{StreamIndex: 4, StreamType: "Subtitle", Codec: "subrip", Language: "eng", IsForced: true},
		{StreamIndex: 6, StreamType: "Subtitle", Codec: "subrip", Language: "eng"},
	}
	uJpn := &store.User{AudioLang: "eng", SubtitleLang: "eng", SubtitleMode: "Smart"}
	audio, sub = pickPreferredStreams(jpnOnly, uJpn, nil)
	if audio == nil || *audio != 2 {
		t.Fatalf("audio = %v, want the Japanese track 2", audio)
	}
	if sub == nil || *sub != 3 {
		t.Fatalf("sub = %v, want the external non-forced English track 3", sub)
	}

	// With no English audio available at all, Smart still picks English subtitles.
	noEnglishAudio := []store.MediaStream{
		streams[0],
		{StreamIndex: 2, StreamType: "Audio", Codec: "opus", Language: "jpn", IsDefault: true},
		{StreamIndex: 3, StreamType: "Subtitle", Codec: "subrip", Language: "eng"},
	}
	audio, sub = pickPreferredStreams(noEnglishAudio, uJpn, nil)
	if audio == nil || *audio != 2 {
		t.Fatalf("audio = %v, want Japanese track 2", audio)
	}
	if sub == nil || *sub != 3 {
		t.Fatalf("sub = %v, want English track 3", sub)
	}

	// ISO 639-1 preference against 639-2 tagged tracks must still match.
	uAlias := &store.User{AudioLang: "en", SubtitleLang: "en", SubtitleMode: "Smart"}
	audio, sub = pickPreferredStreams(streams, uAlias, nil)
	if audio == nil || *audio != 1 || sub == nil || *sub != 4 {
		t.Fatalf("alias matching failed: audio=%v sub=%v", audio, sub)
	}
}

func TestSubtitleModesNonSmart(t *testing.T) {
	t.Parallel()
	streams := batch1Streams()

	// None: never a subtitle.
	audio, sub := pickPreferredStreams(streams, &store.User{SubtitleLang: "eng", SubtitleMode: "None"}, nil)
	if audio == nil || sub != nil {
		t.Fatalf("None mode: audio=%v sub=%v", audio, sub)
	}
	// OnlyForced: forced subtitle only.
	if _, sub = pickPreferredStreams(streams, &store.User{SubtitleLang: "eng", SubtitleMode: "OnlyForced"}, nil); sub == nil || *sub != 4 {
		t.Fatalf("OnlyForced sub = %v, want 4", sub)
	}
	// Always: preferred language, or the first subtitle when nothing matches.
	if _, sub = pickPreferredStreams(streams, &store.User{SubtitleLang: "eng", SubtitleMode: "Always"}, nil); sub == nil || *sub != 3 {
		t.Fatalf("Always sub = %v, want 3", sub)
	}
	if _, sub = pickPreferredStreams(streams, &store.User{SubtitleLang: "kor", SubtitleMode: "Always"}, nil); sub == nil || *sub != 3 {
		t.Fatalf("Always fallback sub = %v, want the first available track", sub)
	}
	// Default: preferred language, else the container default/forced flag only.
	if _, sub = pickPreferredStreams(streams, &store.User{SubtitleLang: "ron", SubtitleMode: "Default"}, nil); sub == nil || *sub != 4 {
		t.Fatalf("Default fallback sub = %v, want forced track 4", sub)
	}
	noDefault := []store.MediaStream{
		streams[0],
		streams[1],
		{StreamIndex: 3, StreamType: "Subtitle", Codec: "subrip", Language: "eng"},
	}
	if _, sub = pickPreferredStreams(noDefault, &store.User{SubtitleLang: "ron", SubtitleMode: "Default"}, nil); sub != nil {
		t.Fatalf("Default sub = %v, want nil when nothing is default or forced", sub)
	}
	// Per-series memory wins over the user preference (jpn audio, ron subs);
	// no ron track exists so Default mode falls back to the forced flag.
	sp := &store.SeriesPref{AudioLang: "jpn", SubtitleLang: "ron"}
	audio, sub = pickPreferredStreams(streams, &store.User{AudioLang: "eng", SubtitleLang: "eng", SubtitleMode: "Default"}, sp)
	if audio == nil || *audio != 2 || sub == nil || *sub != 4 {
		t.Fatalf("series memory: audio=%v sub=%v", audio, sub)
	}
}

// --- 4. UserData routes & ACL enforcement ---

func TestUserDataRoutes(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	if _, err := e.st.UpdateProgress(e.admin.ID, e.epID, 600_000_000, false); err != nil {
		t.Fatalf("progress: %v", err)
	}

	paths := []string{
		"/UserItems/" + e.epID + "/UserData",
		"/Users/" + e.admin.ID + "/Items/" + e.epID + "/UserData",
		"/UserItems/ItemUserData?itemId=" + e.epID,
	}
	for _, p := range paths {
		var ud UserItemDataDto
		e.getJSON(p, e.adminTok, &ud)
		if ud.ItemId != e.epID {
			t.Fatalf("GET %s ItemId = %q, want %q", p, ud.ItemId, e.epID)
		}
		if ud.PlaybackPositionTicks != 600_000_000 {
			t.Fatalf("GET %s PositionTicks = %d", p, ud.PlaybackPositionTicks)
		}
	}

	if rec := e.do(http.MethodGet, "/UserItems/"+e.epID+"/UserData", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous code = %d, want 401", rec.Code)
	}
}

func TestLibraryACLEnforcement(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("permissions: %v", err)
	}

	cases := []struct {
		name   string
		method string
		path   string
		body   []byte
	}{
		{"userdata", http.MethodGet, "/UserItems/" + e.epID + "/UserData", nil},
		{"playbackinfo", http.MethodPost, "/Items/" + e.epID + "/PlaybackInfo", []byte(`{}`)},
		{"mediasegments", http.MethodGet, "/MediaSegments/" + e.epID, nil},
		{"progress", http.MethodPost, "/Sessions/Playing/Progress", []byte(`{"ItemId":"` + e.epID + `","PositionTicks":1}`)},
		{"seasons", http.MethodGet, "/Shows/" + e.serID + "/Seasons", nil},
		{"episodes", http.MethodGet, "/Shows/" + e.serID + "/Episodes", nil},
		{"item", http.MethodGet, "/Items/" + e.epID, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := e.do(tc.method, tc.path, e.viewerTok, tc.body)
			want := http.StatusForbidden
			if tc.name == "playbackinfo" {
				want = http.StatusNotFound
			}
			if rec.Code != want {
				t.Fatalf("%s %s = %d body=%s, want %d", tc.method, tc.path, rec.Code, rec.Body.String(), want)
			}
		})
	}

	// The Movies library is still allowed for that user.
	var movie BaseItemDto
	e.getJSON("/Items/"+e.movieID, e.viewerTok, &movie)
	if movie.Name != "Dune" {
		t.Fatalf("allowed library read returned %q", movie.Name)
	}
}

// --- 5. Sessions: NowPlayingItem / PlayState ---

func TestSessionsExposeNowPlayingAndPlayState(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)

	body := []byte(`{"ItemId":"` + e.epID + `","MediaSourceId":"` + e.epID + `","PositionTicks":6000000000,"IsPaused":true,"AudioStreamIndex":2,"SubtitleStreamIndex":3}`)
	if rec := e.do(http.MethodPost, "/Sessions/Playing/Progress", e.adminTok, body); rec.Code != http.StatusNoContent {
		t.Fatalf("progress = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := e.do(http.MethodPost, "/Sessions/Playing/Progress", e.friendTok, []byte(`{"ItemId":"`+e.movieID+`","PositionTicks":1000}`)); rec.Code != http.StatusNoContent {
		t.Fatalf("friend progress = %d", rec.Code)
	}

	var sessions []SessionInfoDto
	e.getJSON("/Sessions", e.adminTok, &sessions)
	if len(sessions) != 2 {
		t.Fatalf("sessions = %d, want the caller plus one other stream", len(sessions))
	}
	own := sessions[0]
	if own.Id != e.adminTok[:32] {
		t.Fatalf("own session id = %q", own.Id)
	}
	if own.NowPlayingItem == nil || own.NowPlayingItem.Name != "Pilot" {
		t.Fatalf("own NowPlayingItem = %+v", own.NowPlayingItem)
	}
	if own.PlayState == nil {
		t.Fatal("own PlayState is missing")
	}
	if p17TicksValue(own.PlayState.PositionTicks) != 6000000000 || !own.PlayState.IsPaused {
		t.Fatalf("own PlayState = %+v", own.PlayState)
	}
	if own.PlayState.MediaSourceId != e.epID {
		t.Fatalf("MediaSourceId = %q", own.PlayState.MediaSourceId)
	}
	if own.PlayState.AudioStreamIndex == nil || *own.PlayState.AudioStreamIndex != 2 {
		t.Fatalf("AudioStreamIndex = %v", own.PlayState.AudioStreamIndex)
	}
	if own.PlayState.SubtitleStreamIndex == nil || *own.PlayState.SubtitleStreamIndex != 3 {
		t.Fatalf("SubtitleStreamIndex = %v", own.PlayState.SubtitleStreamIndex)
	}

	other := sessions[1]
	if other.UserName != e.friend.Username {
		t.Fatalf("second session user = %q", other.UserName)
	}
	if other.NowPlayingItem == nil || other.NowPlayingItem.Name != "Dune" {
		t.Fatalf("admin view of another stream NowPlayingItem = %+v", other.NowPlayingItem)
	}
	if other.PlayState == nil || p17TicksValue(other.PlayState.PositionTicks) != 1000 {
		t.Fatalf("other PlayState = %+v", other.PlayState)
	}

	// A non-admin caller only sees their own session, without other streams.
	var viewerSessions []SessionInfoDto
	e.getJSON("/Sessions", e.viewerTok, &viewerSessions)
	if len(viewerSessions) != 1 || viewerSessions[0].NowPlayingItem != nil {
		t.Fatalf("viewer sessions = %+v", viewerSessions)
	}
}

func TestSessionsPingAndActiveEncodings(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	if rec := e.do(http.MethodPost, "/Sessions/Playing/Progress", e.adminTok, []byte(`{"ItemId":"`+e.epID+`","PositionTicks":10}`)); rec.Code != http.StatusNoContent {
		t.Fatalf("progress = %d", rec.Code)
	}
	before, ok := e.h.ActiveSessions().Get(e.adminTok)
	if !ok {
		t.Fatal("stream not tracked")
	}

	rec := e.do(http.MethodPost, "/Sessions/Playing/Ping", e.adminTok, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("ping = %d, want 204", rec.Code)
	}
	after, ok := e.h.ActiveSessions().Get(e.adminTok)
	if !ok {
		t.Fatal("ping dropped the stream")
	}
	if after.UpdatedAt < before.UpdatedAt {
		t.Fatalf("UpdatedAt went backwards: %d -> %d", before.UpdatedAt, after.UpdatedAt)
	}

	if rec := e.do(http.MethodDelete, "/Videos/ActiveEncodings", e.adminTok, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("ActiveEncodings = %d, want 204", rec.Code)
	}
}

// --- 6. Item images: inventory, admin mutations, ETag ---

func TestItemImageInventoryUploadDelete(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)

	var empty []ImageInfoDto
	e.getJSON("/Items/"+e.movieID+"/Images", e.adminTok, &empty)
	if len(empty) != 0 {
		t.Fatalf("inventory = %+v, want empty", empty)
	}

	// Unauthenticated uploads must not reach the public route.
	if rec := e.do(http.MethodPost, "/Items/"+e.movieID+"/Images/Primary", "", batch1JPEG()); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous upload = %d, want 401", rec.Code)
	}
	// Non-admins are refused.
	if rec := e.do(http.MethodPost, "/Items/"+e.movieID+"/Images/Primary", e.viewerTok, batch1JPEG()); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin upload = %d, want 403", rec.Code)
	}
	// Admins may upload.
	if rec := e.do(http.MethodPost, "/Items/"+e.movieID+"/Images/Primary", e.adminTok, batch1JPEG()); rec.Code != http.StatusNoContent {
		t.Fatalf("admin upload = %d body=%s", rec.Code, rec.Body.String())
	}

	var inventory []ImageInfoDto
	e.getJSON("/Items/"+e.movieID+"/Images", e.adminTok, &inventory)
	if len(inventory) != 1 || inventory[0].ImageType != "Primary" {
		t.Fatalf("inventory = %+v, want one Primary entry", inventory)
	}
	if inventory[0].ImageTag == "" || inventory[0].Size == 0 || inventory[0].Path == "" {
		t.Fatalf("inventory entry incomplete: %+v", inventory[0])
	}

	// Public read, ETag revalidation and HEAD support.
	imgRec := e.do(http.MethodGet, "/Items/"+e.movieID+"/Images/Primary", "", nil)
	if imgRec.Code != http.StatusOK {
		t.Fatalf("image GET = %d", imgRec.Code)
	}
	etag := imgRec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	req := httptest.NewRequest(http.MethodGet, "/Items/"+e.movieID+"/Images/Primary", nil)
	req.Header.Set("If-None-Match", etag)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match = %d, want 304", rec.Code)
	}
	headRec := e.do(http.MethodHead, "/Items/"+e.movieID+"/Images/Primary", "", nil)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD = %d body=%d", headRec.Code, headRec.Body.Len())
	}

	// Non-admin delete refused, admin delete clears the slot.
	if rec := e.do(http.MethodDelete, "/Items/"+e.movieID+"/Images/Primary", e.viewerTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin delete = %d, want 403", rec.Code)
	}
	if rec := e.do(http.MethodDelete, "/Items/"+e.movieID+"/Images/Primary", e.adminTok, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("admin delete = %d", rec.Code)
	}
	var cleared []ImageInfoDto
	e.getJSON("/Items/"+e.movieID+"/Images", e.adminTok, &cleared)
	if len(cleared) != 0 {
		t.Fatalf("inventory after delete = %+v", cleared)
	}
	if rec := e.do(http.MethodGet, "/Items/"+e.movieID+"/Images/Primary", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("image GET after delete = %d, want 404", rec.Code)
	}
}

func batch1JPEG() []byte {
	img := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, make([]byte, 600)...)
	img = append(img, 0xFF, 0xD9)
	return img
}

// --- 6b. ExternalIdInfos, Genres/Studios/Persons ---

func TestExternalIDInfos(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	var infos []ExternalIdInfo
	e.getJSON("/Items/"+e.serID+"/ExternalIdInfos", e.adminTok, &infos)
	if len(infos) != 2 {
		t.Fatalf("infos = %+v, want Imdb and Tvdb", infos)
	}
	byKey := map[string]ExternalIdInfo{}
	for _, info := range infos {
		byKey[info.Key] = info
	}
	if got := byKey["Imdb"].UrlFormatString; got != "https://www.imdb.com/title/{0}" {
		t.Fatalf("Imdb url = %q", got)
	}
	if got := byKey["Tvdb"].UrlFormatString; got != "https://thetvdb.com/dereferrer/series/{0}" {
		t.Fatalf("Tvdb url = %q", got)
	}
	if byKey["Imdb"].Type != "Series" {
		t.Fatalf("Imdb type = %q", byKey["Imdb"].Type)
	}
}

func TestGenresStudiosPersonsLookup(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)

	var genre BaseItemDto
	e.getJSON("/Genres/Science%20Fiction", e.adminTok, &genre)
	if genre.Type != "Genre" || genre.Name != "Science Fiction" {
		t.Fatalf("genre = %+v", genre)
	}
	if want := store.DeterministicID("genre:science fiction"); genre.Id != want {
		t.Fatalf("genre id = %q, want %q", genre.Id, want)
	}

	var studio BaseItemDto
	e.getJSON("/Studios/CBS", e.adminTok, &studio)
	if studio.Type != "Studio" || studio.Name != "CBS" {
		t.Fatalf("studio = %+v", studio)
	}
	studioID := store.DeterministicID("studio:cbs")
	var byID BaseItemDto
	e.getJSON("/Studios/"+studioID, e.adminTok, &byID)
	if byID.Name != "CBS" {
		t.Fatalf("studio by id = %+v, want the resolved name", byID)
	}

	personID := store.DeterministicID("person:simon baker")
	var person BaseItemDto
	e.getJSON("/Persons/"+personID, e.adminTok, &person)
	if person.Name != "Simon Baker" || person.Type != "Person" {
		t.Fatalf("person = %+v", person)
	}
}

// --- 6c. Suggestions, Root, Plugins, Tasks, Storage, Localization ---

func TestSuggestionsAndRoot(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)

	var suggestions QueryResult
	e.getJSON("/Users/"+e.admin.ID+"/Suggestions", e.adminTok, &suggestions)
	if len(suggestions.Items) == 0 {
		t.Fatal("suggestions returned nothing for a fresh user")
	}
	if suggestions.TotalRecordCount == 0 {
		t.Fatal("suggestions TotalRecordCount = 0")
	}
	var routed QueryResult
	e.getJSON("/Items/Suggestions?type=Movie&limit=2", e.adminTok, &routed)
	if len(routed.Items) == 0 || len(routed.Items) > 2 {
		t.Fatalf("type/limit not honored: %+v", routed.Items)
	}
	for _, it := range routed.Items {
		if it.Type != "Movie" {
			t.Fatalf("type filter leaked %q", it.Type)
		}
	}

	// Once everything is played the fallback must still answer.
	for _, it := range []string{e.movieID, e.serID} {
		if _, err := e.st.SetPlayed(e.admin.ID, it, true); err != nil {
			t.Fatalf("set played %s: %v", it, err)
		}
	}
	var fallback QueryResult
	e.getJSON("/Users/"+e.admin.ID+"/Suggestions", e.adminTok, &fallback)
	if len(fallback.Items) == 0 {
		t.Fatal("suggestions fallback returned nothing when everything is played")
	}

	for _, path := range []string{"/Items/Root", "/Users/" + e.admin.ID + "/Items/Root"} {
		var root BaseItemDto
		e.getJSON(path, e.adminTok, &root)
		if root.Type != "AggregateFolder" || root.Id != store.DeterministicID("virtual:root") || !root.IsFolder {
			t.Fatalf("GET %s = %+v", path, root)
		}
	}
}

func TestStaticSupportEndpoints(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)

	var plugins []any
	e.getJSON("/Plugins", e.adminTok, &plugins)
	if len(plugins) != 0 {
		t.Fatalf("plugins = %+v, want none", plugins)
	}

	var tasks []map[string]any
	e.getJSON("/ScheduledTasks", e.adminTok, &tasks)
	if len(tasks) != 1 || tasks[0]["Key"] != "RefreshLibrary" || tasks[0]["State"] != "Idle" {
		t.Fatalf("tasks = %+v", tasks)
	}

	var storage map[string]any
	e.getJSON("/System/Info/Storage", e.adminTok, &storage)
	if storage["ProgramDataFolder"] != e.cfg.DataDir {
		t.Fatalf("ProgramDataFolder = %v, want %q", storage["ProgramDataFolder"], e.cfg.DataDir)
	}
	for _, key := range []string{"WebFolder", "ImageCacheFolder", "CacheFolder", "LogFolder", "InternalMetadataFolder", "TranscodingTempFolder"} {
		if storage[key] == nil || storage[key] == "" {
			t.Fatalf("storage[%q] missing", key)
		}
	}
}

func TestLocalizationCatalogs(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)

	var cultures []CultureDto
	e.getJSON("/Localization/Cultures", e.adminTok, &cultures)
	if len(cultures) < 20 {
		t.Fatalf("cultures = %d, want the compact catalog", len(cultures))
	}
	found := map[string]CultureDto{}
	for _, c := range cultures {
		found[c.TwoLetterISOLanguageName] = c
	}
	if got := found["en"]; got.ThreeLetterISOLanguageName != "eng" || got.DisplayName != "English" {
		t.Fatalf("English culture = %+v", got)
	}
	if got := found["ro"]; got.ThreeLetterISOLanguageName != "ron" || len(got.ThreeLetterISOLanguageNames) != 2 {
		t.Fatalf("Romanian culture = %+v", got)
	}

	var countries []CountryInfo
	e.getJSON("/Localization/Countries", e.adminTok, &countries)
	if len(countries) < 20 || countries[0].TwoLetterISORegionName == "" {
		t.Fatalf("countries = %d", len(countries))
	}

	var ratings []ParentalRating
	e.getJSON("/Localization/ParentalRatings", e.adminTok, &ratings)
	levels := map[string]int{}
	for _, r := range ratings {
		levels[r.Name] = r.Value
	}
	if levels["TV-MA"] != 9 || levels["PG"] != 5 || levels["NC-17"] != 10 {
		t.Fatalf("parental ratings = %+v", ratings)
	}

	var options []LocalizationOption
	e.getJSON("/Localization/Options", e.adminTok, &options)
	if len(options) != 1 || options[0].Value != "en-US" {
		t.Fatalf("options = %+v", options)
	}
}

// --- 6d. PlaybackInfo request overrides ---

func TestPlaybackInfoOverrides(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	path := "/Items/" + e.movieID + "/PlaybackInfo"

	var resp PlaybackInfoResponse
	e.getJSON(path, e.adminTok, &resp)
	if len(resp.MediaSources) != 2 {
		t.Fatalf("sources = %d, want 2 versions", len(resp.MediaSources))
	}

	// Explicit MediaSourceId moves that version to the front.
	rec := e.do(http.MethodPost, path, e.adminTok, []byte(`{"MediaSourceId":"`+e.versionID+`"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body.String())
	}
	var chosen PlaybackInfoResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &chosen); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(chosen.MediaSources) != 2 || chosen.MediaSources[0].Id != e.versionID {
		t.Fatalf("first source = %+v, want the requested version", chosen.MediaSources[0].Id)
	}

	// Explicit stream indexes override the defaults; -1 disables subtitles.
	rec = e.do(http.MethodPost, path, e.adminTok, []byte(`{"AudioStreamIndex":2,"SubtitleStreamIndex":-1,"MediaSourceId":"`+e.movieID+`"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	var overridden PlaybackInfoResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &overridden)
	src := overridden.MediaSources[0]
	if src.DefaultAudioStreamIndex == nil || *src.DefaultAudioStreamIndex != 2 {
		t.Fatalf("DefaultAudioStreamIndex = %v, want 2", src.DefaultAudioStreamIndex)
	}
	if src.DefaultSubtitleStreamIndex != nil {
		t.Fatalf("DefaultSubtitleStreamIndex = %v, want nil for -1", src.DefaultSubtitleStreamIndex)
	}

	// Query parameters work too (GET clients).
	var viaQuery PlaybackInfoResponse
	e.getJSON(path+"?mediaSourceId="+e.versionID+"&audioStreamIndex=1&subtitleStreamIndex=0", e.adminTok, &viaQuery)
	if viaQuery.MediaSources[0].Id != e.versionID {
		t.Fatalf("query mediaSourceId ignored: %+v", viaQuery.MediaSources[0].Id)
	}
	if viaQuery.MediaSources[0].DefaultAudioStreamIndex == nil || *viaQuery.MediaSources[0].DefaultAudioStreamIndex != 1 {
		t.Fatalf("query audioStreamIndex ignored: %v", viaQuery.MediaSources[0].DefaultAudioStreamIndex)
	}
	if viaQuery.MediaSources[0].DefaultSubtitleStreamIndex == nil || *viaQuery.MediaSources[0].DefaultSubtitleStreamIndex != 0 {
		t.Fatalf("query subtitleStreamIndex ignored: %v", viaQuery.MediaSources[0].DefaultSubtitleStreamIndex)
	}
}

// --- 7. Auth rate limiting ---

func TestAuthRateLimiterHTTP(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	attempt := func(ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/Users/AuthenticateByName", bytes.NewReader([]byte(`{"Username":"ghost","Pw":"nope"}`)))
		req.RemoteAddr = ip + ":5555"
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		return rec
	}

	for i := 0; i < authRateLimitMax; i++ {
		if rec := attempt("10.9.9.9"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	rec := attempt("10.9.9.9")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt %d = %d, want 429", authRateLimitMax+1, rec.Code)
	}
	retry := rec.Header().Get("Retry-After")
	if retry == "" {
		t.Fatal("missing Retry-After header")
	}
	seconds, err := strconv.Atoi(retry)
	if err != nil || seconds <= 0 || seconds > int(authRateLimitWindow.Seconds()) {
		t.Fatalf("Retry-After = %q", retry)
	}

	// A different client is unaffected.
	if rec := attempt("10.9.9.10"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("other IP = %d, want 401", rec.Code)
	}

	// A successful login clears that client's window.
	okReq := httptest.NewRequest(http.MethodPost, "/Users/AuthenticateByName", bytes.NewReader([]byte(`{"Username":"viewer","Pw":"secret456"}`)))
	okReq.RemoteAddr = "10.9.9.11:5555"
	for i := 0; i < 3; i++ {
		bad := httptest.NewRequest(http.MethodPost, "/Users/AuthenticateByName", bytes.NewReader([]byte(`{"Username":"viewer","Pw":"wrong"}`)))
		bad.RemoteAddr = "10.9.9.11:5555"
		badRec := httptest.NewRecorder()
		e.h.ServeHTTP(badRec, bad)
	}
	okRec := httptest.NewRecorder()
	e.h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("login after failures = %d body=%s", okRec.Code, okRec.Body.String())
	}
	if _, found := e.h.auth.entries["10.9.9.11"]; found {
		t.Fatal("successful login did not reset the client's failure counter")
	}
}

func TestAuthRateLimiterBounded(t *testing.T) {
	t.Parallel()
	limiter := newAuthRateLimiter()
	limiter.maxKeys = 4
	now := time.Now()

	for i := 0; i < 20; i++ {
		if ok, _ := limiter.allow(fmt.Sprintf("10.1.0.%d", i), now); !ok {
			t.Fatalf("first attempt for host %d was refused", i)
		}
	}
	if got := limiter.size(); got > 4 {
		t.Fatalf("limiter map = %d entries, want <= maxKeys", got)
	}

	// Sliding window behaviour.
	window := newAuthRateLimiter()
	for i := 0; i < authRateLimitMax; i++ {
		if ok, _ := window.allow("192.0.2.7", now); !ok {
			t.Fatalf("attempt %d refused inside the window", i+1)
		}
	}
	ok, retryAfter := window.allow("192.0.2.7", now)
	if ok {
		t.Fatal("attempt past the limit was accepted")
	}
	if retryAfter <= 0 {
		t.Fatalf("retryAfter = %v", retryAfter)
	}
	if ok, _ := window.allow("192.0.2.7", now.Add(authRateLimitWindow+time.Second)); !ok {
		t.Fatal("attempt after the window expired was refused")
	}

	window.reset("192.0.2.7")
	if got := window.size(); got != 0 {
		t.Fatalf("size after reset = %d", got)
	}
}

func TestRequestClientIP(t *testing.T) {
	t.Parallel()
	// requestClientIP is the proxy-side extractor: it reads the headers Nginx
	// writes. Handler.clientIP gates it on the direct peer being a trusted proxy.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:1234"
	if got := requestClientIP(req); got != "203.0.113.5" {
		t.Fatalf("remote addr = %q", got)
	}
	req.Header.Set("X-Forwarded-For", "198.51.100.9, 10.0.0.1")
	if got := requestClientIP(req); got != "198.51.100.9" {
		t.Fatalf("xff = %q", got)
	}
	req.Header.Set("X-Real-IP", "198.51.100.10")
	if got := requestClientIP(req); got != "198.51.100.10" {
		t.Fatalf("real ip = %q", got)
	}

	// The same spoofed headers must not reach the handler through an untrusted peer.
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := NewHandler(config.DefaultConfig(), st, nil, nil, nil, "srv")
	if got := h.clientIP(req); got != "203.0.113.5" {
		t.Fatalf("clientIP from untrusted peer = %q, want the direct peer", got)
	}
}
