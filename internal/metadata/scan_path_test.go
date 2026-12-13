package metadata

// Targeted scanning must be surgical: a scan of one movie, one series, one season
// or one file may only list folders inside that scope, and its prune may only
// reach rows that belong to it. These tests record every ListDir call and assert
// both halves of that promise: what got scanned, and what was left alone.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// callsBackend wraps LocalFS so a test can assert exactly which folders a scan
// listed and inject a transient failure per path.
type callsBackend struct {
	*storage.LocalFS
	mu   sync.Mutex
	list []string
	fail map[string]error
}

func (b *callsBackend) ListDir(ctx context.Context, relDir string) ([]storage.Entry, error) {
	b.mu.Lock()
	b.list = append(b.list, relDir)
	failErr := b.fail[relDir]
	b.mu.Unlock()
	if failErr != nil {
		return nil, failErr
	}
	return b.LocalFS.ListDir(ctx, relDir)
}

func newCallsBackend(t *testing.T, root string) *callsBackend {
	t.Helper()
	lfs, err := storage.NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	return &callsBackend{LocalFS: lfs, fail: map[string]error{}}
}

func (b *callsBackend) reset() {
	b.mu.Lock()
	b.list = nil
	b.mu.Unlock()
}

func (b *callsBackend) lists() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.list...)
}

func (b *callsBackend) failOn(rel string, err error) {
	b.mu.Lock()
	b.fail[rel] = err
	b.mu.Unlock()
}

// pathFixture is one scanned tree plus the recording backend and its scanner.
type pathFixture struct {
	root string
	st   *store.Store
	libs map[string]store.Library
	be   *callsBackend
	sc   *Scanner
}

func newPathFixture(t *testing.T, libs ...store.Library) *pathFixture {
	t.Helper()
	st, byName := newParityStore(t, libs...)
	root := t.TempDir()
	be := newCallsBackend(t, root)
	return &pathFixture{
		root: root,
		st:   st,
		libs: byName,
		be:   be,
		sc:   NewScanner(st, be, newParityFetcher(t, offlineHandler())),
	}
}

func (f *pathFixture) write(t *testing.T, rel string, data []byte) {
	t.Helper()
	writeTree(t, f.root, rel, data)
}

// seed runs the initial full scan every targeted test starts from.
func (f *pathFixture) seed(t *testing.T) {
	t.Helper()
	scanOnce(t, f.sc, false)
	f.be.reset()
}

func (f *pathFixture) item(t *testing.T, id string) *store.Item {
	t.Helper()
	it, err := f.st.GetItem(id, "", false)
	if err != nil {
		t.Fatalf("item %s missing: %v", id, err)
	}
	return it
}

func (f *pathFixture) gone(t *testing.T, id, why string) {
	t.Helper()
	if _, err := f.st.GetItem(id, "", false); err == nil {
		t.Fatalf("%s: item %s was not pruned", why, id)
	}
}

func (f *pathFixture) requireNoList(t *testing.T, lists []string, forbidden ...string) {
	t.Helper()
	for _, got := range lists {
		for _, bad := range forbidden {
			if got == bad {
				t.Fatalf("targeted scan listed %q, which is outside its scope (all calls: %v)", bad, lists)
			}
		}
	}
}

func (f *pathFixture) requireLists(t *testing.T, lists []string, want ...string) {
	t.Helper()
	if len(lists) != len(want) {
		t.Fatalf("ListDir calls = %v, want exactly %v", lists, want)
	}
	for i := range want {
		if lists[i] != want[i] {
			t.Fatalf("ListDir calls = %v, want exactly %v", lists, want)
		}
	}
}

func (f *pathFixture) requireListed(t *testing.T, lists []string, want string) {
	t.Helper()
	for _, got := range lists {
		if got == want {
			return
		}
	}
	t.Fatalf("targeted scan never listed %q (all calls: %v)", want, lists)
}

func movieID(rel string) string  { return store.DeterministicID("movie:" + rel) }
func seriesID(rel string) string { return store.DeterministicID("series:" + rel) }
func seasonID(rel string, n int) string {
	return store.DeterministicID(fmt.Sprintf("season:%s:S%d", rel, n))
}
func episodeID(rel string) string { return store.DeterministicID("episode:" + rel) }

