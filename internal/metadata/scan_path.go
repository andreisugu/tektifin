package metadata

// Targeted scanning: rescan one movie, one movie folder, one series, one season or
// one file without walking the rest of the library. Every path is normalized onto
// the media root, mapped to the library that owns it, and every storage listing
// stays inside that scope, so an unrelated show is never even listed and never
// becomes a candidate for pruning.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/probe"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// ErrScanRunning is returned by ScanSyncOpts and ScanPaths while a full or
// targeted scan already holds the scanner. Callers use errors.Is to retry later
// instead of reporting a failure.
var ErrScanRunning = errors.New("scan already running")

// ScanResult summarizes exactly what one targeted scan changed.
type ScanResult struct {
	Paths           []string `json:"paths,omitempty"`
	ScannedFiles    int      `json:"scanned_files"`
	ProbedFiles     int      `json:"probed_files"`
	MetadataFetched int      `json:"metadata_fetched"`
	RemovedItems    int      `json:"removed_items"`
	AddedIDs        []string `json:"added_ids,omitempty"`
	UpdatedIDs      []string `json:"updated_ids,omitempty"`
	RemovedIDs      []string `json:"removed_ids,omitempty"`
	AddedTitles     []string `json:"added_titles,omitempty"`
	ElapsedMs       int64    `json:"elapsed_ms"`
}

// LibraryChangeFunc receives the item IDs a scan added, refreshed or pruned, so a
// web/API layer can invalidate only the affected rows.
type LibraryChangeFunc func(addedIDs, updatedIDs, removedIDs []string)

// ScanTarget is one validated path resolved onto the library that owns it.
type ScanTarget struct {
	Library store.Library
	// RelPath is the media-root-relative path, without leading or trailing slash.
	RelPath string
	// Sub is RelPath below the library prefix; empty means the library root.
	Sub string
}

// ScanPaths rescans only the given paths and synchronously returns what changed.
// A path may be a library root, a movie folder, a loose movie file, a series
// folder, a season folder or a single episode file.
func (sc *Scanner) ScanPaths(ctx context.Context, rawPaths []string, forceMetadata, forceReprobe bool) (*ScanResult, error) {
	targets, err := sc.ResolvePaths(rawPaths)
	if err != nil {
		return nil, err
	}
	if !sc.beginScan() {
		return nil, ErrScanRunning
	}
	return sc.runTargets(ctx, targets, forceMetadata, forceReprobe)
}

// TriggerPathsAsync validates every path first, then launches ScanPaths in a
// background goroutine. Invalid or unmapped paths fail here, before any work
// starts, and (false, nil) means another scan is already running.
func (sc *Scanner) TriggerPathsAsync(rawPaths []string, forceMetadata, forceReprobe bool) (bool, error) {
	targets, err := sc.ResolvePaths(rawPaths)
	if err != nil {
		return false, err
	}
	ctx, cancel, ok := sc.beginAsyncScan()
	if !ok {
		return false, nil
	}
	go func() {
		defer cancel()
		if _, err := sc.runTargets(ctx, targets, forceMetadata, forceReprobe); err != nil {
			log.Printf("[scanner] targeted scan error: %v", err)
		}
	}()
	return true, nil
}

// runTargets executes a targeted scan whose scan slot the caller already claimed.
func (sc *Scanner) runTargets(ctx context.Context, targets []ScanTarget, forceMetadata, forceReprobe bool) (*ScanResult, error) {
	start := time.Now()
	delta := &scanDelta{}
	res := &ScanResult{}

	var runErr error
	defer func() { sc.completeRun(runErr, delta, true) }()
	defer sc.flushUpcoming(delta)

	for _, t := range targets {
		if ctx.Err() != nil {
			runErr = ctx.Err()
			break
		}
		res.Paths = append(res.Paths, t.RelPath)
		sc.setPhase("scanning " + t.RelPath)
		if err := sc.scanTarget(ctx, t, forceMetadata, forceReprobe, delta); err != nil {
			log.Printf("[scanner] targeted scan %s: %v", t.RelPath, err)
			runErr = err
		}
	}

	status := sc.Status()
	res.ScannedFiles = status.ScannedFiles
	res.ProbedFiles = status.ProbedFiles
	res.MetadataFetched = status.MetadataFetched
	res.RemovedItems = status.RemovedItems
	res.AddedIDs = uniqueStrings(delta.addedIDs)
	res.UpdatedIDs = uniqueStrings(delta.updatedIDs)
	res.RemovedIDs = uniqueStrings(delta.removedIDs)
	res.AddedTitles = uniqueStrings(delta.addedTitles)
	res.ElapsedMs = time.Since(start).Milliseconds()
	return res, runErr
}

