package metadata

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

func countItems(items []*store.Item, kind string, match func(*store.Item) bool) int {
	n := 0
	for _, it := range items {
		if it.Kind == kind && (match == nil || match(it)) {
			n++
		}
	}
	return n
}

func relPathBase(rel string) string {
	parts := strings.Split(rel, "/")
	return parts[len(parts)-1]
}

// storageEntry builds a discovery entry the way the backends report one.
func storageEntry(name string, size, mtime int64) storage.Entry {
	return storage.Entry{Name: name, RelPath: name, Size: size, ModTime: time.Unix(mtime, 0)}
}

// P3-5: two files for the same (season, episode) become ONE Episode with the larger
// file primary and the smaller one a MediaVersion, while unnumbered specials stay apart.
func TestScannerGroupsMultiVersionEpisodes(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "Shows/Show S/Season 01/Show S S01E01 2160p.mkv", bytes.Repeat([]byte("V"), 256))
	writeTree(t, root, "Shows/Show S/Season 01/Show S S01E01 1080p.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Shows/Show S/Specials/OVA A.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Shows/Show S/Specials/OVA B.mkv", bytes.Repeat([]byte("V"), 64))

	st, libs := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	libID := libs["Shows"].ID
	be := newParityBackend(t, root)
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	scanOnce(t, sc, false)

	items := listItems(t, st, libID)
	if got := countItems(items, "Episode", func(it *store.Item) bool { return it.SeasonNum == 1 }); got != 1 {
		t.Fatalf("expected exactly 1 episode for S01E01, got %d", got)
	}

	ep := requireItem(t, st, libID, "Episode", func(it *store.Item) bool { return it.SeasonNum == 1 && it.EpisodeNum == 1 })
	if got := relPathBase(ep.RelPath); got != "Show S S01E01 2160p.mkv" {
		t.Fatalf("largest file must be primary, got %q", ep.RelPath)
	}
	if want := store.DeterministicID("episode:" + ep.RelPath); ep.ID != want {
		t.Fatalf("episode id churned: want %q got %q", want, ep.ID)
	}
	if len(ep.Versions) != 1 {
		t.Fatalf("expected 1 version, got %d", len(ep.Versions))
	}
	if got := relPathBase(ep.Versions[0].RelPath); got != "Show S S01E01 1080p.mkv" {
		t.Fatalf("version must point at the 1080p file, got %q", ep.Versions[0].RelPath)
	}
	if want := store.DeterministicID("version:" + ep.Versions[0].RelPath); ep.Versions[0].ID != want {
		t.Fatalf("version id mismatch: want %q got %q", want, ep.Versions[0].ID)
	}
	if ep.Versions[0].SizeBytes != 64 {
		t.Fatalf("version size not carried: %d", ep.Versions[0].SizeBytes)
	}
	if ep.Versions[0].Container != "mkv" {
		t.Fatalf("version container not carried: %q", ep.Versions[0].Container)
	}

	// Unnumbered specials must never collapse into one item.
	if got := countItems(items, "Episode", func(it *store.Item) bool { return it.SeasonNum == 0 }); got != 2 {
		t.Fatalf("expected 2 distinct unnumbered specials, got %d", got)
	}
	names := map[string]bool{}
	for _, it := range items {
		if it.Kind == "Episode" && it.SeasonNum == 0 {
			names[it.Name] = true
		}
	}
	if !names["OVA A"] || !names["OVA B"] {
		t.Fatalf("unnumbered specials lost their titles: %v", names)
	}

	// Dropping the alternate cut must clear the MediaVersion list on rescan.
	gone := filepath.Join(root, filepath.FromSlash("Shows/Show S/Season 01/Show S S01E01 1080p.mkv"))
	if err := os.Remove(gone); err != nil {
		t.Fatalf("remove version file: %v", err)
	}
	scanOnce(t, sc, false)

	ep = requireItem(t, st, libID, "Episode", func(it *store.Item) bool { return it.SeasonNum == 1 && it.EpisodeNum == 1 })
	if len(ep.Versions) != 0 {
		t.Fatalf("expected versions cleared after removing the 1080p file, got %d", len(ep.Versions))
	}
	if got := relPathBase(ep.RelPath); got != "Show S S01E01 2160p.mkv" {
		t.Fatalf("primary must stay the 2160p file, got %q", ep.RelPath)
	}
}

