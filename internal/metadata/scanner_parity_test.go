package metadata

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// parityBackend wraps LocalFS so tests can assert exactly how many sidecar/artwork
// reads the scanner performs (P2-7 frugality).
type parityBackend struct {
	*storage.LocalFS
	mu    sync.Mutex
	reads []string
}

func (b *parityBackend) ReadSmallFile(ctx context.Context, relPath string, maxBytes int64) ([]byte, error) {
	b.mu.Lock()
	b.reads = append(b.reads, relPath)
	b.mu.Unlock()
	return b.LocalFS.ReadSmallFile(ctx, relPath, maxBytes)
}

func (b *parityBackend) reset() {
	b.mu.Lock()
	b.reads = nil
	b.mu.Unlock()
}

func (b *parityBackend) snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.reads...)
}

func newParityBackend(t *testing.T, root string) *parityBackend {
	t.Helper()
	lfs, err := storage.NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	return &parityBackend{LocalFS: lfs}
}

func newParityStore(t *testing.T, libs ...store.Library) (*store.Store, map[string]store.Library) {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if len(libs) > 0 {
		if err := st.SyncLibraries(libs); err != nil {
			t.Fatalf("sync libraries: %v", err)
		}
	}
	got, err := st.ListLibraries()
	if err != nil {
		t.Fatalf("list libraries: %v", err)
	}
	byName := make(map[string]store.Library, len(got))
	for _, l := range got {
		byName[l.Name] = l
	}
	return st, byName
}

func newParityFetcher(t *testing.T, handler http.HandlerFunc) *Fetcher {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	f := NewFetcher(t.TempDir(), nil)
	f.tvmazeBase = srv.URL
	f.imdbSugBase = srv.URL + "/suggestion"
	f.anilistURL = srv.URL + "/graphql"
	f.anilistDelay = time.Millisecond
	return f
}

func offlineHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}
}