// scanTarget dispatches one resolved path to the narrowest scan that covers it.
func (sc *Scanner) scanTarget(ctx context.Context, t ScanTarget, forceMetadata, forceReprobe bool, delta *scanDelta) error {
	if t.Sub == "" {
		var (
			scanned *scanDelta
			err     error
		)
		if t.Library.CollectionType == "movies" {
			scanned, err = sc.scanMoviesLibrary(ctx, t.Library, forceMetadata, forceReprobe)
		} else {
			scanned, err = sc.scanShowsLibrary(ctx, t.Library, forceMetadata, forceReprobe)
		}
		delta.merge(scanned)
		return err
	}
	if t.Library.CollectionType == "movies" {
		return sc.scanMovieTarget(ctx, t, forceMetadata, forceReprobe, delta)
	}
	return sc.scanShowTarget(ctx, t, forceMetadata, forceReprobe, delta)
}

// scanMovieTarget handles a movie folder or loose movie file, pruning only the
// rows that belong to that one movie.
func (sc *Scanner) scanMovieTarget(ctx context.Context, t ScanTarget, forceMetadata, forceReprobe bool, delta *scanDelta) error {
	lib := t.Library
	segs := strings.Split(t.Sub, "/")
	topName := segs[0]
	topRel := joinRel(lib.Prefix, topName)

	all, err := sc.store.ListItemsByLibrary(lib.ID)
	if err != nil {
		return err
	}
	scoped := itemsUnderFolder(all, topRel)
	seen := make(map[string]bool)

	if len(segs) == 1 && probe.IsVideoFile(topName) {
		return sc.scanLooseMovie(ctx, lib, topName, all, scoped, seen, forceMetadata, forceReprobe, delta)
	}

	// A file or subfolder inside a movie folder targets the movie folder itself:
	// one listing is enough, no library root walk unless the listing is empty or fails.
	dir := storage.Entry{Name: topName, RelPath: topRel, IsDir: true}
	subEntries, listErr := sc.dav.ListDir(ctx, topRel)
	if listErr == nil {
		if len(subEntries) == 0 && len(scoped) > 0 {
			// ListDir returns (nil, nil) on missing directories and unmounted mounts
			// alike; prove the library root is populated before pruning watch history.
			if err := sc.confirmLibraryRootPopulated(ctx, lib, all); err != nil {
				return err
			}
		}
		if hasVideoFile(subEntries) {
			if mc := sc.buildMovieCandidateFrom(ctx, dir, subEntries, scoped, seen); mc != nil {
				sc.setPhase("metadata: " + mc.folderName)
				sc.persistMovie(ctx, lib, mc, scoped, seen, forceMetadata, forceReprobe, delta)
			}
		}
		sc.pruneScoped(scoped, seen, delta)
		return nil
	}

	// The folder did not answer. Only the library root can tell a deletion from an
	// outage, so it is consulted here and nowhere else.
	rootEntries, rootErr := sc.dav.ListDir(ctx, lib.Prefix)
	if rootErr != nil {
		return fmt.Errorf("list %s: %w", lib.Prefix, rootErr)
	}
	if len(rootEntries) == 0 && len(all) > 0 {
		return fmt.Errorf("list %s: storage returned 0 entries, refusing to prune %d items", lib.Prefix, len(all))
	}
	rootEntry := findEntry(rootEntries, topName)
	if rootEntry != nil && !rootEntry.IsDir {
		return sc.scanLooseMovie(ctx, lib, topName, all, scoped, seen, forceMetadata, forceReprobe, delta)
	}
	if rootEntry != nil {
		// The folder is still on disk: a transient failure must never prune.
		return fmt.Errorf("list %s: %w", topRel, listErr)
	}
	// Genuinely deleted: prune only this movie.
	sc.pruneScoped(scoped, seen, delta)
	return nil
}

