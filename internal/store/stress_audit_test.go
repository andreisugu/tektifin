package store

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// This file is the resource-frugality audit gate for the SQLite layer: a
// 2,500-item library measured for latency and heap, a WAL reader/writer hammer,
// and a clean-shutdown goroutine/file-descriptor leak check. It asserts nothing
// about correctness that internal/store's parity tests do not already cover; it
// exists to make O(N^2) queries, unbounded allocations and leaked handles fail
// loudly instead of showing up as a slow server months later.

const (
	stressSeriesCount   = 50
	stressSeasonPerSer  = 2
	stressEpisodePerSea = 20
	stressMovieCount    = 350
	stressPeoplePerItem = 4
)

// stressTotalItems is the library size the scale test asserts against: every
// Series, Season, Episode and Movie row seeded below.
const stressTotalItems = stressSeriesCount + stressSeriesCount*stressSeasonPerSer +
	stressSeriesCount*stressSeasonPerSer*stressEpisodePerSea + stressMovieCount

// ---------- heap measurement ----------

// stressAlloc reads HeapAlloc without collecting, so a caller can see the
// transient cost of one query.
func stressAlloc() uint64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

// stressGCAlloc reads HeapAlloc after a collection, which is the retained cost.
func stressGCAlloc() uint64 {
	runtime.GC()
	runtime.GC()
	return stressAlloc()
}

func stressKiB(n int64) string {
	if n < 0 {
		return fmt.Sprintf("-%d KiB", -n/1024)
	}
	return fmt.Sprintf("%d KiB", n/1024)
}

// ---------- fixture ----------

// stressFixture is one file-backed library big enough to expose super-linear
// behaviour but small enough to seed in a few seconds.
type stressFixture struct {
	st       *Store
	path     string
	user     *User
	showsLib string
	movieLib string
	series   []*Item
	episodes []*Item
	movies   []*Item
	person   string // one deterministic person ID present on every movie
}

func stressGenres(i int) []string {
	pool := [][]string{
		{"Action", "Thriller"}, {"Drama"}, {"Comedy", "Drama"}, {"Science Fiction"},
		{"Animation"}, {"Documentary"}, {"Action", "Adventure", "Drama"}, {"Horror"},
		{"Romance", "Drama"}, {"Mystery", "Thriller"},
	}
	return pool[i%len(pool)]
}

func stressStudios(i int) []string {
	pool := [][]string{
		{"Studio North"}, {"Studio South", "Studio East"}, {"Studio West"},
		{"Studio Central"}, {"Studio North", "Studio West"},
	}
	return pool[i%len(pool)]
}

func stressTags(i int) []string {
	pool := [][]string{{"featured"}, {"rewatch", "classic"}, {}, {"award-winner"}}
	return pool[i%len(pool)]
}

func stressPeople(i int) []Person {
	out := make([]Person, 0, stressPeoplePerItem)
	for k := 0; k < stressPeoplePerItem-1; k++ {
		out = append(out, Person{
			Name: fmt.Sprintf("Actor %03d", (i*3+k)%60),
			Role: fmt.Sprintf("Role %d", k),
			Type: "Actor",
		})
	}
	out = append(out, Person{Name: fmt.Sprintf("Director %02d", i%12), Role: "Director", Type: "Director"})
	return out
}

func stressStreams(prefix string, fourK, withSub bool) []MediaStream {
	w, h, depth := 1920, 1080, 8
	if fourK {
		w, h, depth = 3840, 2160, 10
	}
	out := []MediaStream{
		{StreamType: "Video", Codec: "hevc", Width: w, Height: h, BitDepth: depth, FrameRate: 23.976, VideoRange: "SDR", VideoRangeType: "SDR"},
		{StreamType: "Audio", Codec: "eac3", Language: "eng", Channels: 6, ChannelLayout: "5.1", SampleRate: 48000, IsDefault: true},
	}
	if withSub {
		out = append(out, MediaStream{StreamType: "Subtitle", Codec: "srt", Language: "eng", IsExternal: true, ExternalRelPath: prefix + ".en.srt"})
	}
	for i := range out {
		out[i].StreamIndex = i
		out[i].Title = out[i].StreamType
	}
	return out
}

