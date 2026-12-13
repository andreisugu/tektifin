package metadata

// A storage hiccup must never be indistinguishable from a deletion. These tests
// drive the scanner twice: once over a healthy tree, then again over a backend
// that fails (or empties) specific folders, and assert that the second pass keeps
// the rows DeleteItems would otherwise remove together with their CASCADE'd
// user_data.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// flakyBackend wraps LocalFS with per-path ListDir faults.
type flakyBackend struct {
	*storage.LocalFS
	mu    sync.Mutex
	fail  map[string]error
	empty map[string]bool
}

func (b *flakyBackend) ListDir(ctx context.Context, relDir string) ([]storage.Entry, error) {
	b.mu.Lock()
	err := b.fail[relDir]
	empty := b.empty[relDir]
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if empty {
		return nil, nil
	}
	return b.LocalFS.ListDir(ctx, relDir)
}

func newFlakyBackend(t *testing.T, root string) *flakyBackend {
	t.Helper()
	lfs, err := storage.NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	return &flakyBackend{LocalFS: lfs, fail: map[string]error{}, empty: map[string]bool{}}
}

// pruneFixture is one scanned library plus the second, faulty scanner.
type pruneFixture struct {
	root   string
	st     *store.Store
	libs   map[string]store.Library
	fetch  *Fetcher
	userID string
}

func newPruneFixture(t *testing.T, libs ...store.Library) *pruneFixture {
	t.Helper()
	st, byName := newParityStore(t, libs...)
	u, err := st.CreateUser("watcher", "secret123", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return &pruneFixture{
		root:   t.TempDir(),
		st:     st,
		libs:   byName,
		fetch:  newParityFetcher(t, offlineHandler()),
		userID: u.ID,
	}
}

// firstScan runs a healthy pass so the store holds the baseline rows.
func (f *pruneFixture) firstScan(t *testing.T) {
	t.Helper()
	be := newFlakyBackend(t, f.root)
	scanOnce(t, NewScanner(f.st, be, f.fetch), false)
}

// rescan runs a pass over a backend with the given ListDir faults.
func (f *pruneFixture) rescan(t *testing.T, fail map[string]error, empty map[string]bool) {
	t.Helper()
	be := newFlakyBackend(t, f.root)
	for k, v := range fail {
		be.fail[k] = v
	}
	for k := range empty {
		be.empty[k] = true
	}
	scanOnce(t, NewScanner(f.st, be, f.fetch), false)
}

// items returns every stored row for a library keyed by id.
func (f *pruneFixture) items(t *testing.T, libName string) map[string]*store.Item {
	t.Helper()
	byID, err := f.st.ListItemsByLibrary(f.libs[libName].ID)
	if err != nil {
		t.Fatalf("list %s: %v", libName, err)
	}
	return byID
}

// markWatched writes a play state so the test can prove the CASCADE did not fire.
func (f *pruneFixture) markWatched(t *testing.T, itemID string) {
	t.Helper()
	if _, err := f.st.SetPlayed(f.userID, itemID, true); err != nil {
		t.Fatalf("set played: %v", err)
	}
}

func (f *pruneFixture) requireUserData(t *testing.T, itemID, why string) {
	t.Helper()
	it, err := f.st.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("%s: item %s was deleted: %v", why, itemID, err)
	}
	ud, err := f.st.GetUserData(f.userID, it)
	if err != nil {
		t.Fatalf("%s: user_data for %s: %v", why, itemID, err)
	}
	if !ud.Played {
		t.Fatalf("%s: user_data for %s lost its played flag", why, itemID)
	}
}

var errTransient = errors.New("webdav: i/o timeout")