func TestScanPathsSingleMovieFolderSkipsSiblings(t *testing.T) {
	f := newPathFixture(t, store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"})
	f.write(t, "Movies/Dune (2021)/Dune (2021).mkv", []byte("DUNE-FEATURE"))
	f.write(t, "Movies/Arrival (2016)/Arrival (2016).mkv", []byte("ARRIVAL-FEATURE"))
	f.seed(t)

	dune := movieID("Movies/Dune (2021)/Dune (2021).mkv")
	duneBefore := f.item(t, dune)
	arrival := movieID("Movies/Arrival (2016)/Arrival (2016).mkv")

	res, err := f.sc.ScanPaths(context.Background(), []string{"Movies/Arrival (2016)"}, false, false)
	if err != nil {
		t.Fatalf("ScanPaths: %v", err)
	}

	lists := f.be.lists()
	f.requireLists(t, lists, "Movies/Arrival (2016)")
	f.requireNoList(t, lists, "Movies", "Movies/Dune (2021)")

	item := f.item(t, arrival)
	if item.RelPath != "Movies/Arrival (2016)/Arrival (2016).mkv" {
		t.Fatalf("arrival rel path = %q", item.RelPath)
	}
	if !item.Probed {
		t.Fatal("arrival was not probed by the targeted scan")
	}
	if res.ScannedFiles != 1 {
		t.Fatalf("scanned files = %d, want 1", res.ScannedFiles)
	}
	if len(res.AddedIDs) != 0 || len(res.RemovedIDs) != 0 {
		t.Fatalf("rescan of an indexed movie added %v / removed %v", res.AddedIDs, res.RemovedIDs)
	}

	duneAfter := f.item(t, dune)
	if duneAfter.UpdatedAt != duneBefore.UpdatedAt || duneAfter.SizeBytes != duneBefore.SizeBytes {
		t.Fatalf("sibling movie changed: %+v -> %+v", duneBefore, duneAfter)
	}
}

func TestScanPathsSingleEpisodeFileSkipsOtherShowsAndSeasons(t *testing.T) {
	f := newPathFixture(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	f.write(t, "Shows/Show A/Season 01/Show A - S01E01.mp4", []byte("A-S01E01"))
	f.write(t, "Shows/Show A/Season 02/Show A - S02E01.mp4", []byte("A-S02E01"))
	f.write(t, "Shows/Show B/Season 01/Show B - S01E01.mp4", []byte("B-S01E01"))
	f.seed(t)

	showA := seriesID("Shows/Show A")
	before := f.item(t, showA)

	newEp := "Shows/Show A/Season 02/Show A - S02E02.mp4"
	f.write(t, newEp, []byte("A-S02E02-BRAND-NEW"))
	time.Sleep(1100 * time.Millisecond) // updated_at has one-second resolution

	var (
		calls     int
		gotAdded  []string
		gotUpdate []string
		gotRemove []string
	)
	f.sc.SetChangeFunc(func(a, u, r []string) {
		calls++
		gotAdded, gotUpdate, gotRemove = a, u, r
	})

	res, err := f.sc.ScanPaths(context.Background(), []string{newEp}, false, false)
	if err != nil {
		t.Fatalf("ScanPaths: %v", err)
	}

	// One and only one listing: the season folder the file lives in.
	lists := f.be.lists()
	f.requireLists(t, lists, "Shows/Show A/Season 02")
	f.requireNoList(t, lists, "Shows", "Shows/Show A", "Shows/Show A/Season 01", "Shows/Show B")

	epID := episodeID(newEp)
	ep := f.item(t, epID)
	if ep.SeasonNum != 2 || ep.EpisodeNum != 2 {
		t.Fatalf("new episode parsed as S%dE%d", ep.SeasonNum, ep.EpisodeNum)
	}
	if ep.SeriesID != showA {
		t.Fatalf("new episode series = %q, want %q", ep.SeriesID, showA)
	}

	after := f.item(t, showA)
	if after.UpdatedAt <= before.UpdatedAt {
		t.Fatalf("series updated_at not bumped: before=%d after=%d", before.UpdatedAt, after.UpdatedAt)
	}

	mustContain(t, res.AddedIDs, epID)
	if calls != 1 {
		t.Fatalf("change callback fired %d times, want 1", calls)
	}
	mustContain(t, gotAdded, epID)
	if len(gotRemove) != 0 {
		t.Fatalf("targeted episode scan pruned %v", gotRemove)
	}
	if len(gotUpdate) == 0 {
		t.Fatal("series updated_at bump was not reported as an update")
	}
	if len(res.AddedTitles) != 1 || !strings.Contains(res.AddedTitles[0], "S02E02") {
		t.Fatalf("added titles = %v", res.AddedTitles)
	}
	if res.ProbedFiles != 1 {
		t.Fatalf("probed files = %d, want 1", res.ProbedFiles)
	}

	// The other season and the other show keep every row they had.
	f.item(t, episodeID("Shows/Show A/Season 01/Show A - S01E01.mp4"))
	f.item(t, episodeID("Shows/Show A/Season 02/Show A - S02E01.mp4"))
	f.item(t, episodeID("Shows/Show B/Season 01/Show B - S01E01.mp4"))
	f.item(t, seriesID("Shows/Show B"))
}

func TestScanPathsNewSeriesFromEpisodeFile(t *testing.T) {
	f := newPathFixture(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	f.write(t, "Shows/Show A/Season 01/Show A - S01E01.mp4", []byte("A-S01E01"))
	f.seed(t)

	showA := seriesID("Shows/Show A")
	showABefore := f.item(t, showA)

	newShow := "Shows/New Show/Season 01/New Show - S01E01.mp4"
	f.write(t, newShow, []byte("NEW-SHOW-PILOT"))

	res, err := f.sc.ScanPaths(context.Background(), []string{newShow}, false, false)
	if err != nil {
		t.Fatalf("ScanPaths: %v", err)
	}

	lists := f.be.lists()
	f.requireListed(t, lists, "Shows/New Show")
	f.requireNoList(t, lists, "Shows", "Shows/Show A", "Shows/Show A/Season 01")

	newSeries := seriesID("Shows/New Show")
	newSeason := seasonID("Shows/New Show", 1)
	newEp := episodeID(newShow)

	ser := f.item(t, newSeries)
	if ser.Kind != "Series" || ser.ParentID != f.libs["Shows"].ID {
		t.Fatalf("new series row = %+v", ser)
	}
	sea := f.item(t, newSeason)
	if sea.Kind != "Season" || sea.SeriesID != newSeries || sea.SeasonNum != 1 {
		t.Fatalf("new season row = %+v", sea)
	}
	ep := f.item(t, newEp)
	if ep.Kind != "Episode" || ep.SeasonID != newSeason || ep.EpisodeNum != 1 {
		t.Fatalf("new episode row = %+v", ep)
	}

	mustContain(t, res.AddedIDs, newSeries)
	mustContain(t, res.AddedIDs, newSeason)
	mustContain(t, res.AddedIDs, newEp)
	if len(res.RemovedIDs) != 0 {
		t.Fatalf("new series scan pruned %v", res.RemovedIDs)
	}

	if after := f.item(t, showA); after.UpdatedAt != showABefore.UpdatedAt {
		t.Fatalf("unrelated show was touched: %d -> %d", showABefore.UpdatedAt, after.UpdatedAt)
	}
}

func TestScanPathsDeleteFileAndFolderSafely(t *testing.T) {
	f := newPathFixture(t,
		store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
	)
	f.write(t, "Movies/Dune (2021)/Dune (2021).mkv", []byte("DUNE-FEATURE"))
	f.write(t, "Movies/Arrival (2016)/Arrival (2016).mkv", []byte("ARRIVAL-FEATURE"))
	f.write(t, "Shows/Show A/Season 01/Show A - S01E01.mp4", []byte("A-S01E01"))
	f.write(t, "Shows/Show A/Season 01/Show A - S01E02.mp4", []byte("A-S01E02"))
	f.write(t, "Shows/Show B/Season 01/Show B - S01E01.mp4", []byte("B-S01E01"))
	f.seed(t)

	dune := movieID("Movies/Dune (2021)/Dune (2021).mkv")
	arrival := movieID("Movies/Arrival (2016)/Arrival (2016).mkv")
	showA := seriesID("Shows/Show A")
	seasonA1 := seasonID("Shows/Show A", 1)
	epA1 := episodeID("Shows/Show A/Season 01/Show A - S01E01.mp4")
	epA2 := episodeID("Shows/Show A/Season 01/Show A - S01E02.mp4")
	epB1 := episodeID("Shows/Show B/Season 01/Show B - S01E01.mp4")
	showB := seriesID("Shows/Show B")
	duneBefore := f.item(t, dune)

	// A deleted movie folder prunes that movie and nothing else.
	if err := os.RemoveAll(filepath.Join(f.root, "Movies", "Arrival (2016)")); err != nil {
		t.Fatalf("remove movie folder: %v", err)
	}
	f.be.reset()
	res, err := f.sc.ScanPaths(context.Background(), []string{"Movies/Arrival (2016)"}, false, false)
	if err != nil {
		t.Fatalf("ScanPaths (movie): %v", err)
	}
	mustContain(t, res.RemovedIDs, arrival)
	if res.RemovedItems != 1 {
		t.Fatalf("removed items = %d, want 1", res.RemovedItems)
	}
	f.gone(t, arrival, "deleted movie folder")
	f.item(t, dune)
	if after := f.item(t, dune); after.UpdatedAt != duneBefore.UpdatedAt {
		t.Fatalf("sibling movie touched by a delete scan: %d -> %d", duneBefore.UpdatedAt, after.UpdatedAt)
	}

	// A deleted episode prunes that episode only; the season and show survive.
	if err := os.Remove(filepath.Join(f.root, "Shows", "Show A", "Season 01", "Show A - S01E02.mp4")); err != nil {
		t.Fatalf("remove episode: %v", err)
	}
	f.be.reset()
	res, err = f.sc.ScanPaths(context.Background(), []string{"Shows/Show A/Season 01"}, false, false)
	if err != nil {
		t.Fatalf("ScanPaths (episode): %v", err)
	}
	mustContain(t, res.RemovedIDs, epA2)
	f.gone(t, epA2, "deleted episode file")
	f.item(t, epA1)
	f.item(t, seasonA1)
	f.item(t, showA)
	f.item(t, epB1)
	f.item(t, showB)
}

func TestScanPathsTransientErrorNeverPrunes(t *testing.T) {
	f := newPathFixture(t,
		store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
	)
	f.write(t, "Movies/Dune (2021)/Dune (2021).mkv", []byte("DUNE-FEATURE"))
	f.write(t, "Shows/Show A/Season 01/Show A - S01E01.mp4", []byte("A-S01E01"))
	f.write(t, "Shows/Show B/Season 01/Show B - S01E01.mp4", []byte("B-S01E01"))
	f.seed(t)

	user, err := f.st.CreateUser("watcher", "secret123", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	dune := movieID("Movies/Dune (2021)/Dune (2021).mkv")
	epA1 := episodeID("Shows/Show A/Season 01/Show A - S01E01.mp4")
	for _, id := range []string{dune, epA1} {
		if _, err := f.st.SetPlayed(user.ID, id, true); err != nil {
			t.Fatalf("set played %s: %v", id, err)
		}
	}

	transient := errors.New("webdav: i/o timeout")

	// Season target: the season folder and its show both fail, so nothing may be
	// pruned and the caller must see the error.
	f.be.failOn("Shows/Show A/Season 01", transient)
	f.be.failOn("Shows/Show A", transient)
	if _, err := f.sc.ScanPaths(context.Background(), []string{"Shows/Show A/Season 01/Show A - S01E01.mp4"}, false, false); err == nil {
		t.Fatal("targeted season scan swallowed a transient listing error")
	}
	f.item(t, epA1)

	// Series target: show folder and library root both fail.
	f.be.failOn("Shows", transient)
	if _, err := f.sc.ScanPaths(context.Background(), []string{"Shows/Show A"}, false, false); err == nil {
		t.Fatal("targeted series scan swallowed a transient listing error")
	}
	f.item(t, epA1)
	f.item(t, seriesID("Shows/Show A"))

	// Movie target: movie folder and library root both fail.
	f.be.failOn("Movies/Dune (2021)", transient)
	f.be.failOn("Movies", transient)
	if _, err := f.sc.ScanPaths(context.Background(), []string{"Movies/Dune (2021)"}, false, false); err == nil {
		t.Fatal("targeted movie scan swallowed a transient listing error")
	}
	f.item(t, dune)

	// The show whose root still answers is fully preserved, as is watch history.
	f.item(t, episodeID("Shows/Show B/Season 01/Show B - S01E01.mp4"))
	for _, id := range []string{dune, epA1} {
		it := f.item(t, id)
		ud, err := f.st.GetUserData(user.ID, it)
		if err != nil {
			t.Fatalf("user data for %s: %v", id, err)
		}
		if !ud.Played {
			t.Fatalf("user data for %s lost its played flag", id)
		}
	}
}

func TestScanPathsAbsoluteMediaRootAndValidation(t *testing.T) {
	f := newPathFixture(t,
		store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
	)
	f.write(t, "Movies/Dune (2021)/Dune (2021).mkv", []byte("DUNE-FEATURE"))
	f.write(t, "Shows/Show A/Season 01/Show A - S01E01.mp4", []byte("A-S01E01"))
	f.seed(t)

	f.sc.SetMediaRoot("/mnt/media")

	targets, err := f.sc.ResolvePaths([]string{"/mnt/media/Shows/Show A/Season 01/Show A - S01E01.mp4"})
	if err != nil {
		t.Fatalf("absolute media root path: %v", err)
	}
	if len(targets) != 1 || targets[0].Library.Name != "Shows" ||
		targets[0].RelPath != "Shows/Show A/Season 01/Show A - S01E01.mp4" ||
		targets[0].Sub != "Show A/Season 01/Show A - S01E01.mp4" {
		t.Fatalf("absolute path resolved to %+v", targets)
	}

	// Backslashes, duplicates and nested paths collapse onto the widest scope.
	targets, err = f.sc.ResolvePaths([]string{
		`/mnt/media/Shows\Show A`,
		"Shows/Show A/Season 01/Show A - S01E01.mp4",
		" /mnt/media/Shows/Show A ",
		"Shows/Show A",
	})
	if err != nil {
		t.Fatalf("nested paths: %v", err)
	}
	if len(targets) != 1 || targets[0].RelPath != "Shows/Show A" || targets[0].Sub != "Show A" {
		t.Fatalf("nested paths resolved to %+v", targets)
	}

	bad := [][]string{
		nil,
		{},
		{""},
		{"   "},
		{"../etc/passwd"},
		{"Shows/../../etc"},
		{`Shows\..\..\etc`},
		{"/"},
		{"Music/Album"},
		{"/etc/passwd"},
		{"Shows/Show A", "Nope/Show"},
	}
	for _, paths := range bad {
		if _, err := f.sc.ResolvePaths(paths); err == nil {
			t.Fatalf("paths %v were accepted, want a validation error", paths)
		}
	}

	// An absolute path outside the root is still accepted when it names a library.
	targets, err = f.sc.ResolvePaths([]string{"/Shows/Show A/Season 01"})
	if err != nil || len(targets) != 1 || targets[0].Sub != "Show A/Season 01" {
		t.Fatalf("library-prefixed absolute path: targets=%+v err=%v", targets, err)
	}

	// The single-scan guard is a sentinel callers can test with errors.Is.
	f.sc.mu.Lock()
	f.sc.status.Running = true
	f.sc.mu.Unlock()
	defer func() {
		f.sc.mu.Lock()
		f.sc.status.Running = false
		f.sc.mu.Unlock()
	}()

	if _, err := f.sc.ScanPaths(context.Background(), []string{"Shows/Show A"}, false, false); !errors.Is(err, ErrScanRunning) {
		t.Fatalf("ScanPaths while running returned %v, want ErrScanRunning", err)
	}
	started, err := f.sc.TriggerPathsAsync([]string{"Shows/Show A"}, false, false)
	if err != nil || started {
		t.Fatalf("TriggerPathsAsync while running = (%v, %v), want (false, nil)", started, err)
	}
	if err := f.sc.ScanSync(context.Background(), false); !errors.Is(err, ErrScanRunning) {
		t.Fatalf("ScanSync while running returned %v, want ErrScanRunning", err)
	}
}

func TestScanPathsLibraryRootAndLooseMovieFile(t *testing.T) {
	f := newPathFixture(t,
		store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
	)
	f.write(t, "Movies/Dune (2021).mkv", []byte("DUNE-LOOSE"))
	f.write(t, "Movies/Arrival (2016)/Arrival (2016).mkv", []byte("ARRIVAL-FEATURE"))
	f.write(t, "Shows/Show A/Season 01/Show A - S01E01.mp4", []byte("A-S01E01"))
	f.seed(t)

	loose := movieID("Movies/Dune (2021).mkv")
	arrival := movieID("Movies/Arrival (2016)/Arrival (2016).mkv")
	arrivalBefore := f.item(t, arrival)

	// A changed loose file re-probes only itself.
	f.write(t, "Movies/Dune (2021).mkv", []byte("DUNE-LOOSE-EXTENDED-CUT"))
	res, err := f.sc.ScanPaths(context.Background(), []string{"Movies/Dune (2021).mkv"}, false, false)
	if err != nil {
		t.Fatalf("ScanPaths (loose file): %v", err)
	}
	f.requireLists(t, f.be.lists(), "Movies")
	if res.ProbedFiles != 1 {
		t.Fatalf("probed files = %d, want 1", res.ProbedFiles)
	}
	if after := f.item(t, arrival); after.UpdatedAt != arrivalBefore.UpdatedAt {
		t.Fatal("loose movie scan touched a sibling movie folder")
	}

	// Deleting it prunes exactly its row.
	if err := os.Remove(filepath.Join(f.root, "Movies", "Dune (2021).mkv")); err != nil {
		t.Fatalf("remove loose movie: %v", err)
	}
	f.be.reset()
	res, err = f.sc.ScanPaths(context.Background(), []string{"Movies/Dune (2021).mkv"}, false, false)
	if err != nil {
		t.Fatalf("ScanPaths (deleted loose file): %v", err)
	}
	mustContain(t, res.RemovedIDs, loose)
	f.gone(t, loose, "deleted loose movie")
	f.item(t, arrival)

	// A library-root target scans that library and skips the other one.
	f.be.reset()
	if _, err := f.sc.ScanPaths(context.Background(), []string{"Shows"}, false, false); err != nil {
		t.Fatalf("ScanPaths (library root): %v", err)
	}
	f.requireNoList(t, f.be.lists(), "Movies", "Movies/Arrival (2016)")
	f.item(t, seriesID("Shows/Show A"))
}

func TestScanPathsDeletedSeasonPrunesEmptyShells(t *testing.T) {
	f := newPathFixture(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	f.write(t, "Shows/Show C/Season 01/Show C - S01E01.mp4", []byte("C-S01E01"))
	f.write(t, "Shows/Show C/Season 02/Show C - S02E01.mp4", []byte("C-S02E01"))
	f.write(t, "Shows/Show D/Season 01/Show D - S01E01.mp4", []byte("D-S01E01"))
	f.seed(t)

	showC := seriesID("Shows/Show C")
	seasonC1 := seasonID("Shows/Show C", 1)
	seasonC2 := seasonID("Shows/Show C", 2)
	epC1 := episodeID("Shows/Show C/Season 01/Show C - S01E01.mp4")
	epC2 := episodeID("Shows/Show C/Season 02/Show C - S02E01.mp4")

	// Removing one season folder prunes that season and its episodes only.
	if err := os.RemoveAll(filepath.Join(f.root, "Shows", "Show C", "Season 02")); err != nil {
		t.Fatalf("remove season folder: %v", err)
	}
	res, err := f.sc.ScanPaths(context.Background(), []string{"Shows/Show C/Season 02"}, false, false)
	if err != nil {
		t.Fatalf("ScanPaths (deleted season): %v", err)
	}
	mustContain(t, res.RemovedIDs, seasonC2)
	mustContain(t, res.RemovedIDs, epC2)
	f.gone(t, epC2, "deleted season folder")
	f.gone(t, seasonC2, "deleted season folder")
	f.item(t, showC)
	f.item(t, seasonC1)
	f.item(t, epC1)
	f.item(t, seriesID("Shows/Show D"))

	// Removing the last season leaves no hollow Series behind.
	if err := os.RemoveAll(filepath.Join(f.root, "Shows", "Show C", "Season 01")); err != nil {
		t.Fatalf("remove last season folder: %v", err)
	}
	res, err = f.sc.ScanPaths(context.Background(), []string{"Shows/Show C/Season 01"}, false, false)
	if err != nil {
		t.Fatalf("ScanPaths (last season): %v", err)
	}
	mustContain(t, res.RemovedIDs, epC1)
	mustContain(t, res.RemovedIDs, seasonC1)
	mustContain(t, res.RemovedIDs, showC)
	f.gone(t, showC, "series left without seasons or episodes")
	f.item(t, seriesID("Shows/Show D"))
	f.item(t, episodeID("Shows/Show D/Season 01/Show D - S01E01.mp4"))
}

func TestScanPathsEmptyRootNeverPrunesUserData(t *testing.T) {
	f := newPathFixture(t,
		store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
	)
	f.write(t, "Movies/Dune (2021)/Dune (2021).mkv", []byte("DUNE"))
	f.write(t, "Shows/Show A/Season 01/Show A - S01E01.mp4", []byte("S01E01"))
	f.seed(t)

	u, err := f.st.CreateUser("viewer", "secret123", false, "auto")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	dune := movieID("Movies/Dune (2021)/Dune (2021).mkv")
	ep := episodeID("Shows/Show A/Season 01/Show A - S01E01.mp4")
	if _, err := f.st.UpdateProgress(u.ID, dune, 900_000_000, false); err != nil {
		t.Fatalf("UpdateProgress movie: %v", err)
	}
	if _, err := f.st.UpdateProgress(u.ID, ep, 450_000_000, false); err != nil {
		t.Fatalf("UpdateProgress ep: %v", err)
	}

	// Simulate an unmounted share: both library roots exist as empty directories,
	// so LocalFS.ListDir returns (nil, nil) for every subfolder and root.
	if err := os.RemoveAll(filepath.Join(f.root, "Movies", "Dune (2021)")); err != nil {
		t.Fatalf("clear movies: %v", err)
	}
	if err := os.RemoveAll(filepath.Join(f.root, "Shows", "Show A")); err != nil {
		t.Fatalf("clear shows: %v", err)
	}

	if _, err := f.sc.ScanPaths(context.Background(), []string{"Movies/Dune (2021)"}, false, false); err == nil {
		t.Fatal("expected error refusing to prune movie when library root is empty")
	}
	if _, err := f.sc.ScanPaths(context.Background(), []string{"Shows/Show A/Season 01"}, false, false); err == nil {
		t.Fatal("expected error refusing to prune season when library root is empty")
	}
	if _, err := f.sc.ScanPaths(context.Background(), []string{"Shows/Show A"}, false, false); err == nil {
		t.Fatal("expected error refusing to prune series when library root is empty")
	}

	// Both items and their user_data watch progress must survive untouched.
	duneIt := f.item(t, dune)
	epIt := f.item(t, ep)
	if ud, err := f.st.GetUserData(u.ID, duneIt); err != nil || ud.PositionTicks != 900_000_000 {
		t.Fatalf("movie user_data lost: ud=%+v err=%v", ud, err)
	}
	if ud, err := f.st.GetUserData(u.ID, epIt); err != nil || ud.PositionTicks != 450_000_000 {
		t.Fatalf("episode user_data lost: ud=%+v err=%v", ud, err)
	}
}

func TestScanPathsShowRootSidecarsRefreshSeriesSafely(t *testing.T) {
	f := newPathFixture(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	f.write(t, "Shows/Show A/Season 01/Show A - S01E01.mp4", []byte("A-S01E01"))
	f.write(t, "Shows/Show A/theme.mp3", []byte("ID3-THEME"))
	f.seed(t)

	showA := seriesID("Shows/Show A")
	epA := episodeID("Shows/Show A/Season 01/Show A - S01E01.mp4")
	themeID := store.DeterministicID("theme:Shows/Show A/theme.mp3")
	f.item(t, themeID)

	// Targeting show-root sidecar files must route to the series scan, never to
	// Season 1 where theme.mp3 would be pruned as a missing season folder.
	for _, p := range []string{"Shows/Show A/theme.mp3", "Shows/Show A/poster.jpg", "Shows/Show A/tvshow.nfo"} {
		res, err := f.sc.ScanPaths(context.Background(), []string{p}, false, false)
		if err != nil {
			t.Fatalf("ScanPaths(%q): %v", p, err)
		}
		if len(res.RemovedIDs) != 0 {
			t.Fatalf("ScanPaths(%q) unexpectedly removed %v", p, res.RemovedIDs)
		}
		f.item(t, showA)
		f.item(t, epA)
		f.item(t, themeID)
	}
}