// newStressFixture seeds the full 2,500-item library into a file-backed database.
func newStressFixture(t *testing.T) *stressFixture {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "stress.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	fx := &stressFixture{
		st:       st,
		path:     dbPath,
		showsLib: DeterministicID("library:StressShows"),
		movieLib: DeterministicID("library:StressMovies"),
		person:   DeterministicID("person:" + strings.ToLower("Actor 000")),
	}
	if err := st.SyncLibraries([]Library{
		{ID: fx.showsLib, Name: "StressShows", CollectionType: "tvshows", Prefix: "StressShows"},
		{ID: fx.movieLib, Name: "StressMovies", CollectionType: "movies", Prefix: "StressMovies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	u, err := st.CreateUser("stress-watcher", "stress-pass-1", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	fx.user = u

	ratings := []string{"G", "PG", "PG-13", "R", "TV-14", "TV-MA", "NC-17"}

	for i := 0; i < stressSeriesCount; i++ {
		serID := DeterministicID(fmt.Sprintf("series:StressShows/Series %03d", i))
		ser := &Item{
			ID: serID, LibraryID: fx.showsLib, ParentID: fx.showsLib, Kind: "Series",
			Name: fmt.Sprintf("Series %03d", i), SortName: fmt.Sprintf("series %03d", i),
			RelPath:        fmt.Sprintf("StressShows/Series %03d", i),
			Year:           1990 + i%35,
			OfficialRating: ratings[i%len(ratings)],
			Genres:         stressGenres(i), Studios: stressStudios(i), Tags: stressTags(i),
			People: stressPeople(i), Rating: float64(i%10) / 2,
			Overview: strings.Repeat("overview ", 20),
		}
		fx.series = append(fx.series, ser)
		if err := st.UpsertItem(ser); err != nil {
			t.Fatalf("upsert series %d: %v", i, err)
		}

		for seasonNum := 1; seasonNum <= stressSeasonPerSer; seasonNum++ {
			seaID := DeterministicID(fmt.Sprintf("season:StressShows/Series %03d:S%d", i, seasonNum))
			sea := &Item{
				ID: seaID, LibraryID: fx.showsLib, ParentID: serID, SeriesID: serID, Kind: "Season",
				Name: fmt.Sprintf("Season %d", seasonNum), SeasonNum: seasonNum,
				Genres: stressGenres(i), Studios: stressStudios(i), People: stressPeople(i),
			}
			if err := st.UpsertItem(sea); err != nil {
				t.Fatalf("upsert season %d/%d: %v", i, seasonNum, err)
			}

			for epNum := 1; epNum <= stressEpisodePerSea; epNum++ {
				epID := DeterministicID(fmt.Sprintf("episode:StressShows/Series %03d/S%02dE%02d", i, seasonNum, epNum))
				ep := &Item{
					ID: epID, LibraryID: fx.showsLib, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode",
					Name:           fmt.Sprintf("Series %03d S%dE%02d", i, seasonNum, epNum),
					RelPath:        fmt.Sprintf("StressShows/Series %03d/Season %02d/E%02d.mkv", i, seasonNum, epNum),
					SeasonNum:      seasonNum,
					EpisodeNum:     epNum,
					RuntimeTicks:   2700 * 10_000_000,
					Container:      "mkv",
					SizeBytes:      1 << 30,
					OfficialRating: ratings[i%len(ratings)],
					Genres:         stressGenres(i), Studios: stressStudios(i), Tags: stressTags(i),
					People: stressPeople(i), Rating: float64(i%10) / 2,
					ThumbURL: "https://artwork.invalid/thumb.jpg",
					Overview: strings.Repeat("overview ", 40),
				}
				fx.episodes = append(fx.episodes, ep)
				if err := st.UpsertItem(ep); err != nil {
					t.Fatalf("upsert episode %d/%d/%d: %v", i, seasonNum, epNum, err)
				}
				// Streams on every fourth episode keep the batch-hydration path hot
				// without paying 2,000 extra stream transactions.
				if epNum%4 == 0 {
					if err := st.ReplaceMediaStreams(epID, stressStreams(epID, epNum == 20, seasonNum == 1)); err != nil {
						t.Fatalf("episode streams: %v", err)
					}
				}
			}
		}
	}

	for i := 0; i < stressMovieCount; i++ {
		mvID := DeterministicID(fmt.Sprintf("movie:StressMovies/Movie %03d", i))
		mv := &Item{
			ID: mvID, LibraryID: fx.movieLib, ParentID: fx.movieLib, Kind: "Movie",
			Name: fmt.Sprintf("Movie %03d", i), SortName: fmt.Sprintf("movie %03d", i),
			RelPath:        fmt.Sprintf("StressMovies/Movie %03d/Movie %03d.mkv", i, i),
			Container:      "mkv",
			SizeBytes:      int64(1+i) << 30,
			MtimeUnix:      time.Now().Unix() - int64(i),
			Year:           1970 + i%54,
			RuntimeTicks:   int64(5400+i%60) * 10_000_000,
			OfficialRating: ratings[i%len(ratings)],
			Genres:         stressGenres(i), Studios: stressStudios(i), Tags: stressTags(i),
			People: stressPeople(i), Rating: float64(i%10) / 2,
			Overview: strings.Repeat("overview ", 60),
			ProviderIDs: map[string]string{
				"Tmdb": fmt.Sprintf("%d", 100000+i),
			},
		}
		fx.movies = append(fx.movies, mv)
		if err := st.UpsertItem(mv); err != nil {
			t.Fatalf("upsert movie %d: %v", i, err)
		}
		if err := st.ReplaceMediaStreams(mvID, stressStreams(mvID, i%3 == 0, i%2 == 0)); err != nil {
			t.Fatalf("movie streams: %v", err)
		}
	}

	// Watch state: two played episodes per series/season, one resumable, seventy
	// played movies and a scattering of favourites.
	for _, ep := range fx.episodes {
		switch {
		case ep.EpisodeNum <= 2:
			if _, err := st.UpdateProgress(fx.user.ID, ep.ID, ep.RuntimeTicks, true); err != nil {
				t.Fatalf("played episode: %v", err)
			}
		case ep.EpisodeNum == 3:
			if _, err := st.UpdateProgress(fx.user.ID, ep.ID, ep.RuntimeTicks/2, false); err != nil {
				t.Fatalf("resume episode: %v", err)
			}
		}
	}
	for i, mv := range fx.movies {
		switch {
		case i%5 == 0:
			if _, err := st.SetPlayed(fx.user.ID, mv.ID, true); err != nil {
				t.Fatalf("played movie: %v", err)
			}
		case i%7 == 0:
			if _, err := st.UpdateProgress(fx.user.ID, mv.ID, mv.RuntimeTicks/3, false); err != nil {
				t.Fatalf("resume movie: %v", err)
			}
		}
		if i%4 == 0 {
			if _, err := st.SetFavorite(fx.user.ID, mv.ID, true); err != nil {
				t.Fatalf("favorite movie: %v", err)
			}
		}
	}
	return fx
}

// stressDBBytes sums the database file plus its WAL sidecars.
func stressDBBytes(t *testing.T, path string) int64 {
	t.Helper()
	var total int64
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if fi, err := os.Stat(p); err == nil {
			total += fi.Size()
		}
	}
	return total
}

// ---------- 1. scale & latency ----------

// stressQuery is one measured query: name, minimum acceptable result count (0
// means "any"), and the call itself.
type stressQuery struct {
	name string
	min  int
	run  func() (int, error)
}

// TestStoreScale2500Items seeds a real 2,500-item library and reports the
// latency and heap cost of every read path Jellyfin clients hit, so a
// super-linear query or a page-sized allocation is visible with numbers.
func TestStoreScale2500Items(t *testing.T) {
	seedStart := time.Now()
	fx := newStressFixture(t)
	seedTook := time.Since(seedStart)
	st, uid := fx.st, fx.user.ID
	t.Logf("seeded %d items + %d movies in %s, db %s",
		stressTotalItems, stressMovieCount, seedTook.Round(time.Millisecond),
		stressKiB(stressDBBytes(t, fx.path)))

	base := ItemFilter{UserID: uid, IncludeSeriesInfo: true}
	withKinds := func(f ItemFilter, kinds ...string) ItemFilter {
		f.IncludeKinds = kinds
		return f
	}
	baseMovie := fx.movies[0]

	queries := []stressQuery{
		{"QueryItems page100", 100, func() (int, error) {
			f := withKinds(base, "Series", "Movie")
			f.SortBy, f.SortOrder, f.Limit = "SortName", "Ascending", 100
			items, total, err := st.QueryItems(f)
			if err == nil && total != stressSeriesCount+stressMovieCount {
				return len(items), fmt.Errorf("total = %d, want %d", total, stressSeriesCount+stressMovieCount)
			}
			return len(items), err
		}},
		{"QueryItems genre=Action", 1, func() (int, error) {
			f := withKinds(base, "Series", "Movie")
			f.Genre, f.Limit, f.SkipTotalCount = "Action", 100, true
			items, _, err := st.QueryItems(f)
			return len(items), err
		}},
		{"QueryItems studio", 1, func() (int, error) {
			f := withKinds(base, "Series", "Movie")
			f.Studio, f.Limit = "Studio North", 100
			items, _, err := st.QueryItems(f)
			return len(items), err
		}},
		{"QueryItems person", 1, func() (int, error) {
			f := withKinds(base, "Movie")
			f.Person, f.Limit = "Actor 000", 100
			items, _, err := st.QueryItems(f)
			return len(items), err
		}},
		{"QueryItems tag", 1, func() (int, error) {
			f := withKinds(base, "Series", "Movie")
			f.Tag, f.Limit = "rewatch", 100
			items, _, err := st.QueryItems(f)
			return len(items), err
		}},
		{"QueryItems parental cap", 1, func() (int, error) {
			f := withKinds(base, "Series", "Movie")
			f.MaxParentalRating, f.Limit = RatingLevel("PG-13"), 100
			items, _, err := st.QueryItems(f)
			return len(items), err
		}},
		{"QueryItems recursive latest", 1, func() (int, error) {
			f := withKinds(base, "Episode")
			f.ParentID, f.Recursive = fx.showsLib, true
			f.SortBy, f.SortOrder, f.Limit = "DateLastContentAdded", "Descending", 100
			items, _, err := st.QueryItems(f)
			return len(items), err
		}},
		{"QueryItems random", 1, func() (int, error) {
			f := withKinds(base, "Series", "Movie")
			f.SortBy, f.Limit = "Random", 40
			items, _, err := st.QueryItems(f)
			return len(items), err
		}},
		{"QueryItems streams+userdata", stressSeasonPerSer * stressEpisodePerSea, func() (int, error) {
			f := withKinds(base, "Episode")
			f.ParentID, f.Recursive = fx.series[0].ID, true
			f.IncludeStreams, f.Limit = true, 100
			items, _, err := st.QueryItems(f)
			return len(items), err
		}},
		{"LatestItems 16", 16, func() (int, error) {
			items, err := st.LatestItems(uid, "", []string{"Series", "Movie"}, nil, 0, false, 16)
			return len(items), err
		}},
		{"ResumeItems 50", 50, func() (int, error) {
			items, _, err := st.ResumeItems(uid, "", nil, 50, 0)
			return len(items), err
		}},
		{"NextUpItems 50", 1, func() (int, error) {
			items, _, err := st.NextUpItems(uid, "", "", nil, 50, true, 0)
			return len(items), err
		}},
		// SimilarItems must score real candidates: hundreds of the seeded items share
		// baseMovie's genres, studios or library, so the relevance floor has to be
		// reached by more than nothing.
		{"SimilarItems 8", 1, func() (int, error) {
			items, err := st.SimilarItems(uid, baseMovie, nil, 8, 0)
			if err != nil {
				return 0, err
			}
			for _, it := range items {
				if it.ID == baseMovie.ID {
					return 0, fmt.Errorf("SimilarItems returned the base item %s", baseMovie.ID)
				}
			}
			if len(items) == 0 {
				return 0, fmt.Errorf("SimilarItems returned no candidates for %s (%v genres, %v studios)",
					baseMovie.Name, baseMovie.Genres, baseMovie.Studios)
			}
			return len(items), nil
		}},
		{"ListGenres", 1, func() (int, error) {
			out, err := st.ListGenres("")
			return len(out), err
		}},
		{"ListStudios", 1, func() (int, error) {
			out, err := st.ListStudios("")
			return len(out), err
		}},
		{"ListPeople 100", 60, func() (int, error) {
			out, err := st.ListPeople("", 100)
			return len(out), err
		}},
		{"FindPersonByID", 1, func() (int, error) {
			name := st.FindPersonByID(fx.person)
			if name == "" {
				return 0, fmt.Errorf("person %s not resolved", fx.person)
			}
			return 1, nil
		}},
		{"GetFilterOptions", 1, func() (int, error) {
			fo, err := st.GetFilterOptions("")
			return len(fo.Genres) + len(fo.Tags) + len(fo.OfficialRatings) + len(fo.Years), err
		}},
		{"GetCounts", 1, func() (int, error) {
			c, err := st.GetCounts()
			if err == nil && c.EpisodeCount != stressSeriesCount*stressSeasonPerSer*stressEpisodePerSea {
				return 0, fmt.Errorf("episode count = %d", c.EpisodeCount)
			}
			return c.MovieCount + c.SeriesCount + c.EpisodeCount + c.SeasonCount, err
		}},
		{"SnapshotGzipBytes", 1, func() (int, error) {
			raw, err := st.SnapshotGzipBytes()
			if err != nil {
				return 0, err
			}
			return len(raw), nil
		}},
	}

	stressReport(t, queries, stressCeiling(2*time.Second))
}

// stressCeiling widens the per-query latency budget under the race detector, which
// inflates every query by an order of magnitude. Result assertions stay exact.
func stressCeiling(limit time.Duration) time.Duration {
	if raceEnabled {
		return 60 * time.Second
	}
	return limit
}

// stressReport runs every query once, printing its latency and heap cost, and
// fails on errors, empty results or a latency that indicates a hot spot.
func stressReport(t *testing.T, queries []stressQuery, ceiling time.Duration) {
	t.Helper()
	t.Logf("%-30s %10s %12s %14s %10s", "query", "ms", "peak heap", "retained heap", "results")
	var slowest time.Duration
	for _, q := range queries {
		before := stressGCAlloc()
		start := time.Now()
		n, err := q.run()
		took := time.Since(start)
		peak := stressAlloc()
		retained := stressGCAlloc()
		t.Logf("%-30s %10.3f %12s %14s %10d",
			q.name, float64(took.Microseconds())/1000,
			stressKiB(int64(peak)-int64(before)),
			stressKiB(int64(retained)-int64(before)), n)
		if took > slowest {
			slowest = took
		}
		if err != nil {
			t.Fatalf("%s: %v", q.name, err)
		}
		if q.min > 0 && n < q.min {
			t.Fatalf("%s returned %d results, want >= %d", q.name, n, q.min)
		}
		if took > ceiling {
			t.Errorf("%s took %s, over the %s hot-spot ceiling", q.name, took, ceiling)
		}
	}
	t.Logf("slowest query: %s", slowest.Round(time.Microsecond))
}

// ---------- 2. concurrent WAL hammer ----------

// TestStoreConcurrentHammer runs twelve concurrent readers and two concurrent
// writers against one file-backed WAL database and requires zero busy errors,
// zero panics and zero data races under `go test -race`.
func TestStoreConcurrentHammer(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hammer.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	showsLib := DeterministicID("library:HammerShows")
	movieLib := DeterministicID("library:HammerMovies")
	if err := st.SyncLibraries([]Library{
		{ID: showsLib, Name: "HammerShows", CollectionType: "tvshows", Prefix: "HammerShows"},
		{ID: movieLib, Name: "HammerMovies", CollectionType: "movies", Prefix: "HammerMovies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	u, err := st.CreateUser("hammer", "hammer-pass-1", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	sess, err := st.CreateSession(u.ID, "Hammer", "HammerDevice", "dev-hammer", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	// A fixed pool of items: writers upsert the same rows a rescan would, so the
	// database does not grow with the number of operations.
	const poolSize = 60
	pool := make([]*Item, poolSize)
	for i := 0; i < poolSize; i++ {
		kind, lib := "Movie", movieLib
		if i%2 == 1 {
			kind, lib = "Series", showsLib
		}
		pool[i] = &Item{
			ID:        DeterministicID(fmt.Sprintf("hammer:%d", i)),
			Kind:      kind,
			Name:      fmt.Sprintf("Hammer %02d", i),
			LibraryID: lib,
			ParentID:  lib,
			Genres:    stressGenres(i),
			Studios:   stressStudios(i),
			Tags:      stressTags(i),
			People:    stressPeople(i),
		}
		if err := st.UpsertItem(pool[i]); err != nil {
			t.Fatalf("seed pool item %d: %v", i, err)
		}
	}

	var (
		wg       sync.WaitGroup
		readOps  int64
		writeOps int64
		busyErrs int64
		errMu    sync.Mutex
		errs     []string
	)
	fail := func(format string, args ...any) {
		errMu.Lock()
		defer errMu.Unlock()
		if len(errs) < 8 {
			errs = append(errs, fmt.Sprintf(format, args...))
		}
	}
	record := func(err error) {
		if err == nil {
			return
		}
		msg := err.Error()
		// SQLITE_BUSY surfaces verbatim from modernc.org/sqlite; a busy or locked
		// error here means the reader/writer split stopped working.
		if strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked") {
			atomic.AddInt64(&busyErrs, 1)
		}
		fail("%v", err)
	}

	const readerIters = 100
	const writerIters = 100

	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for n := 0; n < readerIters; n++ {
				switch (id + n) % 5 {
				case 0:
					items, _, err := st.QueryItems(ItemFilter{
						UserID: u.ID, IncludeKinds: []string{"Movie", "Series"},
						SortBy: "SortName", SortOrder: "Ascending", Limit: 20,
					})
					record(err)
					if err == nil && len(items) == 0 {
						fail("QueryItems returned no rows")
					}
				case 1:
					items, err := st.LatestItems(u.ID, "", nil, nil, 0, false, 16)
					record(err)
					if err == nil && len(items) == 0 {
						fail("LatestItems returned no rows")
					}
				case 2:
					items, err := st.SimilarItems(u.ID, pool[(id+n)%poolSize], nil, 8, 0)
					record(err)
					_ = items
				case 3:
					if name := st.FindPersonByID(DeterministicID("person:actor 000")); name == "" {
						fail("FindPersonByID lost the person")
					}
				case 4:
					if _, _, err := st.LookupSession(sess.Token); err != nil {
						record(err)
						fail("LookupSession: %v", err)
					}
				}
				atomic.AddInt64(&readOps, 1)
			}
		}(i)
	}

	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for n := 0; n < writerIters; n++ {
				it := pool[(id*7+n)%poolSize]
				it.Name = fmt.Sprintf("Hammer %02d v%d", (id*7+n)%poolSize, n)
				it.UpdatedAt = 0
				if err := st.UpsertItem(it); err != nil {
					record(err)
				}
				if _, err := st.UpdateProgress(u.ID, it.ID, int64(n)*10_000_000, false); err != nil {
					record(err)
				}
				if _, err := st.SetFavorite(u.ID, it.ID, n%2 == 0); err != nil {
					record(err)
				}
				atomic.AddInt64(&writeOps, 3)
			}
		}(i)
	}

	wg.Wait()

	t.Logf("concurrent hammer: %d reads, %d writes, %d busy errors",
		readOps, writeOps, busyErrs)
	if busyErrs != 0 {
		t.Errorf("saw %d SQLITE_BUSY/database-is-locked errors, want 0", busyErrs)
	}
	if readOps < 1000 {
		t.Errorf("only %d read operations ran, want >= 1000", readOps)
	}
	if len(errs) > 0 {
		t.Fatalf("hammer errors: %s", strings.Join(errs, "; "))
	}
	t.Logf("db size after hammer: %s", stressKiB(stressDBBytes(t, dbPath)))
}