// scanLooseMovie scans one video file sitting directly in the library root and
// prunes only its own row when the file is gone.
func (sc *Scanner) scanLooseMovie(ctx context.Context, lib store.Library, fileName string, all, scoped map[string]*store.Item, seen map[string]bool, forceMetadata, forceReprobe bool, delta *scanDelta) error {
	entries, err := sc.dav.ListDir(ctx, lib.Prefix)
	if err != nil {
		return fmt.Errorf("list %s: %w", lib.Prefix, err)
	}
	if len(entries) == 0 && len(all) > 0 {
		return fmt.Errorf("list %s: storage returned 0 entries, refusing to prune %d items", lib.Prefix, len(all))
	}

	var rootSubs []storage.Entry
	var video *storage.Entry
	for i := range entries {
		e := entries[i]
		if e.IsDir {
			continue
		}
		if _, ok := probe.SubtitleCodec(e.Name); ok {
			rootSubs = append(rootSubs, e)
		}
		if e.Name == fileName && probe.IsVideoFile(e.Name) && !isInlineTrailerName(e.Name) {
			video = &entries[i]
		}
	}

	if video != nil {
		mc := &movieCandidate{primary: *video, folderName: video.Name, subs: rootSubs}
		sc.setPhase("metadata: " + mc.folderName)
		sc.persistMovie(ctx, lib, mc, scoped, seen, forceMetadata, forceReprobe, delta)
	}
	sc.pruneScoped(scoped, seen, delta)
	return nil
}

// scanShowTarget picks the narrowest show-side scope: a single season when the
// series is already known, otherwise the whole series folder.
func (sc *Scanner) scanShowTarget(ctx context.Context, t ScanTarget, forceMetadata, forceReprobe bool, delta *scanDelta) error {
	lib := t.Library
	segs := strings.Split(t.Sub, "/")
	showName := segs[0]

	all, err := sc.store.ListItemsByLibrary(lib.ID)
	if err != nil {
		return err
	}

	seriesKey := joinRel(lib.Prefix, showName)
	seriesID := store.DeterministicID("series:" + seriesKey)
	if len(segs) >= 2 {
		_, isExtraFolder := seriesExtraFolderKind(segs[1])
		_, isNamedSeason := probe.ParseSeasonFolder(segs[1])
		// At depth 2, only an actual season folder name ("Season 01", "Specials")
		// enters the single-season fast path; show-root files like theme.mp3,
		// poster.jpg or tvshow.nfo rescan the single series instead.
		isSeasonFolder := (len(segs) >= 3 && !isExtraFolder && !isThemeMusicFolder(segs[1])) ||
			(len(segs) == 2 && isNamedSeason)
		if all[seriesID] != nil && isSeasonFolder {
			return sc.scanSeasonTarget(ctx, lib, showName, segs[1], all, forceMetadata, forceReprobe, delta)
		}
	}
	return sc.scanSeriesTarget(ctx, lib, showName, all, forceMetadata, forceReprobe, delta)
}