// TestScanPreservesShowOnTransientListingError is the headline data-loss guard: an
// unreadable show folder must keep its Series, Seasons, Episodes and watch history.
func TestScanPreservesShowOnTransientListingError(t *testing.T) {
	f := newPruneFixture(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	writeTree(t, f.root, "Shows/Show A/Season 01/Show A S01E01.mkv", []byte("AAAA"))
	writeTree(t, f.root, "Shows/Show A/Season 01/Show A S01E02.mkv", []byte("BBBB"))
	writeTree(t, f.root, "Shows/Show B/Season 01/Show B S01E01.mkv", []byte("CCCC"))
	f.firstScan(t)

	before := f.items(t, "Shows")
	var showASeries, showAEp, showBSeries string
	for id, it := range before {
		if it.Kind == "Series" && it.Name == "Show A" {
			showASeries = id
		}
		if it.Kind == "Series" && it.Name == "Show B" {
			showBSeries = id
		}
	}
	for id, it := range before {
		if it.Kind == "Episode" && it.SeriesID == showASeries && it.EpisodeNum == 1 {
			showAEp = id
		}
	}
	if showASeries == "" || showAEp == "" || showBSeries == "" {
		t.Fatalf("baseline scan incomplete: %d items", len(before))
	}
	f.markWatched(t, showAEp)

	// Show B genuinely disappears from storage while Show A's folder times out.
	if err := os.RemoveAll(filepath.Join(f.root, "Shows", "Show B")); err != nil {
		t.Fatalf("remove Show B: %v", err)
	}
	f.rescan(t, map[string]error{"Shows/Show A": errTransient}, nil)

	after := listOf(f.items(t, "Shows"))
	series := map[string]int{}
	for _, it := range after {
		if it.Kind == "Series" {
			series[it.Name]++
		}
	}
	if series["Show A"] != 1 {
		t.Fatalf("Show A was pruned by a transient listing error: %v", series)
	}
	if series["Show B"] != 0 {
		t.Fatalf("Show B should still be pruned, got %v", series)
	}
	if n := countItems(after, "Episode", func(it *store.Item) bool { return it.SeriesID == showASeries }); n != 2 {
		t.Fatalf("Show A lost episodes: kept %d of 2", n)
	}
	if n := countItems(after, "Season", func(it *store.Item) bool { return it.SeriesID == showASeries }); n != 1 {
		t.Fatalf("Show A lost its season row: %d seasons left", n)
	}
	f.requireUserData(t, showAEp, "transient show listing error")
}

// TestScanPreservesSeasonOnTransientListingError covers the per-season timeout:
// only that season is kept, a deleted sibling season is still pruned.
func TestScanPreservesSeasonOnTransientListingError(t *testing.T) {
	f := newPruneFixture(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	writeTree(t, f.root, "Shows/Show/Season 01/Show S01E01.mkv", []byte("AAAA"))
	writeTree(t, f.root, "Shows/Show/Season 02/Show S02E01.mkv", []byte("BBBB"))
	f.firstScan(t)

	before := f.items(t, "Shows")
	ep2 := ""
	for id, it := range before {
		if it.Kind == "Episode" && it.SeasonNum == 2 {
			ep2 = id
		}
	}
	if ep2 == "" {
		t.Fatalf("baseline scan missed Season 02: %d items", len(before))
	}
	f.markWatched(t, ep2)

	if err := os.RemoveAll(filepath.Join(f.root, "Shows", "Show", "Season 01")); err != nil {
		t.Fatalf("remove Season 01: %v", err)
	}
	f.rescan(t, map[string]error{"Shows/Show/Season 02": errTransient}, nil)

	after := listOf(f.items(t, "Shows"))
	if n := countItems(after, "Episode", func(it *store.Item) bool { return it.SeasonNum == 2 }); n != 1 {
		t.Fatalf("Season 02 episode pruned on a transient error: %d left", n)
	}
	if n := countItems(after, "Episode", func(it *store.Item) bool { return it.SeasonNum == 1 }); n != 0 {
		t.Fatalf("Season 01 is gone from disk and must be pruned, %d rows left", n)
	}
	f.requireUserData(t, ep2, "transient season listing error")
}

// TestScanPreservesExtrasOnTransientListingError keeps Trailer/Extra/ThemeSong rows
// when their own folder cannot be listed.
func TestScanPreservesExtrasOnTransientListingError(t *testing.T) {
	f := newPruneFixture(t, store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"})
	writeTree(t, f.root, "Movies/Film (2020)/Film (2020).mkv", []byte("MOVIE"))
	writeTree(t, f.root, "Movies/Film (2020)/Trailers/Teaser.mp4", []byte("TRAILER"))
	writeTree(t, f.root, "Movies/Film (2020)/theme.mp3", []byte("ID3THEME"))
	f.firstScan(t)

	after := listOf(f.items(t, "Movies"))
	if n := countItems(after, "Trailer", nil); n != 1 {
		t.Fatalf("baseline scan missed the trailer: %d", n)
	}
	if n := countItems(after, "ThemeSong", nil); n != 1 {
		t.Fatalf("baseline scan missed the theme song: %d", n)
	}

	f.rescan(t, map[string]error{"Movies/Film (2020)/Trailers": errTransient}, nil)

	after = listOf(f.items(t, "Movies"))
	if n := countItems(after, "Trailer", nil); n != 1 {
		t.Fatalf("trailer pruned when its folder timed out: %d left", n)
	}
	if n := countItems(after, "ThemeSong", nil); n != 1 {
		t.Fatalf("theme song pruned by an unrelated folder error: %d left", n)
	}
	if n := countItems(after, "Movie", nil); n != 1 {
		t.Fatalf("movie row lost: %d", n)
	}
}

// TestScanPreservesMovieOnTransientListingError covers a movie folder timeout.
func TestScanPreservesMovieOnTransientListingError(t *testing.T) {
	f := newPruneFixture(t, store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"})
	writeTree(t, f.root, "Movies/Keep (2020)/Keep (2020).mkv", []byte("KEEP"))
	writeTree(t, f.root, "Movies/Keep (2020)/Featurettes/Making Of.mp4", []byte("EXTRA"))
	writeTree(t, f.root, "Movies/Gone (2021)/Gone (2021).mkv", []byte("GONE"))
	f.firstScan(t)

	before := f.items(t, "Movies")
	movieID := ""
	for id, it := range before {
		if it.Kind == "Movie" && it.Name == "Keep" {
			movieID = id
		}
	}
	if movieID == "" {
		t.Fatalf("baseline scan missed the movie: %d items", len(before))
	}
	f.markWatched(t, movieID)

	if err := os.RemoveAll(filepath.Join(f.root, "Movies", "Gone (2021)")); err != nil {
		t.Fatalf("remove Gone: %v", err)
	}
	f.rescan(t, map[string]error{"Movies/Keep (2020)": errTransient}, nil)

	after := listOf(f.items(t, "Movies"))
	names := map[string]int{}
	for _, it := range after {
		if it.Kind == "Movie" {
			names[it.Name]++
		}
	}
	if names["Keep"] != 1 {
		t.Fatalf("movie pruned by a transient listing error: %v", names)
	}
	if names["Gone"] != 0 {
		t.Fatalf("the deleted movie must still be pruned: %v", names)
	}
	if n := countItems(after, "Extra", nil); n != 1 {
		t.Fatalf("movie extra lost with its folder: %d left", n)
	}
	f.requireUserData(t, movieID, "transient movie listing error")
}

// TestScanRefusesBulkPruneWhenRootIsEmpty is the unmounted-NAS guard: an empty
// root listing must not wipe a populated library.
func TestScanRefusesBulkPruneWhenRootIsEmpty(t *testing.T) {
	shows := newPruneFixture(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	writeTree(t, shows.root, "Shows/Show/Season 01/Show S01E01.mkv", []byte("AAAA"))
	shows.firstScan(t)
	if n := len(shows.items(t, "Shows")); n == 0 {
		t.Fatal("baseline scan produced no rows")
	}
	shows.rescan(t, nil, map[string]bool{"Shows": true})
	if got := len(shows.items(t, "Shows")); got != 3 {
		t.Fatalf("empty root pruned the library: %d rows left, want 3 (series+season+episode)", got)
	}

	movies := newPruneFixture(t, store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"})
	writeTree(t, movies.root, "Movies/Film (2020)/Film (2020).mkv", []byte("MOVIE"))
	movies.firstScan(t)
	if n := len(movies.items(t, "Movies")); n == 0 {
		t.Fatal("baseline movie scan produced no rows")
	}
	movies.rescan(t, nil, map[string]bool{"Movies": true})
	if got := len(movies.items(t, "Movies")); got != 1 {
		t.Fatalf("empty movie root pruned the library: %d rows left, want 1", got)
	}
}

// listOf flattens an id-keyed item map into a slice for countItems.
func listOf(byID map[string]*store.Item) []*store.Item {
	out := make([]*store.Item, 0, len(byID))
	for _, it := range byID {
		out = append(out, it)
	}
	return out
}