// P3-6: movie trailers, featurettes and theme music are discovered locally as child
// rows, and an inline "-trailer" file is never grouped as an alternate movie version.
func TestScannerDiscoversMovieTrailersExtrasAndTheme(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "Movies/Dune (2021)/Dune (2021).mkv", bytes.Repeat([]byte("V"), 256))
	writeTree(t, root, "Movies/Dune (2021)/Dune (2021)-trailer.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Movies/Dune (2021)/Trailers/Teaser.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Movies/Dune (2021)/Featurettes/Making Of.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Movies/Dune (2021)/Extras/Deleted Scene.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Movies/Dune (2021)/theme.mp3", bytes.Repeat([]byte("A"), 32))

	st, libs := newParityStore(t, store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"})
	libID := libs["Movies"].ID
	be := newParityBackend(t, root)
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	scanOnce(t, sc, false)

	items := listItems(t, st, libID)
	movie := requireItem(t, st, libID, "Movie", func(*store.Item) bool { return true })
	if len(movie.Versions) != 0 {
		t.Fatalf("inline -trailer.mkv was grouped as an alternate version: %+v", movie.Versions)
	}
	if got := relPathBase(movie.RelPath); got != "Dune (2021).mkv" {
		t.Fatalf("trailer file became the movie primary: %q", movie.RelPath)
	}

	trailers := countItems(items, "Trailer", func(it *store.Item) bool { return it.ParentID == movie.ID })
	if trailers != 2 {
		t.Fatalf("expected 2 trailers (inline + Trailers/), got %d", trailers)
	}
	extras := countItems(items, "Extra", func(it *store.Item) bool { return it.ParentID == movie.ID })
	if extras != 2 {
		t.Fatalf("expected 2 extras (Featurettes/ + Extras/), got %d", extras)
	}
	themes := countItems(items, "ThemeSong", func(it *store.Item) bool { return it.ParentID == movie.ID })
	if themes != 1 {
		t.Fatalf("expected 1 theme song, got %d", themes)
	}

	theme := requireItem(t, st, libID, "ThemeSong", func(*store.Item) bool { return true })
	if theme.Container != "mp3" {
		t.Fatalf("theme container not derived from extension: %q", theme.Container)
	}
	if theme.Name != "Theme Song" {
		t.Fatalf("theme song display name not cleaned: %q", theme.Name)
	}
	if want := store.DeterministicID("theme:" + theme.RelPath); theme.ID != want {
		t.Fatalf("theme id mismatch: want %q got %q", want, theme.ID)
	}
	if !theme.Probed {
		t.Fatal("theme song must be stored as already resolved (no video probe)")
	}

	inline := requireItem(t, st, libID, "Trailer", func(it *store.Item) bool {
		return strings.HasSuffix(it.RelPath, "Dune (2021)-trailer.mkv")
	})
	if inline.Name != "Dune (2021)" {
		t.Fatalf("inline trailer name not cleaned: %q", inline.Name)
	}
	if want := store.DeterministicID("trailer:" + inline.RelPath); inline.ID != want {
		t.Fatalf("trailer id mismatch: want %q got %q", want, inline.ID)
	}
	if inner := requireItem(t, st, libID, "Extra", func(it *store.Item) bool {
		return strings.HasSuffix(it.RelPath, "Featurettes/Making Of.mkv")
	}); inner.Name != "Making Of" {
		t.Fatalf("extra name not cleaned: %q", inner.Name)
	}

	// Nothing changed on disk: no re-probe, no rows lost to stale cleanup.
	scanOnce(t, sc, false)
	if got := sc.Status().ProbedFiles; got != 0 {
		t.Fatalf("unchanged rescan re-probed %d files", got)
	}
	items = listItems(t, st, libID)
	if got := countItems(items, "Trailer", nil); got != 2 {
		t.Fatalf("unchanged rescan lost trailers: %d", got)
	}
	if got := countItems(items, "Extra", nil); got != 2 {
		t.Fatalf("unchanged rescan lost extras: %d", got)
	}

	// Stale cleanup: deleting a trailer and the theme must remove exactly those rows.
	for _, rel := range []string{"Movies/Dune (2021)/Trailers/Teaser.mkv", "Movies/Dune (2021)/theme.mp3"} {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("remove %s: %v", rel, err)
		}
	}
	scanOnce(t, sc, false)
	items = listItems(t, st, libID)
	if got := countItems(items, "Trailer", nil); got != 1 {
		t.Fatalf("expected 1 trailer after deleting Trailers/Teaser.mkv, got %d", got)
	}
	if got := countItems(items, "ThemeSong", nil); got != 0 {
		t.Fatalf("expected the deleted theme song to be removed, got %d", got)
	}
	if got := countItems(items, "Extra", nil); got != 2 {
		t.Fatalf("deleting a trailer/theme must not touch extras, got %d", got)
	}
}