// scanSeasonTarget rescans one season folder of an existing series with a single
// listing: no library root walk, no other season, no other show.
func (sc *Scanner) scanSeasonTarget(ctx context.Context, lib store.Library, showName, seasonName string, all map[string]*store.Item, forceMetadata, forceReprobe bool, delta *scanDelta) error {
	seriesKey := joinRel(lib.Prefix, showName)
	seriesID := store.DeterministicID("series:" + seriesKey)
	seasonRel := joinRel(seriesKey, seasonName)
	sNum, ok := probe.ParseSeasonFolder(seasonName)
	if !ok {
		sNum = 1
	}
	seasonID := store.DeterministicID(fmt.Sprintf("season:%s:S%d", seriesKey, sNum))
	serItem := all[seriesID]
	scoped := seasonScope(all, seasonRel)

	entries, listErr := sc.dav.ListDir(ctx, seasonRel)
	if listErr != nil {
		// Walk up before pruning: an unreadable folder is not a deleted folder.
		showEntries, showErr := sc.dav.ListDir(ctx, seriesKey)
		if showErr != nil || findEntry(showEntries, seasonName) != nil {
			return fmt.Errorf("list %s: %w", seasonRel, listErr)
		}
		rootEntries, rootErr := sc.dav.ListDir(ctx, lib.Prefix)
		if rootErr != nil {
			return fmt.Errorf("list %s: %w", lib.Prefix, rootErr)
		}
		if len(rootEntries) == 0 && len(all) > 0 {
			return fmt.Errorf("list %s: storage returned 0 entries, refusing to prune %d items", lib.Prefix, len(all))
		}
		if findEntry(rootEntries, showName) == nil {
			// The whole show is gone, so only its subtree may be pruned.
			sc.pruneScoped(itemsUnderSeries(all, seriesID), map[string]bool{}, delta)
			return nil
		}
		// The season folder alone was deleted.
		sc.pruneScoped(scoped, map[string]bool{}, delta)
		sc.dropEmptySeason(lib.ID, seasonID, seasonRel, delta)
		delta.markUpcoming(serItem, nil)
		sc.dropEmptySeries(lib.ID, seriesID, delta)
		return nil
	}

	if len(entries) == 0 && len(scoped) > 0 {
		if err := sc.confirmLibraryRootPopulated(ctx, lib, all); err != nil {
			return err
		}
	}

	var subs []storage.Entry
	for _, se := range entries {
		if se.IsDir {
			continue
		}
		if _, ok := probe.SubtitleCodec(se.Name); ok {
			subs = append(subs, se)
		}
	}
	var localArt localFolderAssets
	var videos []discoveredVideo
	var extras []discoveredExtra
	for _, se := range entries {
		if se.IsDir {
			continue
		}
		if probe.IsVideoFile(se.Name) {
			if isInlineTrailerName(se.Name) {
				extras = append(extras, discoveredExtra{kind: "Trailer", entry: se})
			} else {
				videos = append(videos, discoveredVideo{entry: se, seasonNum: sNum, subs: subs})
			}
			continue
		}
		classifySeasonFolderAsset(se, sNum, &localArt)
	}

	seen := make(map[string]bool)
	seasonsSeen := map[int]string{}
	seriesHadNewEp := false

	for _, g := range groupEpisodeVideos(videos) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		sID, ok := seasonsSeen[g.seasonNum]
		if !ok {
			sID = sc.ensureSeason(ctx, lib, seriesKey, seriesID, g.seasonNum, g.files[0], all, localArt, forceMetadata, delta)
			seasonsSeen[g.seasonNum] = sID
		}
		seen[sID] = true

		epID := store.DeterministicID("episode:" + g.files[0].entry.RelPath)
		seen[epID] = true
		if sc.saveEpisode(ctx, lib, seriesID, sID, g, all, localArt, forceMetadata, forceReprobe, delta) {
			seriesHadNewEp = true
			delta.addedTitles = append(delta.addedTitles, fmt.Sprintf("%s S%02dE%02d", showName, g.seasonNum, g.episode))
		}
	}

	sc.persistLocalExtras(ctx, lib, seriesID, seriesID, extras, all, seen, forceReprobe, delta)

	// A new episode must bubble its series to the front of Latest.
	if seriesHadNewEp && serItem != nil {
		_ = sc.store.UpsertItem(serItem)
		delta.markUpdated(seriesID)
		sc.propagateParentalRating(serItem)
	}

	sc.pruneScoped(scoped, seen, delta)
	delta.markUpcoming(serItem, nil)

	if serItem != nil && (forceMetadata || !serItem.MetadataFetched || seriesHadNewEp) {
		sc.setPhase("metadata: " + serItem.Name)
		if remote := sc.applySeriesMetadata(ctx, lib, serItem, forceMetadata); remote != nil {
			delta.markUpcoming(serItem, remote)
		}
		delta.markUpdated(seriesID)
	}

	sc.dropEmptySeason(lib.ID, seasonID, seasonRel, delta)
	sc.dropEmptySeries(lib.ID, seriesID, delta)
	return nil
}