func writeTree(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(p, data, 0o640); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// testPNG returns a small, valid PNG so BlurHash encoding produces a non-empty hash.
func testPNG(t *testing.T, seed uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := 0; x < 8; x++ {
		for y := 0; y < 8; y++ {
			img.Set(x, y, color.RGBA{R: seed, G: uint8(x * 24), B: uint8(y * 24), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func scanOnce(t *testing.T, sc *Scanner, forceMetadata bool) {
	t.Helper()
	if err := sc.ScanSyncOpts(context.Background(), forceMetadata, false); err != nil {
		t.Fatalf("scan (forceMetadata=%v): %v", forceMetadata, err)
	}
}

func listItems(t *testing.T, st *store.Store, libID string) []*store.Item {
	t.Helper()
	byID, err := st.ListItemsByLibrary(libID)
	if err != nil {
		t.Fatalf("list items: %v", err)
	}
	out := make([]*store.Item, 0, len(byID))
	for _, it := range byID {
		out = append(out, it)
	}
	return out
}

func requireItem(t *testing.T, st *store.Store, libID, kind string, match func(*store.Item) bool) *store.Item {
	t.Helper()
	for _, it := range listItems(t, st, libID) {
		if it.Kind == kind && match(it) {
			return it
		}
	}
	t.Fatalf("no %s item matched", kind)
	return nil
}

func mustContain(t *testing.T, haystack []string, want string) {
	t.Helper()
	for _, h := range haystack {
		if h == want {
			return
		}
	}
	t.Fatalf("%q not found in %v", want, haystack)
}

// P2-7: a second periodic scan must not re-download any local artwork or .nfo sidecar.
func TestScannerLocalArtworkFrugality(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "Shows/Breaking Bad/Season 01/Breaking Bad S01E01.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Shows/Breaking Bad/poster.jpg", testPNG(t, 10))
	writeTree(t, root, "Shows/Breaking Bad/backdrop.jpg", testPNG(t, 60))
	writeTree(t, root, "Shows/Breaking Bad/logo.png", testPNG(t, 120))
	writeTree(t, root, "Shows/Breaking Bad/tvshow.nfo", []byte(`<tvshow>
		<title>Breaking Bad Local</title>
		<plot>Local plot override.</plot>
		<mpaa>TV-MA</mpaa>
		<genre>Drama</genre>
		<tag>Prestige TV</tag>
	</tvshow>`))

	writeTree(t, root, "Movies/Harry Potter (2001)/Harry Potter (2001).mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Movies/Harry Potter (2001)/poster.jpg", testPNG(t, 20))
	writeTree(t, root, "Movies/Harry Potter (2001)/backdrop.jpg", testPNG(t, 70))
	writeTree(t, root, "Movies/Harry Potter (2001)/logo.png", testPNG(t, 130))

	st, libs := newParityStore(t,
		store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
		store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	)
	be := newParityBackend(t, root)
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	be.reset()
	scanOnce(t, sc, false)
	firstReads := be.snapshot()
	if len(firstReads) == 0 {
		t.Fatal("first scan performed no local asset reads")
	}

	ser := requireItem(t, st, libs["Shows"].ID, "Series", func(*store.Item) bool { return true })
	if ser.Name != "Breaking Bad Local" {
		t.Fatalf("tvshow.nfo title not applied, got %q", ser.Name)
	}
	if ser.OfficialRating != "TV-MA" {
		t.Fatalf("tvshow.nfo mpaa not applied, got %q", ser.OfficialRating)
	}
	mustContain(t, ser.Tags, "Prestige TV")
	if ser.PrimaryImageTag == "" || ser.PrimaryBlurHash == "" {
		t.Fatalf("series poster not cached: tag=%q bh=%q", ser.PrimaryImageTag, ser.PrimaryBlurHash)
	}
	if ser.BackdropImageTag == "" || ser.BackdropBlurHash == "" {
		t.Fatalf("series backdrop not cached: tag=%q bh=%q", ser.BackdropImageTag, ser.BackdropBlurHash)
	}
	if ser.LogoImageTag == "" {
		t.Fatal("series logo not cached")
	}
	// testPNG encodes 8x8 artwork: the dimensions captured at cache time (from
	// the same DecodeConfig the BlurHash reads) must persist on the item row.
	if ser.PrimaryImageWidth != 8 || ser.PrimaryImageHeight != 8 {
		t.Fatalf("series poster dimensions = %dx%d, want 8x8", ser.PrimaryImageWidth, ser.PrimaryImageHeight)
	}
	if ser.BackdropImageWidth != 8 || ser.BackdropImageHeight != 8 {
		t.Fatalf("series backdrop dimensions = %dx%d, want 8x8", ser.BackdropImageWidth, ser.BackdropImageHeight)
	}

	movie := requireItem(t, st, libs["Movies"].ID, "Movie", func(*store.Item) bool { return true })
	if movie.PrimaryImageTag == "" || movie.PrimaryBlurHash == "" {
		t.Fatalf("movie poster not cached: tag=%q bh=%q", movie.PrimaryImageTag, movie.PrimaryBlurHash)
	}
	if movie.BackdropImageTag == "" || movie.LogoImageTag == "" {
		t.Fatalf("movie art not cached: backdrop=%q logo=%q", movie.BackdropImageTag, movie.LogoImageTag)
	}
	if movie.PrimaryImageWidth != 8 || movie.PrimaryImageHeight != 8 {
		t.Fatalf("movie poster dimensions = %dx%d, want 8x8", movie.PrimaryImageWidth, movie.PrimaryImageHeight)
	}
	if movie.BackdropImageWidth != 8 || movie.BackdropImageHeight != 8 {
		t.Fatalf("movie backdrop dimensions = %dx%d, want 8x8", movie.BackdropImageWidth, movie.BackdropImageHeight)
	}

	be.reset()
	scanOnce(t, sc, false)
	if reads := be.snapshot(); len(reads) != 0 {
		t.Fatalf("second scan re-read %d local assets: %v", len(reads), reads)
	}

	be.reset()
	scanOnce(t, sc, true)
	if reads := be.snapshot(); len(reads) == 0 {
		t.Fatal("forceMetadata scan did not refresh local artwork")
	}
}

// P3-3: a newly discovered episode must bump the Series updated_at (Latest / DateLastContentAdded).
func TestScannerSeriesUpdatedAtBumpsOnNewEpisode(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "Shows/Show A/Season 01/Show A S01E01.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Shows/Show A/poster.jpg", testPNG(t, 30))

	st, libs := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	be := newParityBackend(t, root)
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	scanOnce(t, sc, false)
	serID := requireItem(t, st, libs["Shows"].ID, "Series", func(*store.Item) bool { return true }).ID
	before, err := st.GetItem(serID, "", false)
	if err != nil {
		t.Fatalf("get series: %v", err)
	}
	if before.PrimaryImageTag == "" {
		t.Fatal("expected local show poster to be cached on first scan")
	}

	// No new episodes: the series row must be left completely untouched.
	be.reset()
	scanOnce(t, sc, false)
	unchanged, err := st.GetItem(serID, "", false)
	if err != nil {
		t.Fatalf("get series: %v", err)
	}
	if unchanged.UpdatedAt != before.UpdatedAt {
		t.Fatalf("series updated_at changed without new episodes: %d -> %d", before.UpdatedAt, unchanged.UpdatedAt)
	}
	if reads := be.snapshot(); len(reads) != 0 {
		t.Fatalf("rescan re-read artwork: %v", reads)
	}

	// A newly aired episode appears -> series must bubble to the front.
	writeTree(t, root, "Shows/Show A/Season 01/Show A S01E02.mkv", bytes.Repeat([]byte("V"), 64))
	time.Sleep(1100 * time.Millisecond) // updated_at has one-second resolution
	scanOnce(t, sc, false)
	after, err := st.GetItem(serID, "", false)
	if err != nil {
		t.Fatalf("get series: %v", err)
	}
	if after.UpdatedAt <= before.UpdatedAt {
		t.Fatalf("series updated_at not bumped for new episode: before=%d after=%d", before.UpdatedAt, after.UpdatedAt)
	}
	ep2 := requireItem(t, st, libs["Shows"].ID, "Episode", func(it *store.Item) bool { return it.EpisodeNum == 2 })
	if ep2.SeriesID != serID {
		t.Fatalf("episode 2 not linked to the series: %q", ep2.SeriesID)
	}
}

// P3-3: episode metadata application must page past the old 500-episode cap.
func TestScannerAppliesEpisodeMetadataBeyond500(t *testing.T) {
	root := t.TempDir()
	const total = 505
	for i := 1; i <= total; i++ {
		name := "Anime S01E" + padEpisode(i) + ".mkv"
		writeTree(t, root, "Shows/Anime/Season 01/"+name, bytes.Repeat([]byte("V"), 64))
	}

	st, libs := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	be := newParityBackend(t, root)
	fetcher := newParityFetcher(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/singlesearch/shows") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"name":"Anime","premiered":"2020-01-01","status":"Running",
			"genres":["Animation"],"rating":{"average":8.5},"externals":{},
			"_embedded":{"episodes":[
				{"name":"The Finale","season":1,"number":505,"airdate":"2024-01-01","runtime":24,"summary":"<p>Last one.</p>"}
			],"cast":[],"seasons":[]}}`))
	})
	sc := NewScanner(st, be, fetcher)

	scanOnce(t, sc, true)

	ep505 := requireItem(t, st, libs["Shows"].ID, "Episode", func(it *store.Item) bool { return it.EpisodeNum == total })
	if ep505.Name != "The Finale" {
		t.Fatalf("episode %d metadata not applied (pagination bug): name=%q", total, ep505.Name)
	}
	if ep505.Overview != "Last one." {
		t.Fatalf("episode %d overview not applied: %q", total, ep505.Overview)
	}
	if ep505.PremiereDate != "2024-01-01" {
		t.Fatalf("episode %d airdate not applied: %q", total, ep505.PremiereDate)
	}
}

func padEpisode(n int) string {
	s := "000" + itoa(n)
	return s[len(s)-3:]
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// P3-4: richer movie .nfo parity (mpaa, tags, director, actors).
func TestScannerMovieNFOParity(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "Movies/Inception (2010)/Inception (2010).mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Movies/Inception (2010)/poster.jpg", testPNG(t, 200))
	writeTree(t, root, "Movies/Inception (2010)/Inception (2010).nfo", []byte(`<?xml version="1.0" encoding="UTF-8"?>
<movie>
	<title>Inception</title>
	<originaltitle>Inception</originaltitle>
	<year>2010</year>
	<plot>Dreams within dreams.</plot>
	<mpaa>PG-13</mpaa>
	<tag>Sci-Fi Classic</tag>
	<genre>Science Fiction</genre>
	<studio>Warner Bros.</studio>
	<director>Christopher Nolan</director>
	<actor><name>Matthew McConaughey</name><role>Cooper</role></actor>
	<actor><name>Leonardo DiCaprio</name><role>Cobb</role></actor>
	<imdbid>tt1375666</imdbid>
</movie>`))

	st, libs := newParityStore(t, store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"})
	be := newParityBackend(t, root)
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	scanOnce(t, sc, false)

	movie := requireItem(t, st, libs["Movies"].ID, "Movie", func(*store.Item) bool { return true })
	if movie.OfficialRating != "PG-13" {
		t.Fatalf("mpaa not applied: %q", movie.OfficialRating)
	}
	mustContain(t, movie.Tags, "Sci-Fi Classic")
	if len(movie.Studios) == 0 || movie.Studios[0] != "Warner Bros." {
		t.Fatalf("studio not applied: %v", movie.Studios)
	}
	if movie.ProviderIDs["Imdb"] != "tt1375666" {
		t.Fatalf("imdb id not applied: %v", movie.ProviderIDs)
	}
	var haveDirector, haveActor bool
	for _, p := range movie.People {
		if p.Type == "Director" && p.Name == "Christopher Nolan" {
			haveDirector = true
		}
		if p.Type == "Actor" && p.Name == "Matthew McConaughey" && p.Role == "Cooper" {
			haveActor = true
		}
	}
	if !haveDirector || !haveActor {
		t.Fatalf(".nfo people not applied: %+v", movie.People)
	}

	if movie.PrimaryImageTag == "" || movie.PrimaryBlurHash == "" {
		t.Fatalf("movie poster not cached: tag=%q bh=%q", movie.PrimaryImageTag, movie.PrimaryBlurHash)
	}

	// Nothing may be re-read on the next incremental scan.
	be.reset()
	scanOnce(t, sc, false)
	if reads := be.snapshot(); len(reads) != 0 {
		t.Fatalf("rescan re-read movie sidecars: %v", reads)
	}
}

// P3-4: local season posters plus per-episode .nfo/-thumb sidecars, with zero redundant reads.
func TestScannerLocalSeasonPostersAndEpisodeSidecars(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "Shows/Dark/season01-poster.jpg", testPNG(t, 40))
	writeTree(t, root, "Shows/Dark/season-specials-poster.jpg", testPNG(t, 90))
	writeTree(t, root, "Shows/Dark/Season 01/Dark S01E01.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Shows/Dark/Season 01/Dark S01E01.nfo", []byte(`<episodedetails>
		<title>Secrets</title>
		<plot>Two disappearances.</plot>
		<aired>2017-12-01</aired>
		<rating>8.6</rating>
	</episodedetails>`))
	writeTree(t, root, "Shows/Dark/Season 01/Dark S01E01-thumb.jpg", testPNG(t, 150))
	writeTree(t, root, "Shows/Dark/Specials/Dark S00E01.mkv", bytes.Repeat([]byte("V"), 64))

	st, libs := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	be := newParityBackend(t, root)
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	be.reset()
	scanOnce(t, sc, false)
	if reads := be.snapshot(); len(reads) < 3 {
		t.Fatalf("expected season poster + episode nfo + thumb reads, got %v", reads)
	}

	season1 := requireItem(t, st, libs["Shows"].ID, "Season", func(it *store.Item) bool { return it.SeasonNum == 1 })
	if season1.PrimaryImageTag == "" || season1.PrimaryBlurHash == "" {
		t.Fatalf("season 1 local poster not cached: tag=%q bh=%q", season1.PrimaryImageTag, season1.PrimaryBlurHash)
	}
	season0 := requireItem(t, st, libs["Shows"].ID, "Season", func(it *store.Item) bool { return it.SeasonNum == 0 })
	if season0.Name != "Specials" {
		t.Fatalf("unexpected specials season name %q", season0.Name)
	}
	if season0.PrimaryImageTag == "" {
		t.Fatal("season-specials-poster.jpg not applied to the Specials season")
	}

	ep := requireItem(t, st, libs["Shows"].ID, "Episode", func(it *store.Item) bool { return it.SeasonNum == 1 && it.EpisodeNum == 1 })
	if ep.Name != "Secrets" {
		t.Fatalf("episode nfo title not applied: %q", ep.Name)
	}
	if ep.Overview != "Two disappearances." {
		t.Fatalf("episode nfo plot not applied: %q", ep.Overview)
	}
	if ep.PremiereDate != "2017-12-01" {
		t.Fatalf("episode nfo aired date not applied: %q", ep.PremiereDate)
	}
	if ep.PrimaryImageTag == "" || ep.PrimaryBlurHash == "" {
		t.Fatalf("episode -thumb.jpg not cached: tag=%q bh=%q", ep.PrimaryImageTag, ep.PrimaryBlurHash)
	}
	if !ep.MetadataFetched {
		t.Fatal("local episode .nfo must mark metadata as fetched")
	}

	be.reset()
	scanOnce(t, sc, false)
	if reads := be.snapshot(); len(reads) != 0 {
		t.Fatalf("rescan re-read season/episode sidecars: %v", reads)
	}
}

// ParseEpisodeNFO rejects non-XML and empty input while parsing Kodi/Jellyfin episodic sidecars.
func TestParseEpisodeNFO(t *testing.T) {
	if ParseEpisodeNFO(nil) != nil {
		t.Fatal("expected nil for empty input")
	}
	if ParseEpisodeNFO([]byte("plain text release notes")) != nil {
		t.Fatal("expected nil for non-XML input")
	}
	nfo := ParseEpisodeNFO([]byte(`<episodedetails><title>Pilot</title><plot>Start.</plot><aired>2019-01-02</aired><season>2</season><episode>5</episode><rating>7.5</rating></episodedetails>`))
	if nfo == nil || nfo.Title != "Pilot" || nfo.Overview != "Start." || nfo.PremiereDate != "2019-01-02" {
		t.Fatalf("unexpected episode nfo: %+v", nfo)
	}
	if nfo.SeasonNum != 2 || nfo.EpisodeNum != 5 || nfo.Rating != 7.5 {
		t.Fatalf("episode numbering/rating not parsed: %+v", nfo)
	}
}