// P3-6: a show keeps Specials/ as Season 0 while Trailers/, featurette folders and
// theme music attach to the Series itself.
func TestScannerDiscoversSeriesTrailersExtrasAndThemeWithSeason0Specials(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "Shows/Show R/Season 01/Show R S01E01.mkv", bytes.Repeat([]byte("V"), 128))
	writeTree(t, root, "Shows/Show R/Specials/Show R S00E01.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Shows/Show R/Trailers/PV1.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Shows/Show R/Behind The Scenes/Cast.mkv", bytes.Repeat([]byte("V"), 64))
	writeTree(t, root, "Shows/Show R/theme.mp3", bytes.Repeat([]byte("A"), 32))

	st, libs := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	libID := libs["Shows"].ID
	be := newParityBackend(t, root)
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	scanOnce(t, sc, false)

	items := listItems(t, st, libID)
	series := requireItem(t, st, libID, "Series", func(*store.Item) bool { return true })

	// Specials/ must still map to Season 0 with a real Episode.
	season0 := requireItem(t, st, libID, "Season", func(it *store.Item) bool { return it.SeasonNum == 0 })
	if season0.Name != "Specials" {
		t.Fatalf("season 0 must stay named Specials, got %q", season0.Name)
	}
	special := requireItem(t, st, libID, "Episode", func(it *store.Item) bool { return it.SeasonNum == 0 })
	if special.ParentID != season0.ID || special.SeriesID != series.ID {
		t.Fatalf("special not parented to the Specials season: parent=%q series=%q", special.ParentID, special.SeriesID)
	}
	if got := relPathBase(special.RelPath); got != "Show R S00E01.mkv" {
		t.Fatalf("unexpected special primary: %q", special.RelPath)
	}

	// Trailers/ and Behind The Scenes/ attach to the Series, not to Season 1.
	trailer := requireItem(t, st, libID, "Trailer", func(*store.Item) bool { return true })
	if trailer.ParentID != series.ID || trailer.SeriesID != series.ID {
		t.Fatalf("trailer not parented to the series: parent=%q series=%q", trailer.ParentID, trailer.SeriesID)
	}
	if got := relPathBase(trailer.RelPath); got != "PV1.mkv" {
		t.Fatalf("unexpected trailer file: %q", trailer.RelPath)
	}
	if trailer.Name != "PV1" {
		t.Fatalf("trailer name not cleaned: %q", trailer.Name)
	}

	extra := requireItem(t, st, libID, "Extra", func(*store.Item) bool { return true })
	if extra.ParentID != series.ID || extra.SeriesID != series.ID {
		t.Fatalf("extra not parented to the series: parent=%q series=%q", extra.ParentID, extra.SeriesID)
	}
	if extra.Name != "Cast" {
		t.Fatalf("extra name not cleaned: %q", extra.Name)
	}

	theme := requireItem(t, st, libID, "ThemeSong", func(*store.Item) bool { return true })
	if theme.ParentID != series.ID || theme.SeriesID != series.ID {
		t.Fatalf("theme song not parented to the series: parent=%q series=%q", theme.ParentID, theme.SeriesID)
	}
	if theme.Container != "mp3" {
		t.Fatalf("theme container not derived from extension: %q", theme.Container)
	}

	// Exactly one Season 1 episode: extras folders must never leak into episode scanning.
	if got := countItems(items, "Episode", func(it *store.Item) bool { return it.SeasonNum == 1 }); got != 1 {
		t.Fatalf("expected 1 regular episode, got %d", got)
	}
	if got := countItems(items, "Episode", nil); got != 2 {
		t.Fatalf("expected 2 episodes total (1 regular + 1 special), got %d", got)
	}

	// Trailers/extras/themes must never be announced as newly added titles.
	// (notifyFn is only invoked for newly added Movies/Episodes.)

	// Rescan stays quiet and keeps every child row.
	scanOnce(t, sc, false)
	if got := sc.Status().ProbedFiles; got != 0 {
		t.Fatalf("unchanged rescan re-probed %d files", got)
	}
	items = listItems(t, st, libID)
	if got := countItems(items, "Trailer", nil) + countItems(items, "Extra", nil) + countItems(items, "ThemeSong", nil); got != 3 {
		t.Fatalf("unchanged rescan lost extras: %d", got)
	}
}