// scanSeriesTarget rescans one whole series folder: every season, episode,
// version, extra and local asset under it, and nothing else.
func (sc *Scanner) scanSeriesTarget(ctx context.Context, lib store.Library, showName string, all map[string]*store.Item, forceMetadata, forceReprobe bool, delta *scanDelta) error {
	seriesKey := joinRel(lib.Prefix, showName)
	seriesID := store.DeterministicID("series:" + seriesKey)
	showDir := storage.Entry{Name: showName, RelPath: seriesKey, IsDir: true}
	scoped := itemsUnderSeries(all, seriesID)
	seen := make(map[string]bool)

	children, listErr := sc.dav.ListDir(ctx, seriesKey)
	if listErr != nil {
		// Prove the deletion at the library root before pruning, so an offline NAS
		// cannot erase a show that is still on disk.
		rootEntries, rootErr := sc.dav.ListDir(ctx, lib.Prefix)
		if rootErr != nil {
			return fmt.Errorf("list %s: %w", lib.Prefix, rootErr)
		}
		if len(rootEntries) == 0 && len(all) > 0 {
			return fmt.Errorf("list %s: storage returned 0 entries, refusing to prune %d items", lib.Prefix, len(all))
		}
		if findEntry(rootEntries, showName) != nil {
			return fmt.Errorf("list %s: %w", seriesKey, listErr)
		}
		sc.pruneScoped(scoped, seen, delta)
		return nil
	}

	if len(children) == 0 && len(scoped) > 0 {
		if err := sc.confirmLibraryRootPopulated(ctx, lib, all); err != nil {
			return err
		}
	}

	out := sc.scanShowFolderChildren(ctx, lib, showDir, children, scoped, seen, forceMetadata, forceReprobe)
	delta.merge(out.delta)
	sc.pruneScoped(scoped, seen, delta)
	if out.err != nil {
		return out.err
	}
	if out.series == nil {
		return nil
	}
	delta.markUpcoming(out.series, nil)
	// A brand-new show or a new episode still needs metadata; an already enriched
	// and unchanged show does not, so re-running this stays cheap.
	if forceMetadata || !out.series.MetadataFetched || out.newEpisodes > 0 {
		sc.setPhase("metadata: " + out.series.Name)
		if remote := sc.applySeriesMetadata(ctx, lib, out.series, forceMetadata); remote != nil {
			delta.markUpcoming(out.series, remote)
		}
		delta.markUpdated(out.series.ID)
	}
	return nil
}

// dropEmptySeason deletes a Season row once no episode lives under it any more.
func (sc *Scanner) dropEmptySeason(libID, seasonID, seasonRel string, delta *scanDelta) {
	items, err := sc.store.ListItemsByLibrary(libID)
	if err != nil {
		return
	}
	if items[seasonID] == nil {
		return
	}
	for _, it := range items {
		if it.Kind != "Episode" {
			continue
		}
		if it.SeasonID == seasonID || inFolder(it.RelPath, seasonRel) {
			return
		}
	}
	sc.deleteScoped([]string{seasonID}, delta)
}

// dropEmptySeries deletes a Series row (and the extras it still owns) once it has
// neither a season nor an episode left, so a deleted season never leaves a shell.
func (sc *Scanner) dropEmptySeries(libID, seriesID string, delta *scanDelta) {
	items, err := sc.store.ListItemsByLibrary(libID)
	if err != nil {
		return
	}
	var ids []string
	for id, it := range items {
		if it.ID == seriesID {
			ids = append(ids, id)
			continue
		}
		if it.SeriesID != seriesID && it.ParentID != seriesID {
			continue
		}
		if it.Kind == "Season" || it.Kind == "Episode" {
			return
		}
		ids = append(ids, id)
	}
	sc.deleteScoped(ids, delta)
}

