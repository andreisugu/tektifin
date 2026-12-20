package jellyfin

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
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

// This is the Batch 3 end-to-end gate: a real LocalFS tree is probed by the real
// scanner and served back through the real Jellyfin handler, so the
// probe -> SQLite -> DTO path for multi-version episodes, MP4 chapters, local
// trailers/extras, theme songs and trickplay is proven with no mocks between the
// layers. The metadata fetcher points at a local 404 server, so the scan makes
// zero external network calls.

// batch3E2EEnv is one scanned library tree plus the handler serving it.
type batch3E2EEnv struct {
	h       *Handler
	st      *store.Store
	tok     string
	userID  string
	series  *store.Item
	episode *store.Item
	movie   *store.Item
	themeB  []byte
	tileJPG []byte
}

func newBatch3E2EEnv(t *testing.T) *batch3E2EEnv {
	t.Helper()
	root := t.TempDir()
	env := &batch3E2EEnv{
		themeB:  []byte("ID3TEKTIFIN_THEME_MP3_BYTES"),
		tileJPG: tinyJPEG(t, 16, 16, 0x60),
	}
	poster := tinyJPEG(t, 8, 8, 0x20)

	// 2160p HDR10 primary with a 90s Intro chapter, padded so it stays the largest
	// file in the episode group and therefore the primary MediaSource.
	episodeMP4 := e2eMP4(t, 1440,
		e2eVideoTrak(t, "hvc1", 3840, 2160, 10, e2eColr(9, 16)),
		[]e2eChapter{{startTicks: 0, name: "Intro"}, {startTicks: 90 * 10_000_000, name: "Episode"}},
		8192)
	files := map[string][]byte{
		"Shows/Show S/Season 01/Show S S01E01 2160p.mp4":             episodeMP4,
		"Shows/Show S/Season 01/Show S S01E01 1080p.mkv":             []byte("MATROSKA_1080P_MOCK"),
		"Shows/Show S/Trailers/PV.mkv":                               []byte("MATROSKA_SERIES_TRAILER"),
		"Shows/Show S/theme.mp3":                                     env.themeB,
		"Shows/Show S/poster.jpg":                                    poster,
		"Movies/Film (2024)/Film (2024).mkv":                         []byte("MATROSKA_MOCK_VIDEO"),
		"Movies/Film (2024)/Trailers/Teaser.mp4":                     e2eMP4(t, 60, e2eVideoTrak(t, "hvc1", 1920, 1080, 10), nil, 0),
		"Movies/Film (2024)/Featurettes/Making Of.mp4":               e2eMP4(t, 300, e2eVideoTrak(t, "avc1", 1280, 720, 8), nil, 0),
		"Movies/Film (2024)/theme.mp3":                               env.themeB,
		"Movies/Film (2024)/poster.jpg":                              poster,
		"Movies/Film (2024)/Film (2024).trickplay/320 - 10x10/0.jpg": env.tileJPG,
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
	env.st = st

	showLib := store.DeterministicID("library:Shows")
	movieLib := store.DeterministicID("library:Movies")
	if err := st.SyncLibraries([]store.Library{
		{ID: showLib, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		{ID: movieLib, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	// Every upstream metadata API is redirected at a local 404 server: the scan runs
	// for real but never leaves the process.
	upstream := httptest.NewServer(http.HandlerFunc(http.NotFound))
	t.Cleanup(upstream.Close)
	fetcher := metadata.NewFetcher(t.TempDir(), nil)
	fetcher.SetLocalTestServer(upstream.URL)

	scanner := metadata.NewScanner(st, local, fetcher)
	if err := scanner.ScanSync(context.Background(), false); err != nil {
		t.Fatalf("scan: %v", err)
	}

	serverID, _ := st.GetOrCreateServerID()
	env.h = NewHandler(config.DefaultConfig(), st, local, fetcher, scanner, serverID)

	admin, err := st.CreateUser("admin", "secret123", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sess, err := st.CreateSession(admin.ID, "E2E", "E2EDevice", "dev-e2e", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	env.tok = sess.Token
	env.userID = admin.ID

	env.series = e2eItemOfKind(t, st, showLib, "Series")
	env.episode = e2eItemOfKind(t, st, showLib, "Episode")
	env.movie = e2eItemOfKind(t, st, movieLib, "Movie")
	return env
}

// e2eItemOfKind returns the single scanned item of a kind, failing when the tree
// produced anything other than exactly one.
func e2eItemOfKind(t *testing.T, st *store.Store, libID, kind string) *store.Item {
	t.Helper()
	byID, err := st.ListItemsByLibrary(libID)
	if err != nil {
		t.Fatalf("list library %s: %v", libID, err)
	}
	var found []*store.Item
	for _, it := range byID {
		if it.Kind == kind {
			found = append(found, it)
		}
	}
	if len(found) != 1 {
		t.Fatalf("expected exactly 1 %s in %s, got %d", kind, libID, len(found))
	}
	return found[0]
}

// e2eGet performs an authenticated GET and requires a 200.
func (e *batch3E2EEnv) e2eGet(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-Emby-Token", e.tok)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200 (body=%s)", path, rec.Code, rec.Body.String())
	}
	return rec
}

func (e *batch3E2EEnv) e2eGetJSON(t *testing.T, path string, out any) {
	t.Helper()
	rec := e.e2eGet(t, path)
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("decode GET %s (%s): %v", path, rec.Body.String(), err)
	}
}

// e2eVideoStream picks the video stream out of a hydrated MediaStreams list.
func e2eVideoStream(t *testing.T, streams []MediaStreamDto) MediaStreamDto {
	t.Helper()
	for _, s := range streams {
		if s.Type == "Video" {
			return s
		}
	}
	t.Fatalf("no video stream in %+v", streams)
	return MediaStreamDto{}
}

func TestBatch3EndToEndScanThroughAPI(t *testing.T) {
	t.Parallel()
	e := newBatch3E2EEnv(t)

	t.Run("multi-version episode keeps HDR10 primary", func(t *testing.T) {
		var eps QueryResult
		e.e2eGetJSON(t, "/Shows/"+e.series.ID+"/Episodes", &eps)
		if eps.TotalRecordCount != 1 || len(eps.Items) != 1 {
			t.Fatalf("expected 1 episode on /Shows/{id}/Episodes, got %d (total=%d)", len(eps.Items), eps.TotalRecordCount)
		}
		got := eps.Items[0]
		if got.Id != e.episode.ID {
			t.Fatalf("episode id = %q, want %q", got.Id, e.episode.ID)
		}
		if len(got.MediaSources) != 2 {
			t.Fatalf("expected 2 MediaSources for the multi-version episode, got %d", len(got.MediaSources))
		}
		primary := got.MediaSources[0]
		if primary.Container != "mp4" {
			t.Fatalf("primary source container = %q, want mp4 (largest file wins)", primary.Container)
		}
		video := e2eVideoStream(t, primary.MediaStreams)
		if video.VideoRangeType != "HDR10" || video.VideoRange != "HDR" {
			t.Fatalf("primary VideoRangeType = %q / %q, want HDR10/HDR", video.VideoRangeType, video.VideoRange)
		}
		if video.BitDepth == nil || *video.BitDepth != 10 {
			t.Fatalf("primary BitDepth = %v, want 10", video.BitDepth)
		}
		if video.Width == nil || *video.Width != 3840 {
			t.Fatalf("primary Width = %v, want 3840", video.Width)
		}
		if got.MediaSources[1].Container != "mkv" {
			t.Fatalf("alternate source container = %q, want mkv", got.MediaSources[1].Container)
		}
		if !strings.HasSuffix(got.MediaSources[1].Path, "S01E01 1080p.mkv") {
			t.Fatalf("alternate source path = %q, want the 1080p file", got.MediaSources[1].Path)
		}
	})

	t.Run("media segments come from MP4 chpl chapters", func(t *testing.T) {
		var segs struct {
			Items            []MediaSegmentDto `json:"Items"`
			TotalRecordCount int               `json:"TotalRecordCount"`
		}
		e.e2eGetJSON(t, "/MediaSegments/"+e.episode.ID, &segs)
		if len(segs.Items) != 1 {
			t.Fatalf("expected 1 media segment, got %d (%+v)", len(segs.Items), segs.Items)
		}
		seg := segs.Items[0]
		if seg.Type != "Intro" {
			t.Fatalf("segment type = %q, want Intro", seg.Type)
		}
		if seg.StartTicks != 0 || seg.EndTicks != 90*10_000_000 {
			t.Fatalf("segment ticks = %d..%d, want 0..%d", seg.StartTicks, seg.EndTicks, 90*10_000_000)
		}
		if seg.ItemId != e.episode.ID {
			t.Fatalf("segment ItemId = %q, want %q", seg.ItemId, e.episode.ID)
		}
	})

	t.Run("local trailers hydrate MediaStreams", func(t *testing.T) {
		var trailers []BaseItemDto
		e.e2eGetJSON(t, "/Items/"+e.movie.ID+"/LocalTrailers", &trailers)
		if len(trailers) != 1 {
			t.Fatalf("expected 1 local trailer, got %d", len(trailers))
		}
		if len(trailers[0].MediaStreams) == 0 {
			t.Fatal("trailer MediaStreams not hydrated: probed streams never reached the DTO")
		}
		video := e2eVideoStream(t, trailers[0].MediaStreams)
		if video.Codec != "hevc" || video.Width == nil || *video.Width != 1920 {
			t.Fatalf("trailer video stream = %+v, want hevc 1920-wide", video)
		}
	})

	t.Run("special features hydrate MediaStreams", func(t *testing.T) {
		var extras []BaseItemDto
		e.e2eGetJSON(t, "/Items/"+e.movie.ID+"/SpecialFeatures", &extras)
		if len(extras) != 1 {
			t.Fatalf("expected 1 special feature, got %d", len(extras))
		}
		if len(extras[0].MediaStreams) == 0 {
			t.Fatal("extra MediaStreams not hydrated: probed streams never reached the DTO")
		}
		video := e2eVideoStream(t, extras[0].MediaStreams)
		if video.Codec != "h264" {
			t.Fatalf("extra video codec = %q, want h264", video.Codec)
		}
	})

	t.Run("theme song streams as audio/mpeg", func(t *testing.T) {
		var theme struct {
			ThemeSongsResult QueryResult `json:"ThemeSongsResult"`
		}
		e.e2eGetJSON(t, "/Items/"+e.movie.ID+"/ThemeMedia", &theme)
		songs := theme.ThemeSongsResult.Items
		if len(songs) != 1 {
			t.Fatalf("expected 1 theme song, got %d", len(songs))
		}
		song := songs[0]
		if song.Name != "Theme Song" || song.Container != "mp3" {
			t.Fatalf("theme song = %q (%q), want Theme Song (mp3)", song.Name, song.Container)
		}
		if len(song.MediaSources) != 1 || !strings.HasPrefix(song.MediaSources[0].DirectStreamUrl, "/Audio/"+song.Id+"/stream") {
			t.Fatalf("theme DirectStreamUrl = %+v, want the /Audio route", song.MediaSources)
		}

		rec := e.e2eGet(t, "/Audio/"+song.Id+"/stream")
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "audio/mpeg") {
			t.Fatalf("Content-Type = %q, want audio/mpeg", ct)
		}
		if !bytes.Equal(rec.Body.Bytes(), e.themeB) {
			t.Fatalf("theme bytes = %q, want %q", rec.Body.String(), string(e.themeB))
		}
	})

	t.Run("trickplay advertised and served byte-exact", func(t *testing.T) {
		var detail BaseItemDto
		e.e2eGetJSON(t, "/Users/"+e.userID+"/Items/"+e.movie.ID, &detail)
		byWidth, ok := detail.Trickplay[e.movie.ID]
		if !ok {
			t.Fatalf("Trickplay[%s] missing from the item detail: %+v", e.movie.ID, detail.Trickplay)
		}
		info, ok := byWidth["320"]
		if !ok {
			t.Fatalf("trickplay width 320 not advertised: %+v", byWidth)
		}
		if info.Width != 320 || info.TileWidth != 10 || info.TileHeight != 10 {
			t.Fatalf("trickplay info = %+v, want width 320 in a 10x10 grid", info)
		}

		rec := e.e2eGet(t, "/Videos/"+e.movie.ID+"/Trickplay/320/0.jpg")
		if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
			t.Fatalf("tile Content-Type = %q, want image/jpeg", ct)
		}
		if !bytes.Equal(rec.Body.Bytes(), e.tileJPG) {
			t.Fatalf("tile bytes = %d bytes, want the exact %d stored bytes", rec.Body.Len(), len(e.tileJPG))
		}
	})
}

// --- synthetic media fixtures ---

// e2eChapter is one Nero chpl entry, in 100ns ticks (Jellyfin's unit).
type e2eChapter struct {
	startTicks int64
	name       string
}

// tinyJPEG returns a small, genuinely decodable JPEG so local poster caching and
// byte-exact trickplay serving both run against real image data.
func tinyJPEG(t *testing.T, w, h int, seed uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			img.Set(x, y, color.RGBA{R: seed, G: uint8(x * 8), B: uint8(y * 8), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func e2eBox(boxType string, children ...[]byte) []byte {
	payload := bytes.Join(children, nil)
	out := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(8+len(payload)))
	copy(out[4:8], boxType)
	return append(out, payload...)
}

func e2eMvhd(timescale, duration uint32) []byte {
	p := make([]byte, 100)
	binary.BigEndian.PutUint32(p[12:16], timescale)
	binary.BigEndian.PutUint32(p[16:20], duration)
	return e2eBox("mvhd", p)
}

func e2eMdhd(timescale uint32) []byte {
	p := make([]byte, 24)
	binary.BigEndian.PutUint32(p[12:16], timescale)
	return e2eBox("mdhd", p)
}

func e2eStts(sampleCount, sampleDelta uint32) []byte {
	p := make([]byte, 16)
	binary.BigEndian.PutUint32(p[4:8], 1) // entry_count
	binary.BigEndian.PutUint32(p[8:12], sampleCount)
	binary.BigEndian.PutUint32(p[12:16], sampleDelta)
	return e2eBox("stts", p)
}

// e2eColr writes an nclx colour box; (9,16) is BT.2020 primaries with an SMPTE
// ST 2084 (PQ) transfer, i.e. HDR10.
func e2eColr(primaries, transfer uint16) []byte {
	p := make([]byte, 11)
	copy(p[0:4], "nclx")
	binary.BigEndian.PutUint16(p[4:6], primaries)
	binary.BigEndian.PutUint16(p[6:8], transfer)
	return e2eBox("colr", p)
}

// e2eVideoConfig writes the codec configuration record the probe reads bit depth from.
func e2eVideoConfig(fourcc string, bitDepth int) []byte {
	switch fourcc {
	case "hvc1", "hev1":
		p := make([]byte, 23)
		p[0] = 1
		p[1] = 0x02 // profile_idc 2 (Main10)
		p[17] = byte((bitDepth - 8) & 0x07)
		return e2eBox("hvcC", p)
	default:
		p := make([]byte, 10)
		p[0] = 1
		p[1] = 100 // High profile
		return e2eBox("avcC", p)
	}
}

// e2eStsd builds stsd with a single VisualSampleEntry carrying the codec config.
func e2eStsd(fourcc string, width, height int, children ...[]byte) []byte {
	entry := make([]byte, 86)
	for _, c := range children {
		entry = append(entry, c...)
	}
	binary.BigEndian.PutUint32(entry[0:4], uint32(len(entry)))
	copy(entry[4:8], fourcc)
	binary.BigEndian.PutUint16(entry[32:34], uint16(width))
	binary.BigEndian.PutUint16(entry[34:36], uint16(height))
	p := make([]byte, 8)
	binary.BigEndian.PutUint32(p[4:8], 1) // entry_count
	return e2eBox("stsd", p, entry)
}

func e2eVideoTrak(t *testing.T, fourcc string, width, height, bitDepth int, extra ...[]byte) []byte {
	t.Helper()
	tkhd := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhd[76:80], uint32(width)<<16)
	binary.BigEndian.PutUint32(tkhd[80:84], uint32(height)<<16)
	hdlr := make([]byte, 24)
	copy(hdlr[8:12], "vide")
	var sampleEntry []byte
	for _, c := range extra {
		sampleEntry = append(sampleEntry, c...)
	}
	sampleEntry = append(sampleEntry, e2eVideoConfig(fourcc, bitDepth)...)
	stbl := e2eBox("stbl", e2eStsd(fourcc, width, height, sampleEntry), e2eStts(1, 1001))
	mdia := e2eBox("mdia", e2eMdhd(24000), e2eBox("hdlr", hdlr), e2eBox("minf", stbl))
	return e2eBox("trak", e2eBox("tkhd", tkhd), mdia)
}

// e2eChpl writes a version 0 Nero chapter list. Ticks are already 100ns units.
func e2eChpl(chapters []e2eChapter) []byte {
	var b bytes.Buffer
	b.Write([]byte{0, 0, 0, 0}) // FullBox version 0 + flags
	b.WriteByte(byte(len(chapters)))
	for _, c := range chapters {
		var ts [8]byte
		binary.BigEndian.PutUint64(ts[:], uint64(c.startTicks))
		b.Write(ts[:])
		b.WriteByte(byte(len(c.name)))
		b.WriteString(c.name)
	}
	return e2eBox("chpl", b.Bytes())
}

// e2eMP4 assembles a faststart MP4 (ftyp, then moov) small enough to sit inside the
// probe's 256 KiB head read, optionally padded with a free box so the file keeps a
// realistic size and version ordering.
func e2eMP4(t *testing.T, runtimeSec int, trak []byte, chapters []e2eChapter, padTo int) []byte {
	t.Helper()
	moov := [][]byte{e2eMvhd(1000, uint32(runtimeSec)), trak}
	if len(chapters) > 0 {
		moov = append(moov, e2eBox("udta", e2eChpl(chapters)))
	}
	out := e2eBox("ftyp", []byte("isom\x00\x00\x02\x00isom"))
	out = append(out, e2eBox("moov", moov...)...)
	if pad := padTo - len(out); pad > 8 {
		out = append(out, e2eBox("free", make([]byte, pad-8))...)
	}
	return out
}