// P3-6: a Series "Extras/" folder still means Season 0 (Jellyfin/Kodi show convention),
// while a Movie "Extras/" folder means special features.
func TestScannerSeriesExtrasFolderStaysSeason0(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, "Shows/Show X/Extras/Show X S00E05.mkv", bytes.Repeat([]byte("V"), 64))

	st, libs := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	libID := libs["Shows"].ID
	be := newParityBackend(t, root)
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	scanOnce(t, sc, false)

	items := listItems(t, st, libID)
	if got := countItems(items, "Extra", nil); got != 0 {
		t.Fatalf("series Extras/ must not become special features, got %d", got)
	}
	ep := requireItem(t, st, libID, "Episode", func(x *store.Item) bool { return x.SeasonNum == 0 })
	if ep.EpisodeNum != 5 {
		t.Fatalf("series Extras/ episode number lost: %d", ep.EpisodeNum)
	}
}

// Name conventions for the P3-6 discovery helpers.
func TestLocalExtraNamingAndFolders(t *testing.T) {
	cases := []struct {
		folder   string
		wantKind string
		wantOK   bool
	}{
		{"Trailers", "Trailer", true},
		{"trailers", "Trailer", true},
		{"Featurettes", "Extra", true},
		{"Deleted Scenes", "Extra", true},
		{"Behind The Scenes", "Extra", true},
		{"Other", "Extra", true},
		{"Specials", "", false},
		{"Season 01", "", false},
	}
	for _, c := range cases {
		kind, ok := movieExtraFolderKind(c.folder)
		if kind != c.wantKind || ok != c.wantOK {
			t.Fatalf("movie folder %q: got (%q,%v) want (%q,%v)", c.folder, kind, ok, c.wantKind, c.wantOK)
		}
	}
	for _, name := range []string{"Extras", "Specials", "OVA", "Season 01"} {
		if kind, ok := seriesExtraFolderKind(name); ok {
			t.Fatalf("series folder %q must stay Season 0 material, got kind %q", name, kind)
		}
	}
	if kind, ok := seriesExtraFolderKind("Behind The Scenes"); !ok || kind != "Extra" {
		t.Fatalf("series Behind The Scenes not recognised: (%q,%v)", kind, ok)
	}

	if !isInlineTrailerName("Dune (2021)-trailer.mkv") || !isInlineTrailerName("DUNE-Trailer.MP4") {
		t.Fatal("inline trailer detection is case-insensitive on the -trailer suffix")
	}
	if isInlineTrailerName("Trailer Park Boys S01E01.mkv") {
		t.Fatal("non suffixed filenames must not be inline trailers")
	}
	if got := extraDisplayName("Trailer", "Dune (2021)-trailer.mkv"); got != "Dune (2021)" {
		t.Fatalf("inline trailer display name: %q", got)
	}
	if got := extraDisplayName("Extra", "Making Of.mkv"); got != "Making Of" {
		t.Fatalf("extra display name: %q", got)
	}
	if got := extraDisplayName("ThemeSong", "theme.mp3"); got != "Theme Song" {
		t.Fatalf("theme display name: %q", got)
	}
	if got := extraDisplayName("ThemeSong", "Main Title.flac"); got != "Main Title" {
		t.Fatalf("named theme display name: %q", got)
	}
	for _, name := range []string{"theme.mp3", "THEME.FLAC", "theme.opus"} {
		if !isThemeSongName(name) {
			t.Fatalf("%q should be recognised as theme music", name)
		}
	}
	for _, name := range []string{"theme.mp4", "poster.jpg", "mytheme.mp3"} {
		if isThemeSongName(name) {
			t.Fatalf("%q must not be theme music", name)
		}
	}
	if !isThemeMusicFolder("Theme-Music") || !isThemeMusicFolder("theme music") {
		t.Fatal("Theme-Music/ folder detection failed")
	}
}

// The version diff helper drives needsProbe, so it must be exact and nil safe.
func TestVersionsDiffer(t *testing.T) {
	if !versionsDiffer(nil, nil) {
		t.Fatal("nil prev always needs a probe")
	}
	alt := discoveredVideo{entry: storageEntry("a.mkv", 10, 1000)}
	if !versionsDiffer(&store.Item{}, []discoveredVideo{alt}) {
		t.Fatal("count mismatch must be a change")
	}
	prev := &store.Item{Versions: []store.MediaVersion{{RelPath: "a.mkv", SizeBytes: 10, MtimeUnix: 1000}}}
	if versionsDiffer(prev, []discoveredVideo{alt}) {
		t.Fatal("identical version must not trigger a probe")
	}
	prev.Versions[0].SizeBytes = 11
	if !versionsDiffer(prev, []discoveredVideo{alt}) {
		t.Fatal("size change must trigger a probe")
	}
}