// ResolvePaths normalizes and validates every path, then maps each one onto the
// library that owns it. Duplicates and nested paths collapse to the widest
// scanned scope so a caller passing ten files of one series scans it once.
func (sc *Scanner) ResolvePaths(rawPaths []string) ([]ScanTarget, error) {
	if len(rawPaths) == 0 {
		return nil, errors.New("no paths given")
	}
	libs, err := sc.store.ListLibraries()
	if err != nil {
		return nil, err
	}
	if len(libs) == 0 {
		return nil, errors.New("no libraries configured")
	}

	targets := make([]ScanTarget, 0, len(rawPaths))
	seen := make(map[string]bool, len(rawPaths))
	for _, raw := range rawPaths {
		rel, err := sc.normalizePath(raw, libs)
		if err != nil {
			return nil, err
		}
		lib, sub, ok := matchLibrary(libs, rel)
		if !ok {
			return nil, fmt.Errorf("path %q is not inside any configured library", strings.TrimSpace(raw))
		}
		key := joinRel(lib.Prefix, sub)
		if seen[key] {
			continue
		}
		seen[key] = true
		targets = append(targets, ScanTarget{Library: lib, RelPath: key, Sub: sub})
	}
	return collapseTargets(targets), nil
}

// normalizePath turns any accepted spelling of a path into a clean
// media-root-relative path, rejecting anything that could escape the library.
func (sc *Scanner) normalizePath(raw string, libs []store.Library) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", errors.New("empty path")
	}
	p = strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", fmt.Errorf("path %q must not contain %q segments", strings.TrimSpace(raw), "..")
		}
	}
	p = path.Clean(p)

	if strings.HasPrefix(p, "/") {
		root := sc.getMediaRoot()
		if root != "" && !strings.HasPrefix(root, "/") {
			root = "/" + root
		}
		switch {
		case root != "" && p == root:
			return "", fmt.Errorf("path %q is the media root, not a library", strings.TrimSpace(raw))
		case root != "" && strings.HasPrefix(p, root+"/"):
			p = strings.TrimPrefix(p, root+"/")
		default:
			// An absolute path outside the configured root is only accepted when it
			// already names a library prefix once the leading slash is dropped.
			trimmed := strings.TrimPrefix(p, "/")
			if _, _, ok := matchLibrary(libs, trimmed); !ok {
				if root != "" {
					return "", fmt.Errorf("path %q is outside media root %q", strings.TrimSpace(raw), root)
				}
				return "", fmt.Errorf("path %q is not inside any configured library", strings.TrimSpace(raw))
			}
			p = trimmed
		}
	}

	p = strings.Trim(p, "/")
	if p == "" {
		return "", fmt.Errorf("path %q resolves to the media root", strings.TrimSpace(raw))
	}
	return p, nil
}

// matchLibrary finds the library owning rel, preferring the longest prefix so a
// nested "Shows/Anime" library wins over a plain "Shows" one. A case-insensitive
// hit is accepted and rewritten to the library's own spelling.
func matchLibrary(libs []store.Library, rel string) (store.Library, string, bool) {
	var (
		best    store.Library
		bestSub string
		bestLen = -1
		fold    store.Library
		foldSub string
		foldLen = -1
	)
	for _, lib := range libs {
		prefix := strings.Trim(strings.TrimSpace(lib.Prefix), "/")
		if prefix == "" {
			if bestLen < 0 {
				best, bestSub, bestLen = lib, rel, 0
			}
			continue
		}
		switch {
		case rel == prefix:
			if len(prefix) > bestLen {
				best, bestSub, bestLen = lib, "", len(prefix)
			}
		case strings.HasPrefix(rel, prefix+"/"):
			if len(prefix) > bestLen {
				best, bestSub, bestLen = lib, rel[len(prefix)+1:], len(prefix)
			}
		}
		if foldLen < len(prefix) && len(rel) >= len(prefix) && strings.EqualFold(rel[:len(prefix)], prefix) &&
			(len(rel) == len(prefix) || rel[len(prefix)] == '/') {
			fold, foldLen = lib, len(prefix)
			if len(rel) == len(prefix) {
				foldSub = ""
			} else {
				foldSub = rel[len(prefix)+1:]
			}
		}
	}
	if bestLen >= 0 {
		return best, bestSub, true
	}
	if foldLen >= 0 {
		return fold, foldSub, true
	}
	return store.Library{}, "", false
}

