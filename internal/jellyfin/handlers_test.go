package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

func TestFullFladderAndSeerrSession(t *testing.T) {
	t.Parallel()
	videoBytes := []byte("0123456789MATROSKA_MOCK_VIDEO_STREAM_DATA")
	subBytes := []byte("WEBVTT\n\n00:00:01.000 --> 00:00:04.000\nHello Tektifin\n")
	thumbBytes := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, make([]byte, 128)...)
	var putSubPath string

	davSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			putSubPath = r.URL.Path
			w.WriteHeader(http.StatusCreated)
		case r.URL.Path == "/Media/Shows/The Mentalist/Season 01/S01E01.mkv":
			if r.Header.Get("Range") == "bytes=0-15" {
				w.Header().Set("Content-Range", "bytes 0-15/41")
				w.Header().Set("Accept-Ranges", "bytes")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(videoBytes[:16])
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(videoBytes)
		case r.URL.Path == "/Media/Shows/The Mentalist/Season 01/S01E01.eng.vtt":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(subBytes)
		case r.URL.Path == "/ep1-thumb.jpg":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(thumbBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer davSrv.Close()

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	serverID, _ := st.GetOrCreateServerID()

	cfg := config.DefaultConfig()
	cfg.StreamBaseURL = "http://192.0.2.10:8080"
	cfg.LANStreamBaseURL = "http://192.168.1.1:8080"
	cfg.Secrets.StreamSecret = "0123456789abcdef0123456789abcdef"

	dav, err := storage.NewClient(davSrv.URL+"/Media", "u", "p", cfg.StreamBaseURL, cfg.Secrets.StreamSecret, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	fetcher := metadata.NewFetcher(t.TempDir(), nil)
	h := NewHandler(cfg, st, dav, fetcher, nil, serverID)

	adminUser, _ := st.CreateUser("admin", "secret123", true, "auto")
	_, _ = st.CreateUser("viewer", "secret456", false, "auto")

	libID := store.DeterministicID("library:Shows")
	movLibID := store.DeterministicID("library:Movies")
	_ = st.SyncLibraries([]store.Library{
		{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{ID: movLibID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	})
	serID := store.DeterministicID("series:Shows/The Mentalist")
	seaID := store.DeterministicID("season:Shows/The Mentalist:S1")
	epID := store.DeterministicID("episode:Shows/The Mentalist/Season 01/S01E01.mkv")
	movID := store.DeterministicID("movie:Movies/Dune/Dune 4K.mkv")
	v2ID := store.DeterministicID("version:Movies/Dune/Dune 1080p.mkv")

	_ = st.UpsertItem(&store.Item{
		ID: serID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "The Mentalist",
		ProviderIDs: map[string]string{"Imdb": "tt1196946", "Tvdb": "82459"},
		Genres:      []string{"Crime", "Drama"},
		Studios:     []string{"CBS"},
		People:      []store.Person{{Name: "Simon Baker", Role: "Patrick Jane", Type: "Actor"}},
	})
	_ = st.UpsertItem(&store.Item{ID: seaID, LibraryID: libID, ParentID: serID, SeriesID: serID, Kind: "Season", Name: "Season 1", SeasonNum: 1})
	_ = st.UpsertItem(&store.Item{
		ID: epID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID,
		Kind: "Episode", Name: "Pilot", RelPath: "Shows/The Mentalist/Season 01/S01E01.mkv",
		SizeBytes: int64(len(videoBytes)), SeasonNum: 1, EpisodeNum: 1, Container: "mkv",
		RuntimeTicks: 2400 * 10_000_000,
		ThumbURL:     davSrv.URL + "/ep1-thumb.jpg",
		Chapters:     []store.Chapter{{StartTicks: 0, Name: "Cold Open"}, {StartTicks: 60 * 10_000_000, Name: "OP"}},
		Segments:     []store.MediaSegment{{Type: "Intro", StartTicks: 60 * 10_000_000, EndTicks: 150 * 10_000_000, Source: "mkv"}},
	})
	_ = st.ReplaceMediaStreams(epID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 1920, Height: 1080, IsDefault: true},
		{StreamIndex: 1, StreamType: "Audio", Codec: "aac", Language: "eng", Channels: 2, IsDefault: true},
		{StreamIndex: 2, StreamType: "Audio", Codec: "opus", Language: "jpn", Channels: 2, IsDefault: false},
		{StreamIndex: 3, StreamType: "Subtitle", Codec: "vtt", Language: "eng", IsExternal: true, ExternalRelPath: "Shows/The Mentalist/Season 01/S01E01.eng.vtt"},
		{StreamIndex: 4, StreamType: "Subtitle", Codec: "subrip", Language: "ron", IsExternal: false},
	})
	// Multi-version movie
	_ = st.UpsertItem(&store.Item{
		ID: movID, LibraryID: movLibID, ParentID: movLibID, Kind: "Movie", Name: "Dune",
		RelPath: "Movies/Dune/Dune 4K.mkv", SizeBytes: 2000, Container: "mkv", Genres: []string{"Sci-Fi"},
		Versions: []store.MediaVersion{{ID: v2ID, Name: "Dune 1080p", RelPath: "Movies/Dune/Dune 1080p.mkv", SizeBytes: 1000, Container: "mkv"}},
	})

	// 1. Public Info & QuickConnect Enabled
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/System/Info/Public", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Version":"10.10.7"`) {
		t.Fatalf("PublicInfo failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/QuickConnect/Enabled", nil))
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "true" {
		t.Fatalf("expected QuickConnect enabled=true, got %d %s", rec.Code, rec.Body.String())
	}

	// 2. AuthenticateByName (Fladder login)
	loginBody := bytes.NewBufferString(`{"Username":"admin","Pw":"secret123"}`)
	req := httptest.NewRequest(http.MethodPost, "/Users/AuthenticateByName", loginBody)
	req.Header.Set("Authorization", `MediaBrowser Client="Fladder", Device="Pixel", DeviceId="px1", Version="0.7.0"`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	var auth AuthenticationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &auth)
	token := auth.AccessToken

	// 3. Full Quick Connect 4-step TV login flow!
	rec = httptest.NewRecorder()
	qcReq := httptest.NewRequest(http.MethodPost, "/QuickConnect/Initiate", nil)
	qcReq.Header.Set("Authorization", `MediaBrowser Client="FladderTV", Device="Shield", DeviceId="tv1", Version="0.7.0"`)
	h.ServeHTTP(rec, qcReq)
	var qcInit struct {
		Secret string `json:"Secret"`
		Code   string `json:"Code"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &qcInit)
	if len(qcInit.Code) != 6 || qcInit.Secret == "" {
		t.Fatalf("bad QC initiate: %+v", qcInit)
	}
	authQC := httptest.NewRequest(http.MethodPost, "/QuickConnect/Authorize?code="+qcInit.Code, nil)
	authQC.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, authQC)
	if rec.Code != 200 {
		t.Fatalf("QC authorize failed: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/Users/AuthenticateWithQuickConnect", bytes.NewBufferString(`{"Secret":"`+qcInit.Secret+`"}`)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"AccessToken"`) {
		t.Fatalf("QC exchange failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. MediaSegments returns MKV Intro segment!
	req = httptest.NewRequest(http.MethodGet, "/MediaSegments/"+epID, nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Type":"Intro"`) {
		t.Fatalf("MediaSegments missing Intro: %d %s", rec.Code, rec.Body.String())
	}

	// 5. Lazy Episode Thumbnail fetched on demand & cached!
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/Items/"+epID+"/Images/Primary", nil))
	if rec.Code != 200 || rec.Body.Len() != len(thumbBytes) {
		t.Fatalf("lazy episode thumb failed: %d len=%d", rec.Code, rec.Body.Len())
	}

	// 6. Per-user language preferences & Track Memory!
	cfgReq := httptest.NewRequest(http.MethodPost, "/Users/"+adminUser.ID+"/Configuration", bytes.NewBufferString(`{"AudioLanguagePreference":"jpn","SubtitleLanguagePreference":"ron","SubtitleMode":"Default"}`))
	cfgReq.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, cfgReq)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("user config update failed: %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/Items/"+epID+"/PlaybackInfo", bytes.NewBufferString(`{}`))
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var pbi PlaybackInfoResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &pbi)
	if pbi.MediaSources[0].DefaultAudioStreamIndex == nil || *pbi.MediaSources[0].DefaultAudioStreamIndex != 2 {
		t.Fatalf("expected jpn audio index 2, got %+v", pbi.MediaSources[0].DefaultAudioStreamIndex)
	}
	if pbi.MediaSources[0].DefaultSubtitleStreamIndex == nil || *pbi.MediaSources[0].DefaultSubtitleStreamIndex != 4 {
		t.Fatalf("expected ron sub index 4, got %+v", pbi.MediaSources[0].DefaultSubtitleStreamIndex)
	}

	// 7. Multi-Version Movie + LAN Zero-WireGuard 302 Redirect!
	req = httptest.NewRequest(http.MethodPost, "/Items/"+movID+"/PlaybackInfo", bytes.NewBufferString(`{}`))
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var mpbi PlaybackInfoResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &mpbi)
	if len(mpbi.MediaSources) != 2 {
		t.Fatalf("expected 2 movie versions, got %d", len(mpbi.MediaSources))
	}
	lanReq := httptest.NewRequest(http.MethodGet, "/Videos/"+movID+"/stream?Static=true&mediaSourceId="+v2ID+"&lan=1&ApiKey="+token, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, lanReq)
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "http://192.168.1.1:8080/stream/") || !strings.Contains(rec.Header().Get("Location"), "1080p") {
		t.Fatalf("expected LAN 302 to 1080p version, got %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 8. Native Playlists CRUD
	plReq := httptest.NewRequest(http.MethodPost, "/Playlists?Name=Favorites&Ids="+epID, nil)
	plReq.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, plReq)
	var plOut struct {
		Id string `json:"Id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &plOut)
	if rec.Code != 200 || plOut.Id == "" {
		t.Fatalf("create playlist failed: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/Playlists/"+plOut.Id+"/Items", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"Pilot"`) {
		t.Fatalf("playlist items failed: %d %s", rec.Code, rec.Body.String())
	}

	// 9. People & Studios browsing
	req = httptest.NewRequest(http.MethodGet, "/Persons", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Simon Baker") {
		t.Fatalf("Persons failed: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?person=Simon+Baker&includeItemTypes=Series", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "The Mentalist") {
		t.Fatalf("Person filter failed: %d %s", rec.Code, rec.Body.String())
	}

	// 10. Active Streams + Watch History + Browser Range Proxy + Sidecar Subtitles
	req = httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Progress", bytes.NewBufferString(`{"ItemId":"`+epID+`","PositionTicks":6000000000}`))
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if len(h.ActiveSessions().List()) != 1 {
		t.Fatalf("expected 1 active session")
	}
	req = httptest.NewRequest(http.MethodPost, "/Sessions/Playing/Stopped", bytes.NewBufferString(`{"ItemId":"`+epID+`","PositionTicks":6000000000}`))
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	hist, _ := st.ListWatchHistory(10)
	if len(hist) != 1 || hist[0].WatchedSeconds != 600 {
		t.Fatalf("watch history not recorded: %+v", hist)
	}

	// Browser CORS Range Proxy fallback
	proxyReq := httptest.NewRequest(http.MethodGet, "/Videos/"+epID+"/stream?Static=true&ApiKey="+token, nil)
	proxyReq.Header.Set("Origin", "http://192.0.2.10:8096")
	proxyReq.Header.Set("Range", "bytes=0-15")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, proxyReq)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "0123456789MATROS" {
		t.Fatalf("expected 206 Range Proxy, got %d body=%q", rec.Code, rec.Body.String())
	}

	// Sidecar Subtitle delivery
	req = httptest.NewRequest(http.MethodGet, "/Videos/"+epID+"/"+epID+"/Subtitles/3/0/Stream.vtt?ApiKey="+token, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Hello Tektifin") {
		t.Fatalf("subtitle delivery failed: %d %s", rec.Code, rec.Body.String())
	}

	// 11. v1.2 Parity: Collections (BoxSet), Full Filters, HideFromResume, Avatars, Self-Service Password, Devices, Metadata Edit, Ancestors, Upcoming, Offline Download!
	colReq := httptest.NewRequest(http.MethodPost, "/Collections?Name=Top+Shows&Ids="+serID, nil)
	colReq.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, colReq)
	var colOut struct {
		Id string `json:"Id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &colOut)
	if rec.Code != 200 || colOut.Id == "" {
		t.Fatalf("create collection failed: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?parentId="+colOut.Id, nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "The Mentalist") {
		t.Fatalf("collection items failed: %d %s", rec.Code, rec.Body.String())
	}

	// HideFromResume
	req = httptest.NewRequest(http.MethodPost, "/Users/"+adminUser.ID+"/Items/"+epID+"/HideFromResume?hide=true", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("HideFromResume failed: %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items/Resume", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
		t.Fatalf("expected 0 resume after HideFromResume: %s", rec.Body.String())
	}

	// Filter bar: NameStartsWith + IsHD + HasSubtitles + Ancestors + Metadata Edit
	// Official 10.10.7 semantics: Series (a folder, not a Video) matches NEITHER
	// isHD nor hasSubtitles polarity — width/subtitles come from the item's OWN
	// streams only, never descendants. The probe confirms Series true/false are
	// all empty. Positive video coverage is on the Episode, which owns a
	// 1920-width video stream and two subtitle streams.
	req = httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?includeItemTypes=Series&nameStartsWith=m&isHD=true&hasSubtitles=true", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
		t.Fatalf("Series isHD+hasSubtitles must be empty (folders match neither polarity): %d %s", rec.Code, rec.Body.String())
	}
	// Series isHD=false and hasSubtitles=false are also empty (folders match neither).
	req = httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?includeItemTypes=Series&isHD=false", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
		t.Fatalf("Series isHD=false must be empty: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?includeItemTypes=Series&hasSubtitles=false", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
		t.Fatalf("Series hasSubtitles=false must be empty: %d %s", rec.Code, rec.Body.String())
	}
	// Positive video coverage: the Episode owns a 1920-width video stream (>=1200
	// so isHD=true matches, isHD=false does not) and two subtitle streams
	// (hasSubtitles=true matches, hasSubtitles=false does not).
	req = httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?includeItemTypes=Episode&isHD=true&hasSubtitles=true", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Pilot") {
		t.Fatalf("Episode isHD=true+hasSubtitles=true must return Pilot: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?includeItemTypes=Episode&isHD=false", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
		t.Fatalf("Episode isHD=false must be empty (1920 > 1199): %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Items?includeItemTypes=Episode&hasSubtitles=false", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
		t.Fatalf("Episode hasSubtitles=false must be empty (has subtitle streams): %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/Items/"+epID+"/Ancestors", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Season 1") || !strings.Contains(rec.Body.String(), "The Mentalist") {
		t.Fatalf("Ancestors failed: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/Items/"+serID, bytes.NewBufferString(`{"Tags":["detective"],"OfficialRating":"TV-14"}`))
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("edit metadata failed: %d", rec.Code)
	}

	// User Avatar upload + fetch
	avReq := httptest.NewRequest(http.MethodPost, "/Users/"+adminUser.ID+"/Images/Primary", bytes.NewReader(thumbBytes))
	avReq.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, avReq)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("avatar upload failed: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/Users/"+adminUser.ID+"/Images/Primary", nil))
	if rec.Code != 200 || rec.Body.Len() != len(thumbBytes) {
		t.Fatalf("avatar get failed: %d len=%d", rec.Code, rec.Body.Len())
	}

	// Devices list + Upcoming + Offline Download attachment header
	req = httptest.NewRequest(http.MethodGet, "/Devices", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Fladder") {
		t.Fatalf("Devices list failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = st.ReplaceUpcomingForSeries(serID, "The Mentalist", []store.UpcomingEpisode{{SeasonNum: 8, EpisodeNum: 1, Name: "Future Ep", AirDate: "2099-01-01"}})
	req = httptest.NewRequest(http.MethodGet, "/Shows/Upcoming", nil)
	req.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Future Ep") {
		t.Fatalf("Upcoming failed: %d %s", rec.Code, rec.Body.String())
	}
	dlReq := httptest.NewRequest(http.MethodGet, "/Items/"+epID+"/Download?attachment=1&ApiKey="+token, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, dlReq)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), "S01E01.mkv") {
		t.Fatalf("Download attachment failed: %d cd=%q", rec.Code, rec.Header().Get("Content-Disposition"))
	}

	// v1.3 DirectUrl endpoint for zero-hairpin Web UI & external players
	duReq := httptest.NewRequest(http.MethodGet, "/Videos/"+epID+"/DirectUrl", nil)
	duReq.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, duReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"direct_url"`) || !strings.Contains(rec.Body.String(), `"proxy_url"`) || !strings.Contains(rec.Body.String(), "S01E01.mkv") {
		t.Fatalf("DirectUrl failed: %d %s", rec.Code, rec.Body.String())
	}

	// Self-service password change
	pwReq := httptest.NewRequest(http.MethodPost, "/Users/"+adminUser.ID+"/Password", bytes.NewBufferString(`{"CurrentPw":"secret123","NewPw":"newsecret456"}`))
	pwReq.Header.Set("X-Emby-Token", token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, pwReq)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("self-service password failed: %d %s", rec.Code, rec.Body.String())
	}

	_ = putSubPath
}