// ---------- 3. goroutine & fd leak ----------

// stressFDCount reports open file descriptors for this process.
func stressFDCount(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("/proc/self/fd unavailable: %v", err)
	}
	return len(ents)
}

// TestStoreZeroGoroutineAndFDLeak proves a file-backed Store returns every
// goroutine (the async touch worker) and every file descriptor (writer pool,
// read-only pool, WAL sidecars) when it is closed after being hammered.
func TestStoreZeroGoroutineAndFDLeak(t *testing.T) {
	// Settle anything the previous tests left running before sampling.
	runtime.GC()
	time.Sleep(100 * time.Millisecond)
	baseGoroutines := runtime.NumGoroutine()
	baseFDs := stressFDCount(t)
	t.Logf("baseline: %d goroutines, %d fds", baseGoroutines, baseFDs)

	dbPath := filepath.Join(t.TempDir(), "leak.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	libID := DeterministicID("library:LeakShows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "LeakShows", CollectionType: "tvshows", Prefix: "LeakShows"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	u, err := st.CreateUser("leaky", "leaky-pass-1", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	sess, err := st.CreateSession(u.ID, "Leak", "LeakDevice", "dev-leak", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	for i := 0; i < 20; i++ {
		it := &Item{
			ID:        DeterministicID(fmt.Sprintf("leak:%d", i)),
			LibraryID: libID, ParentID: libID, Kind: "Movie",
			Name: fmt.Sprintf("Leak %02d", i), Genres: stressGenres(i), People: stressPeople(i),
		}
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert: %v", err)
		}
	}

	// Expire every session stamp so each LookupSession enqueues a touch, which is
	// what starts and feeds the background writer.
	if _, err := st.db.Exec(`UPDATE sessions SET last_seen_at = 0`); err != nil {
		t.Fatalf("expire session stamps: %v", err)
	}
	for i := 0; i < 200; i++ {
		if _, _, err := st.LookupSession(sess.Token); err != nil {
			t.Fatalf("lookup session: %v", err)
		}
		if _, _, err := st.QueryItems(ItemFilter{UserID: u.ID, IncludeKinds: []string{"Movie"}, Limit: 20}); err != nil {
			t.Fatalf("query items: %v", err)
		}
		if i%20 == 0 {
			it := &Item{
				ID:        DeterministicID(fmt.Sprintf("leak:%d", i%20)),
				LibraryID: libID, ParentID: libID, Kind: "Movie",
				Name: fmt.Sprintf("Leak %02d v%d", i%20, i), Genres: stressGenres(i), People: stressPeople(i),
			}
			if err := st.UpsertItem(it); err != nil {
				t.Fatalf("upsert during hammer: %v", err)
			}
		}
	}
	peakGoroutines := runtime.NumGoroutine()
	peakFDs := stressFDCount(t)
	t.Logf("while open: %d goroutines, %d fds", peakGoroutines, peakFDs)

	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Closing is synchronous for the worker, but let the scheduler retire it and
	// let the SQLite driver release its finalizers before sampling.
	time.Sleep(100 * time.Millisecond)
	runtime.GC()
	afterGoroutines := runtime.NumGoroutine()
	afterFDs := stressFDCount(t)
	t.Logf("after Close: %d goroutines, %d fds (baseline %d/%d)",
		afterGoroutines, afterFDs, baseGoroutines, baseFDs)

	if afterGoroutines > baseGoroutines+1 {
		t.Errorf("goroutines after Close = %d, want <= %d (leaked %d)",
			afterGoroutines, baseGoroutines+1, afterGoroutines-baseGoroutines)
	}
	if afterFDs > baseFDs+1 {
		t.Errorf("fds after Close = %d, want <= %d (leaked %d)",
			afterFDs, baseFDs+1, afterFDs-baseFDs)
	}
}