// collapseTargets drops any target already covered by a wider one.
func collapseTargets(targets []ScanTarget) []ScanTarget {
	sort.SliceStable(targets, func(i, j int) bool { return len(targets[i].RelPath) < len(targets[j].RelPath) })
	out := make([]ScanTarget, 0, len(targets))
	for _, t := range targets {
		covered := false
		for _, kept := range out {
			if inFolder(t.RelPath, kept.RelPath) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, t)
		}
	}
	return out
}

// itemsUnderFolder returns the rows a single movie scope owns: those living at or
// below folder plus the extras parented by them.
func itemsUnderFolder(all map[string]*store.Item, folder string) map[string]*store.Item {
	out := make(map[string]*store.Item)
	parents := make(map[string]bool)
	for id, it := range all {
		if inFolder(it.RelPath, folder) {
			out[id] = it
			parents[id] = true
		}
	}
	for id, it := range all {
		if parents[it.ParentID] {
			out[id] = it
		}
	}
	return out
}

// itemsUnderSeries returns a Series row plus every row hanging off it.
func itemsUnderSeries(all map[string]*store.Item, seriesID string) map[string]*store.Item {
	out := make(map[string]*store.Item)
	for id, it := range all {
		if it.ID == seriesID || it.SeriesID == seriesID || it.ParentID == seriesID {
			out[id] = it
		}
	}
	return out
}

// seasonScope returns the rows a single-season scan may prune: everything stored
// under that season folder. Rows are matched by path rather than season number so
// two folders that parse to the same number never steal episodes from each other,
// and the Season row itself is left to dropEmptySeason, which only removes it once
// no episode is left to live in it.
func seasonScope(all map[string]*store.Item, seasonRel string) map[string]*store.Item {
	out := make(map[string]*store.Item)
	for id, it := range all {
		if inFolder(it.RelPath, seasonRel) {
			out[id] = it
		}
	}
	return out
}

// joinRel concatenates two relative path segments with exactly one slash.
func joinRel(base, name string) string {
	base = strings.Trim(base, "/")
	name = strings.Trim(name, "/")
	switch {
	case base == "":
		return name
	case name == "":
		return base
	}
	return base + "/" + name
}

// inFolder reports whether rel is folder itself or lives below it.
func inFolder(rel, folder string) bool {
	if rel == "" || folder == "" {
		return false
	}
	return rel == folder || strings.HasPrefix(rel, folder+"/")
}

// findEntry returns the listing entry named name, case-sensitively.
func findEntry(entries []storage.Entry, name string) *storage.Entry {
	for i := range entries {
		if entries[i].Name == name {
			return &entries[i]
		}
	}
	return nil
}

// hasVideoFile reports whether a listing holds at least one playable video, using
// the same rules as the scanner (inline trailers are extras, not titles).
func hasVideoFile(entries []storage.Entry) bool {
	for _, e := range entries {
		if e.IsDir || !probe.IsVideoFile(e.Name) || isInlineTrailerName(e.Name) {
			continue
		}
		return true
	}
	return false
}

// confirmLibraryRootPopulated checks that the library root itself is readable
// and non-empty before an empty targeted listing is allowed to prune stored
// items. This matches the full scanner's offline/unmounted-share guard so an
// unmounted NAS returning (nil, nil) cannot cascade-delete user_data.
func (sc *Scanner) confirmLibraryRootPopulated(ctx context.Context, lib store.Library, all map[string]*store.Item) error {
	rootEntries, rootErr := sc.dav.ListDir(ctx, lib.Prefix)
	if rootErr != nil {
		return fmt.Errorf("list %s: %w", lib.Prefix, rootErr)
	}
	if len(rootEntries) == 0 && len(all) > 0 {
		return fmt.Errorf("list %s: storage returned 0 entries, refusing to prune %d items", lib.Prefix, len(all))
	}
	return nil
}

// uniqueStrings drops empty and repeated values while keeping the original order.
func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
