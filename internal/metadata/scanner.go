package metadata

import (
	"context"
	"fmt"
	"log"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andreisugu/tektifin/internal/probe"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// ScanStatus exposes current and last scan state for /admin and logs.
type ScanStatus struct {
	Running         bool      `json:"running"`
	Phase           string    `json:"phase"`
	StartedAt       time.Time `json:"started_at"`
	FinishedAt      time.Time `json:"finished_at"`
	ScannedFiles    int       `json:"scanned_files"`
	ProbedFiles     int       `json:"probed_files"`
	MetadataFetched int       `json:"metadata_fetched"`
	RemovedItems    int       `json:"removed_items"`
	LastError       string    `json:"last_error"`
}

// Scanner walks WebDAV libraries incrementally, probes new videos via Range,
// and enriches Series/Episodes/Movies via keyless APIs + optional TMDB.
type Scanner struct {
	store     *store.Store
	dav       storage.Backend
	fetcher   *Fetcher
	notifyFn  func(added []string)
	changeFn  LibraryChangeFunc
	mediaRoot string

	mu     sync.Mutex
	status ScanStatus
	cancel context.CancelFunc
}

// NewScanner constructs an incremental library scanner over any storage backend
// (WebDAV or LocalFS; *storage.Client satisfies storage.Backend unchanged).
func NewScanner(st *store.Store, dav storage.Backend, fetcher *Fetcher) *Scanner {
	return &Scanner{
		store:   st,
		dav:     dav,
		fetcher: fetcher,
	}
}

// SetNotifyFunc registers an optional callback invoked with newly discovered titles after an incremental scan.
func (sc *Scanner) SetNotifyFunc(fn func(added []string)) {
	sc.mu.Lock()
	sc.notifyFn = fn
	sc.mu.Unlock()
}

// SetChangeFunc registers an optional callback invoked with the item IDs a scan
// added, refreshed or pruned. It fires once per finished scan that changed rows.
func (sc *Scanner) SetChangeFunc(fn LibraryChangeFunc) {
	sc.mu.Lock()
	sc.changeFn = fn
	sc.mu.Unlock()
}

// SetMediaRoot records the local media_dir so absolute host paths handed to
// ScanPaths ("/mnt/media/Shows/Foo.mkv") collapse onto library-relative ones.
func (sc *Scanner) SetMediaRoot(root string) {
	root = strings.TrimSpace(root)
	root = strings.ReplaceAll(root, "\\", "/")
	if root = path.Clean(root); root == "." || root == "/" {
		root = ""
	}
	sc.mu.Lock()
	sc.mediaRoot = root
	sc.mu.Unlock()
}

func (sc *Scanner) getMediaRoot() string {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.mediaRoot
}

// Status returns a snapshot of current/last scan progress.
func (sc *Scanner) Status() ScanStatus {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.status
}

const asyncScanTimeout = 45 * time.Minute

// beginAsyncScan claims the scan slot and registers its cancellation handle in
// one critical section, so Cancel cannot miss a newly accepted asynchronous run.
func (sc *Scanner) beginAsyncScan() (context.Context, context.CancelFunc, bool) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if !sc.beginScanLocked() {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), asyncScanTimeout)
	sc.cancel = cancel
	return ctx, cancel, true
}

// Cancel requests cancellation of the active async scan. It returns false when
// no async scan is running; repeated calls while a scan finishes are harmless.
func (sc *Scanner) Cancel() bool {
	sc.mu.Lock()
	cancel := sc.cancel
	sc.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// TriggerAsync launches a scan in a background goroutine if none is already running.
func (sc *Scanner) TriggerAsync(forceMetadata bool) bool {
	return sc.TriggerAsyncOpts(forceMetadata, false)
}

// TriggerAsyncOpts launches a scan with optional forceMetadata and forceReprobe (e.g. MKV chapters backfill).
func (sc *Scanner) TriggerAsyncOpts(forceMetadata, forceReprobe bool) bool {
	ctx, cancel, ok := sc.beginAsyncScan()
	if !ok {
		return false
	}

	go func() {
		defer cancel()
		if err := sc.runLocked(ctx, forceMetadata, forceReprobe); err != nil {
			log.Printf("[scanner] error: %v", err)
		}
	}()
	return true
}

// ScanSync executes a full incremental scan synchronously (used by CLI `tekt scan`).
func (sc *Scanner) ScanSync(ctx context.Context, forceMetadata bool) error {
	return sc.ScanSyncOpts(ctx, forceMetadata, false)
}

// ScanSyncOpts executes a synchronous scan with optional forceMetadata and forceReprobe.
func (sc *Scanner) ScanSyncOpts(ctx context.Context, forceMetadata, forceReprobe bool) error {
	if !sc.beginScan() {
		return ErrScanRunning
	}
	return sc.runLocked(ctx, forceMetadata, forceReprobe)
}

// beginScan claims the single scan slot for synchronous work, resetting the
// per-run counters. It returns false when another scan already holds it.
func (sc *Scanner) beginScan() bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.cancel = nil
	return sc.beginScanLocked()
}

// beginScanLocked claims the scan slot while sc.mu is held.
func (sc *Scanner) beginScanLocked() bool {
	if sc.status.Running {
		return false
	}
	sc.status = ScanStatus{
		Running:   true,
		Phase:     "starting",
		StartedAt: time.Now().UTC(),
	}
	return true
}

// completeRun publishes the final status, the last-scan metadata and the change
// and notification callbacks. notify is false for a first scan of an empty
// library, where every title is "new" but nothing is worth announcing.
func (sc *Scanner) completeRun(runErr error, delta *scanDelta, notify bool) {
	sc.mu.Lock()
	sc.cancel = nil
	sc.status.Running = false
	sc.status.FinishedAt = time.Now().UTC()
	if runErr != nil {
		sc.status.LastError = runErr.Error()
		sc.status.Phase = "error"
	} else {
		sc.status.Phase = "idle"
	}
	summary := fmt.Sprintf("files=%d probed=%d meta=%d removed=%d",
		sc.status.ScannedFiles, sc.status.ProbedFiles, sc.status.MetadataFetched, sc.status.RemovedItems)
	changeFn := sc.changeFn
	notifyFn := sc.notifyFn
	sc.mu.Unlock()
	_ = sc.store.SetMeta("last_scan_at", time.Now().UTC().Format(time.RFC3339))
	_ = sc.store.SetMeta("last_scan_summary", summary)
	log.Printf("[scanner] finished: %s (err=%v)", summary, runErr)
	if delta == nil {
		return
	}
	if changeFn != nil && len(delta.addedIDs)+len(delta.updatedIDs)+len(delta.removedIDs) > 0 {
		changeFn(delta.addedIDs, delta.updatedIDs, delta.removedIDs)
	}
	if notify && len(delta.addedTitles) > 0 && notifyFn != nil {
		go notifyFn(delta.addedTitles)
	}
}

func (sc *Scanner) setPhase(phase string) {
	sc.mu.Lock()
	sc.status.Phase = phase
	sc.mu.Unlock()
}

func (sc *Scanner) runLocked(ctx context.Context, forceMetadata, forceReprobe bool) error {
	preCounts, _ := sc.store.GetCounts()
	wasEmpty := preCounts.SeriesCount == 0 && preCounts.MovieCount == 0
	delta := &scanDelta{}

	// One-time hearing-impaired backfill: a database migrated from a build
	// whose prober never persisted the subtitle HI flag gets exactly one
	// force-reprobe full scan so existing libraries learn the new field. The
	// meta_kv flag is marked done only when this pass completes without
	// error, so a failed or cancelled run retries on the next full scan.
	hiBackfill := false
	if !forceReprobe {
		if pending, err := sc.store.HearingImpairedReprobePending(); err == nil && pending {
			forceReprobe = true
			hiBackfill = true
		}
	}

	var runErr error
	defer func() {
		if hiBackfill && runErr == nil {
			_ = sc.store.MarkHearingImpairedReprobeDone()
		}
		sc.completeRun(runErr, delta, !wasEmpty)
	}()
	defer sc.flushUpcoming(delta)

	libs, err := sc.store.ListLibraries()
	if err != nil {
		runErr = err
		return err
	}

	for _, lib := range libs {
		if ctx.Err() != nil {
			runErr = ctx.Err()
			return runErr
		}
		sc.setPhase("scanning " + lib.Name)
		var scanned *scanDelta
		if lib.CollectionType == "movies" {
			scanned, err = sc.scanMoviesLibrary(ctx, lib, forceMetadata, forceReprobe)
		} else {
			scanned, err = sc.scanShowsLibrary(ctx, lib, forceMetadata, forceReprobe)
		}
		delta.merge(scanned)
		sc.flushUpcoming(delta)
		if err != nil {
			log.Printf("[scanner] library %s error: %v", lib.Name, err)
			runErr = err
		}
	}
	return runErr
}

type discoveredVideo struct {
	entry     storage.Entry
	seasonNum int
	subs      []storage.Entry
}

// preserveSeriesItems marks a Series row plus everything hanging off it as seen,
// so a transient storage error on one folder never makes the Series, its Seasons
// or its Episodes look deleted. DeleteItems also removes the item's user_data
// through ON DELETE CASCADE, so pruning on a timeout silently erases watch
// history for the whole show.
func preserveSeriesItems(existing map[string]*store.Item, seenIDs map[string]bool, seriesID string) {
	if seriesID == "" {
		return
	}
	for id, it := range existing {
		if it.ID == seriesID || it.SeriesID == seriesID || it.ParentID == seriesID {
			seenIDs[id] = true
		}
	}
}

// preserveUnderFolder marks every stored item living at or below folderRel, plus
// any row parented by one of them, as seen. Extras and theme songs are parented
// by the Movie/Series while their RelPath sits in the subfolder, so both rules
// are needed to keep a failed listing from pruning them.
func preserveUnderFolder(existing map[string]*store.Item, seenIDs map[string]bool, folderRel string) {
	if folderRel == "" {
		return
	}
	prefix := folderRel + "/"
	parents := make(map[string]bool)
	for id, it := range existing {
		if it.RelPath == folderRel || strings.HasPrefix(it.RelPath, prefix) {
			seenIDs[id] = true
			parents[id] = true
		}
	}
	if len(parents) == 0 {
		return
	}
	for id, it := range existing {
		if parents[it.ParentID] {
			seenIDs[id] = true
		}
	}
}

// scanDelta records the rows a scan added, refreshed and pruned, so change
// callbacks and ScanResult need no second diff of the whole library.
type scanDelta struct {
	addedTitles []string
	addedIDs    []string
	updatedIDs  []string
	removedIDs  []string
	upcoming    map[string]*upcomingRefresh
}

func (d *scanDelta) markAdded(id string) {
	if id != "" {
		d.addedIDs = append(d.addedIDs, id)
	}
}

func (d *scanDelta) markUpdated(id string) {
	if id != "" {
		d.updatedIDs = append(d.updatedIDs, id)
	}
}

func (d *scanDelta) markRemoved(id string) {
	if id != "" {
		d.removedIDs = append(d.removedIDs, id)
	}
}

func (d *scanDelta) merge(other *scanDelta) {
	if other == nil {
		return
	}
	d.addedTitles = append(d.addedTitles, other.addedTitles...)
	d.addedIDs = append(d.addedIDs, other.addedIDs...)
	d.updatedIDs = append(d.updatedIDs, other.updatedIDs...)
	d.removedIDs = append(d.removedIDs, other.removedIDs...)
	d.mergeUpcoming(other)
}

// pruneScoped deletes the rows of existing that the scan did not mark as seen.
// existing is the caller's scope: a full library scan passes every stored row, a
// targeted scan passes only the rows inside the scanned movie/series/season, so
// pruning can never reach an unrelated title.
func (sc *Scanner) pruneScoped(existing map[string]*store.Item, seenIDs map[string]bool, delta *scanDelta) {
	var staleIDs []string
	for id := range existing {
		if !seenIDs[id] {
			staleIDs = append(staleIDs, id)
		}
	}
	// Preserve watch progress, favorites, playlists, and collections when a
	// file was renamed, flattened, or upgraded in place during this scan.
	for _, oldID := range staleIDs {
		old := existing[oldID]
		if old == nil || (old.Kind != "Movie" && old.Kind != "Episode") {
			continue
		}
		if newID := sc.store.FindRenameTarget(old); newID != "" && seenIDs[newID] {
			if err := sc.store.MigrateItemUserData(oldID, newID); err != nil {
				log.Printf("[scanner] migrate user_data %s -> %s: %v", oldID, newID, err)
			}
		}
	}
	sc.deleteScoped(staleIDs, delta)
}

// deleteScoped removes rows from SQLite and records them for change callbacks.
func (sc *Scanner) deleteScoped(ids []string, delta *scanDelta) {
	if len(ids) == 0 {
		return
	}
	sort.Strings(ids)
	if err := sc.store.DeleteItems(ids); err != nil {
		log.Printf("[scanner] delete %d items: %v", len(ids), err)
		return
	}
	sc.mu.Lock()
	sc.status.RemovedItems += len(ids)
	sc.mu.Unlock()
	if delta == nil {
		return
	}
	for _, id := range ids {
		delta.markRemoved(id)
		delta.clearUpcoming(id)
	}
}

// showScanOutcome is what scanning one show folder changed. The caller owns the
// prune and the enrichment so a full scan and a targeted series scan share every
// per-folder rule and differ only in how much they list.
type showScanOutcome struct {
	series      *store.Item
	delta       *scanDelta
	enrich      bool
	newEpisodes int
	err         error
}

func (sc *Scanner) scanShowsLibrary(ctx context.Context, lib store.Library, forceMetadata, forceReprobe bool) (*scanDelta, error) {
	delta := &scanDelta{}
	existing, err := sc.store.ListItemsByLibrary(lib.ID)
	if err != nil {
		return nil, err
	}
	seenIDs := make(map[string]bool)

	showEntries, err := sc.dav.ListDir(ctx, lib.Prefix)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", lib.Prefix, err)
	}

	// An unmounted NAS or an offline WebDAV share lists as an empty root. Pruning
	// on that would delete the whole library and, through ON DELETE CASCADE, every
	// watch-history row with it.
	if len(showEntries) == 0 && len(existing) > 0 {
		log.Printf("[scanner] refusing to prune %d existing items in %s: storage root returned 0 entries", len(existing), lib.Prefix)
		return delta, nil
	}

	var seriesToEnrich []*store.Item
	var seriesToRefresh []*store.Item
	for _, showDir := range showEntries {
		if !showDir.IsDir {
			continue
		}
		if ctx.Err() != nil {
			return delta, ctx.Err()
		}
		out := sc.scanShowFolder(ctx, lib, showDir, existing, seenIDs, forceMetadata, forceReprobe)
		delta.merge(out.delta)
		if out.err != nil {
			return delta, out.err
		}
		if out.series != nil {
			seriesToRefresh = append(seriesToRefresh, out.series)
			if out.enrich {
				seriesToEnrich = append(seriesToEnrich, out.series)
			}
		}
	}

	sc.pruneScoped(existing, seenIDs, delta)

	for _, ser := range seriesToRefresh {
		delta.markUpcoming(ser, nil)
	}
	for _, ser := range seriesToEnrich {
		if ctx.Err() != nil {
			return delta, ctx.Err()
		}
		sc.setPhase("metadata: " + ser.Name)
		if remote := sc.applySeriesMetadata(ctx, lib, ser, forceMetadata); remote != nil {
			delta.markUpcoming(ser, remote)
		}
		delta.markUpdated(ser.ID)
	}

	return delta, nil
}

// scanShowFolder lists one show folder and scans it. A listing failure keeps the
// whole subtree: a NAS/WebDAV timeout must not look like "the show was deleted
// from disk", or the prune below cascades into the user_data of every episode.
func (sc *Scanner) scanShowFolder(ctx context.Context, lib store.Library, showDir storage.Entry, existing map[string]*store.Item, seenIDs map[string]bool, forceMetadata, forceReprobe bool) showScanOutcome {
	seriesID := store.DeterministicID("series:" + lib.Prefix + "/" + showDir.Name)
	children, err := sc.dav.ListDir(ctx, showDir.RelPath)
	if err != nil {
		log.Printf("[scanner] skip %s: %v", showDir.RelPath, err)
		preserveSeriesItems(existing, seenIDs, seriesID)
		return showScanOutcome{delta: &scanDelta{}}
	}
	return sc.scanShowFolderChildren(ctx, lib, showDir, children, existing, seenIDs, forceMetadata, forceReprobe)
}

// scanShowFolderChildren scans exactly one show folder from an already fetched
// listing: its seasons, episodes, multi-versions, extras, local art/NFO and
// sidecar metadata. Every path it lists lives under showDir, so scanning one
// series never reads a sibling show.
func (sc *Scanner) scanShowFolderChildren(ctx context.Context, lib store.Library, showDir storage.Entry, children []storage.Entry, existing map[string]*store.Item, seenIDs map[string]bool, forceMetadata, forceReprobe bool) showScanOutcome {
	out := showScanOutcome{delta: &scanDelta{}}

	seriesKey := lib.Prefix + "/" + showDir.Name
	seriesID := store.DeterministicID("series:" + seriesKey)

	var videos []discoveredVideo
	var rootFiles []storage.Entry
	var rootSubs []storage.Entry
	var localArt localFolderAssets
	var extras []discoveredExtra

	for _, ch := range children {
		if ch.IsDir {
			// Trailers/Featurettes/... hang off the Series, never off a Season, so they
			// are collected before season parsing. Specials/OVA/Extras deliberately stay
			// out of this set: for a show they still map to Season 0.
			if kind, ok := seriesExtraFolderKind(ch.Name); ok {
				found, ferr := sc.discoverFolderExtras(ctx, ch, kind)
				if ferr != nil {
					preserveUnderFolder(existing, seenIDs, ch.RelPath)
					continue
				}
				extras = append(extras, found...)
				continue
			}
			if isThemeMusicFolder(ch.Name) {
				found, ferr := sc.discoverThemeFolder(ctx, ch)
				if ferr != nil {
					preserveUnderFolder(existing, seenIDs, ch.RelPath)
					continue
				}
				extras = append(extras, found...)
				continue
			}
			sNum, ok := probe.ParseSeasonFolder(ch.Name)
			if !ok {
				sNum = 1
			}
			subEntries, err := sc.dav.ListDir(ctx, ch.RelPath)
			if err != nil {
				// Keep the season and its episodes: an unreadable folder is not
				// an empty folder.
				log.Printf("[scanner] skip %s: %v", ch.RelPath, err)
				seasonID := store.DeterministicID(fmt.Sprintf("season:%s:S%d", seriesKey, sNum))
				seenIDs[seriesID] = true
				seenIDs[seasonID] = true
				prefix := ch.RelPath + "/"
				for id, it := range existing {
					if it.SeriesID != seriesID && it.ID != seriesID && it.ParentID != seriesID {
						continue
					}
					if it.SeasonNum == sNum || it.ParentID == seasonID || it.ID == seasonID || strings.HasPrefix(it.RelPath, prefix) {
						seenIDs[id] = true
					}
				}
				continue
			}
			var dirSubs []storage.Entry
			for _, se := range subEntries {
				if !se.IsDir {
					if _, ok := probe.SubtitleCodec(se.Name); ok {
						dirSubs = append(dirSubs, se)
					}
				}
			}
			for _, se := range subEntries {
				if se.IsDir {
					continue
				}
				if probe.IsVideoFile(se.Name) {
					if isInlineTrailerName(se.Name) {
						extras = append(extras, discoveredExtra{kind: "Trailer", entry: se})
					} else {
						videos = append(videos, discoveredVideo{entry: se, seasonNum: sNum, subs: dirSubs})
					}
					continue
				}
				classifySeasonFolderAsset(se, sNum, &localArt)
			}
		} else {
			classifyLocalAsset(ch, &localArt)
			switch {
			case isThemeSongName(ch.Name):
				extras = append(extras, discoveredExtra{kind: "ThemeSong", entry: ch})
			case probe.IsVideoFile(ch.Name):
				if isInlineTrailerName(ch.Name) {
					extras = append(extras, discoveredExtra{kind: "Trailer", entry: ch})
				} else {
					rootFiles = append(rootFiles, ch)
				}
			default:
				if _, ok := probe.SubtitleCodec(ch.Name); ok {
					rootSubs = append(rootSubs, ch)
				}
			}
		}
	}
	for _, rf := range rootFiles {
		videos = append(videos, discoveredVideo{entry: rf, seasonNum: 1, subs: rootSubs})
	}

	if len(videos) == 0 {
		return out
	}

	seenIDs[seriesID] = true
	serItem := existing[seriesID]
	seriesExisted := serItem != nil
	seriesHadNewEp := false
	if serItem == nil {
		serItem = &store.Item{
			ID:          seriesID,
			LibraryID:   lib.ID,
			ParentID:    lib.ID,
			Kind:        "Series",
			Name:        showDir.Name,
			SortName:    store.SortName(showDir.Name),
			RelPath:     showDir.RelPath,
			ProviderIDs: map[string]string{},
			CreatedAt:   unixOrNow(showDir.ModTime),
		}
		if err := sc.store.UpsertItem(serItem); err != nil {
			log.Printf("[scanner] upsert series %s: %v", showDir.Name, err)
			return out
		}
		out.delta.markAdded(seriesID)
	}
	out.series = serItem

	// Videos sharing (season, episode, episode-range) are the same episode in
	// different cuts/qualities: the largest file stays the playable Episode and the
	// rest become MediaVersions, exactly like multi-version movie folders.
	seasonsSeen := map[int]string{}
	for _, g := range groupEpisodeVideos(videos) {
		if ctx.Err() != nil {
			out.err = ctx.Err()
			return out
		}
		sNum := g.seasonNum
		seasonID, ok := seasonsSeen[sNum]
		if !ok {
			seasonID = sc.ensureSeason(ctx, lib, seriesKey, seriesID, sNum, g.files[0], existing, localArt, forceMetadata, out.delta)
			seasonsSeen[sNum] = seasonID
		}
		seenIDs[seasonID] = true

		epID := store.DeterministicID("episode:" + g.files[0].entry.RelPath)
		seenIDs[epID] = true

		if sc.saveEpisode(ctx, lib, seriesID, seasonID, g, existing, localArt, forceMetadata, forceReprobe, out.delta) {
			seriesHadNewEp = true
			out.newEpisodes++
			out.delta.addedTitles = append(out.delta.addedTitles, fmt.Sprintf("%s S%02dE%02d", showDir.Name, sNum, g.episode))
		}
	}

	sc.persistLocalExtras(ctx, lib, seriesID, seriesID, extras, existing, seenIDs, forceReprobe, out.delta)

	// Apply local custom folder art & tvshow.nfo overrides immediately if present!
	sc.applyLocalFolderAssets(ctx, serItem, localArt, forceMetadata)
	// tvshow.nfo carries <mpaa>; raise the parental LEVEL of the already-cached
	// unrated seasons and episodes so the parental cap gates them. The rating
	// string itself is direct-only (official probe Q1) and is never copied down;
	// episodes read their own episode NFO mpaa in saveEpisode instead.
	sc.propagateParentalRating(serItem)

	// A newly discovered episode must bubble its Series to the front of Latest /
	// DateLastContentAdded, so bump the Series updated_at (UpsertItem stamps it).
	if seriesHadNewEp && seriesExisted {
		_ = sc.store.UpsertItem(serItem)
		out.delta.markUpdated(seriesID)
	}

	out.enrich = forceMetadata || !serItem.MetadataFetched || serItem.PrimaryImageTag == ""
	return out
}

// episodeGroup is one playable episode plus every alternate cut/quality of it.
type episodeGroup struct {
	seasonNum  int
	episode    int
	episodeEnd int
	files      []discoveredVideo
}

// groupEpisodeVideos collapses videos sharing (season, episode, episode-range) and
// sorts the groups into natural season/episode order.
func groupEpisodeVideos(videos []discoveredVideo) []*episodeGroup {
	var groups []*episodeGroup
	groupByKey := make(map[string]*episodeGroup)
	for _, dv := range videos {
		epInfo := probe.ParseEpisodeFilename(dv.entry.Name, dv.seasonNum)
		sNum := epInfo.Season
		if sNum < 0 {
			sNum = 1
		}
		// Unnumbered videos (specials/OVAs with no SxxExx) are keyed by path so
		// several distinct unnumbered specials never collapse into one episode.
		key := fmt.Sprintf("u|%d|%s", sNum, dv.entry.RelPath)
		if epInfo.Episode > 0 {
			key = fmt.Sprintf("e|%d|%d|%d", sNum, epInfo.Episode, epInfo.EpisodeEnd)
		}
		g, ok := groupByKey[key]
		if !ok {
			g = &episodeGroup{seasonNum: sNum, episode: epInfo.Episode, episodeEnd: epInfo.EpisodeEnd}
			groupByKey[key] = g
			groups = append(groups, g)
		}
		g.files = append(g.files, dv)
	}
	for _, g := range groups {
		sort.Slice(g.files, func(i, j int) bool {
			if g.files[i].entry.Size != g.files[j].entry.Size {
				return g.files[i].entry.Size > g.files[j].entry.Size
			}
			return g.files[i].entry.RelPath < g.files[j].entry.RelPath
		})
	}
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if a.seasonNum != b.seasonNum {
			return a.seasonNum < b.seasonNum
		}
		if a.episode != b.episode {
			return a.episode < b.episode
		}
		if a.episodeEnd != b.episodeEnd {
			return a.episodeEnd < b.episodeEnd
		}
		return a.files[0].entry.RelPath < b.files[0].entry.RelPath
	})
	return groups
}

// ensureSeason upserts the Season row for sNum when it is missing and applies any
// locally stored season poster, returning the season ID.
func (sc *Scanner) ensureSeason(ctx context.Context, lib store.Library, seriesKey, seriesID string, sNum int, primary discoveredVideo, existing map[string]*store.Item, art localFolderAssets, forceMetadata bool, delta *scanDelta) string {
	seasonID := store.DeterministicID(fmt.Sprintf("season:%s:S%d", seriesKey, sNum))
	seaItem := existing[seasonID]
	if seaItem == nil {
		seasonName := fmt.Sprintf("Season %d", sNum)
		if sNum == 0 {
			seasonName = "Specials"
		}
		seaItem = &store.Item{
			ID:          seasonID,
			LibraryID:   lib.ID,
			ParentID:    seriesID,
			SeriesID:    seriesID,
			Kind:        "Season",
			Name:        seasonName,
			SortName:    fmt.Sprintf("season %03d", sNum),
			SeasonNum:   sNum,
			ProviderIDs: map[string]string{},
			CreatedAt:   unixOrNow(primary.entry.ModTime),
		}
		if err := sc.store.UpsertItem(seaItem); err == nil {
			delta.markAdded(seasonID)
		}
	}
	sc.applyLocalSeasonPoster(ctx, seaItem, sNum, art, forceMetadata)
	return seasonID
}

// saveEpisode stores one episode group, probing only when the file changed or a
// re-probe was requested, and reports whether the row is brand new.
func (sc *Scanner) saveEpisode(ctx context.Context, lib store.Library, seriesID, seasonID string, g *episodeGroup, existing map[string]*store.Item, art localFolderAssets, forceMetadata, forceReprobe bool, delta *scanDelta) bool {
	sNum := g.seasonNum
	primary := g.files[0]
	others := g.files[1:]

	epID := store.DeterministicID("episode:" + primary.entry.RelPath)

	sc.mu.Lock()
	sc.status.ScannedFiles += 1 + len(others)
	sc.mu.Unlock()

	mtime := primary.entry.ModTime.Unix()
	prev := existing[epID]
	needsProbe := forceReprobe || prev == nil || !prev.Probed || prev.SizeBytes != primary.entry.Size ||
		(mtime > 0 && prev.MtimeUnix != mtime) || versionsDiffer(prev, others)

	isNew := prev == nil
	epItem := prev
	if epItem == nil {
		epInfo := probe.ParseEpisodeFilename(primary.entry.Name, primary.seasonNum)
		epItem = &store.Item{
			ID:            epID,
			LibraryID:     lib.ID,
			ParentID:      seasonID,
			SeriesID:      seriesID,
			SeasonID:      seasonID,
			Kind:          "Episode",
			Name:          epInfo.Title,
			SortName:      fmt.Sprintf("s%02de%04d", sNum, g.episode),
			RelPath:       primary.entry.RelPath,
			SizeBytes:     primary.entry.Size,
			MtimeUnix:     mtime,
			SeasonNum:     sNum,
			EpisodeNum:    g.episode,
			EpisodeEndNum: g.episodeEnd,
			Container:     strings.ToLower(strings.TrimPrefix(path.Ext(primary.entry.Name), ".")),
			ProviderIDs:   map[string]string{},
			CreatedAt:     unixOrNow(primary.entry.ModTime),
		}
	} else {
		epItem.SizeBytes = primary.entry.Size
		epItem.MtimeUnix = mtime
		epItem.SeasonID = seasonID
		epItem.ParentID = seasonID
		epItem.SeasonNum = sNum
		epItem.EpisodeNum = g.episode
		epItem.EpisodeEndNum = g.episodeEnd
	}

	if needsProbe {
		res, err := probe.Probe(ctx, sc.dav, primary.entry.RelPath, primary.entry.Size)
		if err != nil {
			log.Printf("[probe] %s: %v", primary.entry.RelPath, err)
			epItem.Probed = true
		} else {
			epItem.Probed = true
			if res.Container != "" {
				epItem.Container = res.Container
			}
			if res.RuntimeTicks > 0 {
				epItem.RuntimeTicks = res.RuntimeTicks
			}
			if len(res.Chapters) > 0 {
				epItem.Chapters = res.Chapters
			}
			if len(res.Segments) > 0 {
				epItem.Segments = res.Segments
				epItem.SegmentsFetched = true
			}
			streams := attachSidecarSubs(primary.entry.Name, primary.subs, res.Streams)
			_ = sc.store.UpsertItem(epItem)
			_ = sc.store.ReplaceMediaStreams(epItem.ID, streams)
		}

		var versions []store.MediaVersion
		for _, alt := range others {
			mv := store.MediaVersion{
				ID:        store.DeterministicID("version:" + alt.entry.RelPath),
				Name:      strings.TrimSuffix(alt.entry.Name, path.Ext(alt.entry.Name)),
				RelPath:   alt.entry.RelPath,
				SizeBytes: alt.entry.Size,
				MtimeUnix: alt.entry.ModTime.Unix(),
				Container: strings.ToLower(strings.TrimPrefix(path.Ext(alt.entry.Name), ".")),
			}
			if vres, verr := probe.Probe(ctx, sc.dav, alt.entry.RelPath, alt.entry.Size); verr == nil && vres != nil {
				if vres.Container != "" {
					mv.Container = vres.Container
				}
				mv.RuntimeTicks = vres.RuntimeTicks
				mv.Streams = attachSidecarSubs(alt.entry.Name, alt.subs, vres.Streams)
			}
			versions = append(versions, mv)
		}
		epItem.Versions = versions
		sc.mu.Lock()
		sc.status.ProbedFiles += 1 + len(others)
		sc.mu.Unlock()

		if isNew {
			delta.markAdded(epID)
		} else {
			delta.markUpdated(epID)
		}
	}
	// Local <stem>.nfo and <stem>-thumb.jpg sidecars win over remote metadata.
	sc.applyLocalEpisodeSidecars(ctx, epItem, primary.entry.Name, art, forceMetadata)
	_ = sc.store.UpsertItem(epItem)
	return isNew
}

// applySeriesMetadata fetches a show's remote metadata plus its season poster URLs,
// episode titles/synopses/thumbnails and upcoming schedule. A failed lookup still
// stamps MetadataFetched so the next scan does not retry the same dead name.
func (sc *Scanner) applySeriesMetadata(ctx context.Context, lib store.Library, ser *store.Item, forceMetadata bool) []store.UpcomingEpisode {
	meta, err := sc.fetcher.FetchSeries(ctx, ser.Name, lib.IsAnime)
	if err != nil {
		log.Printf("[metadata] %s: %v", ser.Name, err)
		ser.MetadataFetched = true
		_ = sc.store.UpsertItem(ser)
		return nil
	}

	if meta.Overview != "" {
		ser.Overview = meta.Overview
	}
	if meta.OriginalName != "" {
		ser.OriginalTitle = meta.OriginalName
	}
	if meta.Year > 0 {
		ser.Year = meta.Year
	}
	if meta.PremiereDate != "" {
		ser.PremiereDate = meta.PremiereDate
	}
	if len(meta.Genres) > 0 {
		ser.Genres = meta.Genres
	}
	if len(meta.Studios) > 0 {
		ser.Studios = meta.Studios
	}
	if len(meta.People) > 0 {
		ser.People = meta.People
	}
	if meta.Rating > 0 {
		ser.Rating = meta.Rating
	}
	if meta.Status != "" {
		ser.Status = meta.Status
	}
	if meta.OfficialRating != "" && ser.OfficialRating == "" {
		ser.OfficialRating = meta.OfficialRating
	}
	if len(meta.Tags) > 0 && len(ser.Tags) == 0 {
		ser.Tags = meta.Tags
	}
	for k, v := range meta.ProviderIDs {
		ser.ProviderIDs[k] = v
	}
	if meta.PosterURL != "" && (forceMetadata || ser.PrimaryImageTag == "") {
		if tag, bh, width, height, err := sc.fetcher.CacheImage(ctx, ser.ID, "Primary", meta.PosterURL); err == nil && tag != "" {
			ser.PrimaryImageTag = tag
			ser.PrimaryImageWidth = width
			ser.PrimaryImageHeight = height
			if bh != "" {
				ser.PrimaryBlurHash = bh
			}
		}
	}
	if meta.BackdropURL != "" && (forceMetadata || ser.BackdropImageTag == "") {
		if tag, bh, width, height, err := sc.fetcher.CacheImage(ctx, ser.ID, "Backdrop", meta.BackdropURL); err == nil && tag != "" {
			ser.BackdropImageTag = tag
			ser.BackdropImageWidth = width
			ser.BackdropImageHeight = height
			if bh != "" {
				ser.BackdropBlurHash = bh
			}
		}
	}
	if meta.LogoURL != "" && (forceMetadata || ser.LogoImageTag == "") {
		if tag, _, _, _, err := sc.fetcher.CacheImage(ctx, ser.ID, "Logo", meta.LogoURL); err == nil && tag != "" {
			ser.LogoImageTag = tag
		}
	}
	ser.MetadataFetched = true
	_ = sc.store.UpsertItem(ser)
	sc.propagateParentalRating(ser)

	// Store lazy Season poster URLs for distinct per-season art on demand
	if len(meta.SeasonPosters) > 0 {
		seas, _, err := sc.store.QueryItems(store.ItemFilter{
			SeriesID:     ser.ID,
			IncludeKinds: []string{"Season"},
			Limit:        100,
		})
		if err == nil {
			for _, sea := range seas {
				if pu := meta.SeasonPosters[sea.SeasonNum]; pu != "" && sea.ThumbURL == "" {
					sea.ThumbURL = pu
					_ = sc.store.UpsertItem(sea)
				}
			}
		}
	}

	// Store episode titles, synopses, airdates, AND lazy thumbnail URLs (zero upfront download!).
	// Page in blocks of 500 so 1000+ episode anime/long-runners get full metadata.
	if len(meta.Episodes) > 0 {
		const episodePageSize = 500
		offset := 0
		for {
			eps, total, err := sc.store.QueryItems(store.ItemFilter{
				SeriesID:     ser.ID,
				IncludeKinds: []string{"Episode"},
				StartIndex:   offset,
				Limit:        episodePageSize,
			})
			if err != nil || len(eps) == 0 {
				break
			}
			for _, ep := range eps {
				key := fmt.Sprintf("S%dE%d", ep.SeasonNum, ep.EpisodeNum)
				em, ok := meta.Episodes[key]
				if !ok {
					continue
				}
				changed := false
				if em.Title != "" && (strings.HasPrefix(ep.Name, "Episode ") || ep.Name == "") {
					ep.Name = em.Title
					changed = true
				}
				if em.Overview != "" && ep.Overview == "" {
					ep.Overview = em.Overview
					changed = true
				}
				if em.PremiereDate != "" && ep.PremiereDate == "" {
					ep.PremiereDate = em.PremiereDate
					changed = true
				}
				if em.RuntimeMin > 0 && ep.RuntimeTicks == 0 {
					ep.RuntimeTicks = int64(em.RuntimeMin) * 60 * 10_000_000
					changed = true
				}
				if em.ThumbURL != "" && ep.ThumbURL == "" {
					ep.ThumbURL = em.ThumbURL
					changed = true
				}
				if em.Rating > 0 && (forceMetadata || ep.Rating == 0) {
					ep.Rating = em.Rating
					changed = true
				}
				if changed {
					ep.MetadataFetched = true
					_ = sc.store.UpsertItem(ep)
				}
			}
			offset += len(eps)
			if offset >= total || len(eps) < episodePageSize {
				break
			}
		}
	}

	sc.mu.Lock()
	sc.status.MetadataFetched++
	sc.mu.Unlock()
	if len(meta.Upcoming) > 0 {
		return meta.Upcoming
	}
	return nil
}

// movieCandidate is one movie folder (or loose movie file) whose videos,
// multi-versions, extras and local assets are ready to be stored.
type movieCandidate struct {
	primary     storage.Entry
	extras      []storage.Entry // Multi-version grouping
	localExtras []discoveredExtra
	folderName  string
	subs        []storage.Entry
	nfoPath     string
	localArt    localFolderAssets
}

func (sc *Scanner) scanMoviesLibrary(ctx context.Context, lib store.Library, forceMetadata, forceReprobe bool) (*scanDelta, error) {
	delta := &scanDelta{}
	existing, err := sc.store.ListItemsByLibrary(lib.ID)
	if err != nil {
		return nil, err
	}
	seenIDs := make(map[string]bool)

	entries, err := sc.dav.ListDir(ctx, lib.Prefix)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", lib.Prefix, err)
	}

	// An unmounted NAS or an offline WebDAV share lists as an empty root. Pruning
	// on that would delete the whole library and, through ON DELETE CASCADE, every
	// watch-history row with it.
	if len(entries) == 0 && len(existing) > 0 {
		log.Printf("[scanner] refusing to prune %d existing items in %s: storage root returned 0 entries", len(existing), lib.Prefix)
		return delta, nil
	}

	var rootSubs []storage.Entry
	for _, e := range entries {
		if !e.IsDir {
			if _, ok := probe.SubtitleCodec(e.Name); ok {
				rootSubs = append(rootSubs, e)
			}
		}
	}

	var cands []movieCandidate
	for _, e := range entries {
		if e.IsDir {
			mc, berr := sc.buildMovieCandidate(ctx, e, existing, seenIDs)
			if berr != nil {
				continue
			}
			if mc != nil {
				cands = append(cands, *mc)
			}
			continue
		}
		if probe.IsVideoFile(e.Name) {
			if isInlineTrailerName(e.Name) {
				continue
			}
			cands = append(cands, movieCandidate{primary: e, folderName: e.Name, subs: rootSubs})
		}
	}

	for i := range cands {
		if ctx.Err() != nil {
			return delta, ctx.Err()
		}
		sc.persistMovie(ctx, lib, &cands[i], existing, seenIDs, forceMetadata, forceReprobe, delta)
	}

	sc.pruneScoped(existing, seenIDs, delta)
	return delta, nil
}

// buildMovieCandidate lists one movie folder and groups its video files, extras,
// subtitles, .nfo and local artwork. A nil candidate with a nil error means the
// folder holds no playable video; a listing failure keeps the stored rows.
func (sc *Scanner) buildMovieCandidate(ctx context.Context, dir storage.Entry, existing map[string]*store.Item, seenIDs map[string]bool) (*movieCandidate, error) {
	subEntries, err := sc.dav.ListDir(ctx, dir.RelPath)
	if err != nil {
		// Transient failure, not a removal: keep the movie row and every
		// extra filed under this folder so the prune cannot cascade into
		// user_data.
		log.Printf("[scanner] skip %s: %v", dir.RelPath, err)
		preserveUnderFolder(existing, seenIDs, dir.RelPath)
		return nil, err
	}
	return sc.buildMovieCandidateFrom(ctx, dir, subEntries, existing, seenIDs), nil
}

// buildMovieCandidateFrom groups an already fetched movie folder listing.
func (sc *Scanner) buildMovieCandidateFrom(ctx context.Context, dir storage.Entry, subEntries []storage.Entry, existing map[string]*store.Item, seenIDs map[string]bool) *movieCandidate {
	var subs []storage.Entry
	var nfoPath string
	var vids []storage.Entry
	var lArt localFolderAssets
	var lExtras []discoveredExtra
	var nestedDirs []storage.Entry
	collectFile := func(se storage.Entry) {
		classifyLocalAsset(se, &lArt)
		switch {
		case isThemeSongName(se.Name):
			lExtras = append(lExtras, discoveredExtra{kind: "ThemeSong", entry: se})
		case probe.IsVideoFile(se.Name):
			// "Dune (2021)-trailer.mkv" is a trailer, never an alternate movie version.
			if isInlineTrailerName(se.Name) {
				lExtras = append(lExtras, discoveredExtra{kind: "Trailer", entry: se})
			} else {
				vids = append(vids, se)
			}
		default:
			if _, ok := probe.SubtitleCodec(se.Name); ok {
				subs = append(subs, se)
			} else if strings.EqualFold(path.Ext(se.Name), ".nfo") && nfoPath == "" {
				nfoPath = se.RelPath
			}
		}
	}
	for _, se := range subEntries {
		if se.IsDir {
			if kind, ok := movieExtraFolderKind(se.Name); ok {
				found, ferr := sc.discoverFolderExtras(ctx, se, kind)
				if ferr != nil {
					preserveUnderFolder(existing, seenIDs, se.RelPath)
					continue
				}
				lExtras = append(lExtras, found...)
			} else if isThemeMusicFolder(se.Name) {
				found, ferr := sc.discoverThemeFolder(ctx, se)
				if ferr != nil {
					preserveUnderFolder(existing, seenIDs, se.RelPath)
					continue
				}
				lExtras = append(lExtras, found...)
			} else if isSubtitleFolder(se.Name) {
				if subDirEntries, serr := sc.dav.ListDir(ctx, se.RelPath); serr == nil {
					for _, sde := range subDirEntries {
						if !sde.IsDir {
							if _, ok := probe.SubtitleCodec(sde.Name); ok {
								subs = append(subs, sde)
							}
						}
					}
				}
			} else if isNestedReleaseDir(se.Name) {
				nestedDirs = append(nestedDirs, se)
			}
			continue
		}
		collectFile(se)
	}
	// If no video sits directly inside Movies/<Movie>/, descend one level into
	// nested release folders (e.g. Movies/The Avengers (2012)/The.Avengers.2012.1080p.../).
	// Flat movie folders pay zero extra ListDir calls.
	if len(vids) == 0 && len(nestedDirs) > 0 {
		for _, nd := range nestedDirs {
			nestedEntries, nerr := sc.dav.ListDir(ctx, nd.RelPath)
			if nerr != nil {
				log.Printf("[scanner] skip nested movie dir %s: %v", nd.RelPath, nerr)
				preserveUnderFolder(existing, seenIDs, nd.RelPath)
				continue
			}
			for _, ne := range nestedEntries {
				if ne.IsDir {
					if isSubtitleFolder(ne.Name) {
						if subDirEntries, serr := sc.dav.ListDir(ctx, ne.RelPath); serr == nil {
							for _, sde := range subDirEntries {
								if !sde.IsDir {
									if _, ok := probe.SubtitleCodec(sde.Name); ok {
										subs = append(subs, sde)
									}
								}
							}
						}
					}
					continue
				}
				collectFile(ne)
			}
		}
	}
	if len(vids) == 0 {
		return nil
	}
	// Largest file becomes primary; additional files become grouped MediaSources
	for i := 1; i < len(vids); i++ {
		for j := i; j > 0 && vids[j].Size > vids[j-1].Size; j-- {
			vids[j], vids[j-1] = vids[j-1], vids[j]
		}
	}
	return &movieCandidate{
		primary:     vids[0],
		extras:      vids[1:],
		localExtras: lExtras,
		folderName:  dir.Name,
		subs:        subs,
		nfoPath:     nfoPath,
		localArt:    lArt,
	}
}

// isSubtitleFolder reports whether a directory name holds sidecar subtitle files
// (e.g. "Subs" or "Subtitles" inside a movie release folder).
func isSubtitleFolder(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return low == "subs" || low == "subtitles"
}

// isNestedReleaseDir reports whether a subdirectory inside a movie folder may
// hold a nested torrent/release video file rather than auxiliary metadata.
func isNestedReleaseDir(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(name))
	if strings.HasSuffix(low, ".trickplay") {
		return false
	}
	switch low {
	case "sample", "samples", "subs", "subtitles", "proof", "covers", "metadata":
		return false
	}
	return true
}

// persistMovie stores one movie together with its versions, extras, local assets
// and (when needed) remote metadata.
func (sc *Scanner) persistMovie(ctx context.Context, lib store.Library, mc *movieCandidate, existing map[string]*store.Item, seenIDs map[string]bool, forceMetadata, forceReprobe bool, delta *scanDelta) {
	id := store.DeterministicID("movie:" + mc.primary.RelPath)
	seenIDs[id] = true

	sc.mu.Lock()
	sc.status.ScannedFiles += 1 + len(mc.extras)
	sc.mu.Unlock()

	title, year := probe.ParseMovieTitleYear(mc.folderName)
	mtime := mc.primary.ModTime.Unix()
	prev := existing[id]
	needsProbe := forceReprobe || prev == nil || !prev.Probed || prev.SizeBytes != mc.primary.Size || (mtime > 0 && prev.MtimeUnix != mtime) || len(prev.Versions) != len(mc.extras)

	it := prev
	if it == nil {
		delta.addedTitles = append(delta.addedTitles, title)
		delta.markAdded(id)
		it = &store.Item{
			ID:          id,
			LibraryID:   lib.ID,
			ParentID:    lib.ID,
			Kind:        "Movie",
			Name:        title,
			SortName:    store.SortName(title),
			RelPath:     mc.primary.RelPath,
			SizeBytes:   mc.primary.Size,
			MtimeUnix:   mtime,
			Year:        year,
			Container:   strings.ToLower(strings.TrimPrefix(path.Ext(mc.primary.Name), ".")),
			ProviderIDs: map[string]string{},
			CreatedAt:   unixOrNow(mc.primary.ModTime),
		}
	} else {
		it.SizeBytes = mc.primary.Size
		it.MtimeUnix = mtime
	}

	if needsProbe {
		res, err := probe.Probe(ctx, sc.dav, mc.primary.RelPath, mc.primary.Size)
		if err != nil {
			log.Printf("[probe] movie %s: %v", mc.primary.RelPath, err)
			it.Probed = true
		} else {
			it.Probed = true
			if res.Container != "" {
				it.Container = res.Container
			}
			if res.RuntimeTicks > 0 {
				it.RuntimeTicks = res.RuntimeTicks
			}
			if len(res.Chapters) > 0 {
				it.Chapters = res.Chapters
			}
			if len(res.Segments) > 0 {
				it.Segments = res.Segments
				it.SegmentsFetched = true
			}
			streams := attachMovieSidecarSubs(mc.primary.Name, mc.subs, res.Streams)
			_ = sc.store.UpsertItem(it)
			_ = sc.store.ReplaceMediaStreams(it.ID, streams)
		}

		var versions []store.MediaVersion
		for _, ex := range mc.extras {
			vres, verr := probe.Probe(ctx, sc.dav, ex.RelPath, ex.Size)
			mv := store.MediaVersion{
				ID:        store.DeterministicID("version:" + ex.RelPath),
				Name:      strings.TrimSuffix(ex.Name, path.Ext(ex.Name)),
				RelPath:   ex.RelPath,
				SizeBytes: ex.Size,
				MtimeUnix: ex.ModTime.Unix(),
				Container: strings.ToLower(strings.TrimPrefix(path.Ext(ex.Name), ".")),
			}
			if verr == nil && vres != nil {
				if vres.Container != "" {
					mv.Container = vres.Container
				}
				mv.RuntimeTicks = vres.RuntimeTicks
				mv.Streams = attachSidecarSubs(ex.Name, mc.subs, vres.Streams)
			}
			versions = append(versions, mv)
		}
		it.Versions = versions

		sc.mu.Lock()
		sc.status.ProbedFiles += 1 + len(mc.extras)
		sc.mu.Unlock()

		if prev != nil {
			delta.markUpdated(id)
		}
	} else if prev != nil {
		// Refresh external sidecar subtitles without re-probing the video whenever
		// a new .srt/.vtt/.ass is dropped next to (or into Subs/ of) an existing movie.
		if curStreams, err := sc.store.GetMediaStreams(it.ID); err == nil {
			var embedded []store.MediaStream
			var prevExt []string
			for _, s := range curStreams {
				if s.IsExternal {
					prevExt = append(prevExt, s.ExternalRelPath)
				} else {
					embedded = append(embedded, s)
				}
			}
			updated := attachMovieSidecarSubs(mc.primary.Name, mc.subs, embedded)
			var nextExt []string
			for _, s := range updated {
				if s.IsExternal {
					nextExt = append(nextExt, s.ExternalRelPath)
				}
			}
			if !sameStringSet(prevExt, nextExt) {
				_ = sc.store.ReplaceMediaStreams(it.ID, updated)
				delta.markUpdated(id)
			}
		}
	}
	_ = sc.store.UpsertItem(it)

	sc.persistLocalExtras(ctx, lib, it.ID, "", mc.localExtras, existing, seenIDs, forceReprobe, delta)

	sc.applyLocalFolderAssets(ctx, it, mc.localArt, forceMetadata)

	if forceMetadata || !it.MetadataFetched || it.PrimaryImageTag == "" {
		sc.setPhase("metadata: " + it.Name)
		var nfoBytes []byte
		if mc.nfoPath != "" {
			nfoBytes, _ = sc.dav.ReadSmallFile(ctx, mc.nfoPath, 256*1024)
		}
		meta, err := sc.fetcher.FetchMovie(ctx, it.Name, it.Year, nfoBytes)
		if err != nil {
			log.Printf("[metadata] movie %s: %v", it.Name, err)
			it.MetadataFetched = true
			_ = sc.store.UpsertItem(it)
			return
		}
		if meta.Title != "" {
			it.Name = meta.Title
			it.SortName = store.SortName(meta.Title)
		}
		if meta.OriginalName != "" {
			it.OriginalTitle = meta.OriginalName
		}
		if meta.Overview != "" {
			it.Overview = meta.Overview
		}
		if meta.Tagline != "" {
			it.Tagline = meta.Tagline
		}
		if meta.Year > 0 {
			it.Year = meta.Year
		}
		if meta.PremiereDate != "" {
			it.PremiereDate = meta.PremiereDate
		}
		if len(meta.Genres) > 0 {
			it.Genres = meta.Genres
		}
		if len(meta.Studios) > 0 {
			it.Studios = meta.Studios
		}
		if len(meta.People) > 0 {
			it.People = meta.People
		}
		if meta.OfficialRating != "" {
			it.OfficialRating = meta.OfficialRating
		}
		if len(meta.Tags) > 0 {
			it.Tags = meta.Tags
		}
		if meta.Rating > 0 {
			it.Rating = meta.Rating
		}
		for k, v := range meta.ProviderIDs {
			it.ProviderIDs[k] = v
		}
		if meta.PosterURL != "" && (forceMetadata || it.PrimaryImageTag == "") {
			if tag, bh, width, height, err := sc.fetcher.CacheImage(ctx, it.ID, "Primary", meta.PosterURL); err == nil && tag != "" {
				it.PrimaryImageTag = tag
				it.PrimaryImageWidth = width
				it.PrimaryImageHeight = height
				if bh != "" {
					it.PrimaryBlurHash = bh
				}
			}
		}
		if meta.BackdropURL != "" && (forceMetadata || it.BackdropImageTag == "") {
			if tag, bh, width, height, err := sc.fetcher.CacheImage(ctx, it.ID, "Backdrop", meta.BackdropURL); err == nil && tag != "" {
				it.BackdropImageTag = tag
				it.BackdropImageWidth = width
				it.BackdropImageHeight = height
				if bh != "" {
					it.BackdropBlurHash = bh
				}
			}
		}
		if meta.LogoURL != "" && (forceMetadata || it.LogoImageTag == "") {
			if tag, _, _, _, err := sc.fetcher.CacheImage(ctx, it.ID, "Logo", meta.LogoURL); err == nil && tag != "" {
				it.LogoImageTag = tag
			}
		}
		it.MetadataFetched = true
		_ = sc.store.UpsertItem(it)

		sc.mu.Lock()
		sc.status.MetadataFetched++
		sc.mu.Unlock()

		if prev != nil {
			delta.markUpdated(id)
		}
	}
}

// discoveredExtra is a local Trailer/Extra/ThemeSong file found next to (or under)
// a Movie/Series folder. These are stored as lightweight Item rows, never probed
// for audio themes and never announced as newly added titles.
type discoveredExtra struct {
	kind  string
	entry storage.Entry
}

var (
	// trailerFolders are handled identically for movies and shows.
	trailerFolders = map[string]string{"trailers": "Trailer"}

	// movieExtraFolders also claims "extras" and "other"; for a show those names
	// mean Season 0 material (Specials/OVA/Extras), so they are absent from the
	// series set below and keep flowing through probe.ParseSeasonFolder.
	movieExtraFolders = map[string]string{
		"extras":            "Extra",
		"featurettes":       "Extra",
		"deleted scenes":    "Extra",
		"behind the scenes": "Extra",
		"interviews":        "Extra",
		"scenes":            "Extra",
		"shorts":            "Extra",
		"other":             "Extra",
	}

	seriesExtraFolders = map[string]string{
		"featurettes":       "Extra",
		"deleted scenes":    "Extra",
		"behind the scenes": "Extra",
		"interviews":        "Extra",
		"scenes":            "Extra",
		"shorts":            "Extra",
	}

	themeAudioExts = map[string]bool{
		".mp3": true, ".flac": true, ".m4a": true, ".ogg": true, ".wav": true, ".opus": true,
	}
)

func movieExtraFolderKind(name string) (string, bool) {
	low := strings.ToLower(strings.TrimSpace(name))
	if k, ok := trailerFolders[low]; ok {
		return k, true
	}
	k, ok := movieExtraFolders[low]
	return k, ok
}

func seriesExtraFolderKind(name string) (string, bool) {
	low := strings.ToLower(strings.TrimSpace(name))
	if k, ok := trailerFolders[low]; ok {
		return k, true
	}
	k, ok := seriesExtraFolders[low]
	return k, ok
}

// isInlineTrailerName reports whether a video file is a Kodi/Jellyfin inline trailer
// ("Dune (2021)-trailer.mkv") instead of a playable title, so it never joins the
// movie version group or an episode number.
func isInlineTrailerName(name string) bool {
	stem := strings.ToLower(strings.TrimSuffix(name, path.Ext(name)))
	return strings.HasSuffix(stem, "-trailer")
}

func isAudioFileName(name string) bool {
	return themeAudioExts[strings.ToLower(path.Ext(name))]
}

// isThemeSongName matches "theme.mp3" and friends in a movie/show root folder.
func isThemeSongName(name string) bool {
	low := strings.ToLower(name)
	ext := path.Ext(low)
	if !themeAudioExts[ext] {
		return false
	}
	return strings.TrimSuffix(low, ext) == "theme"
}

func isThemeMusicFolder(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	return low == "theme-music" || low == "theme music"
}

// extraDisplayName strips the extension (and any inline "-trailer" suffix) for a
// clean UI label; theme music becomes "Theme Song" unless it carries a real name.
func extraDisplayName(kind, fileName string) string {
	stem := strings.TrimSuffix(fileName, path.Ext(fileName))
	if kind == "ThemeSong" {
		if strings.EqualFold(strings.TrimSpace(stem), "theme") || strings.TrimSpace(stem) == "" {
			return "Theme Song"
		}
		return strings.TrimSpace(stem)
	}
	if isInlineTrailerName(fileName) {
		stem = stem[:len(stem)-len("-trailer")]
	}
	if cleaned := strings.TrimSpace(strings.TrimRight(stem, " -_.")); cleaned != "" {
		return cleaned
	}
	return strings.TrimSpace(stem)
}

// discoverFolderExtras lists one trailer/featurette folder and returns every video
// file inside it. Non-video files (posters, .nfo) are ignored. A listing failure is
// reported so the caller can keep the extras already stored for that folder.
func (sc *Scanner) discoverFolderExtras(ctx context.Context, dir storage.Entry, kind string) ([]discoveredExtra, error) {
	entries, err := sc.dav.ListDir(ctx, dir.RelPath)
	if err != nil {
		log.Printf("[scanner] skip %s: %v", dir.RelPath, err)
		return nil, err
	}
	var out []discoveredExtra
	for _, se := range entries {
		if se.IsDir || !probe.IsVideoFile(se.Name) {
			continue
		}
		out = append(out, discoveredExtra{kind: kind, entry: se})
	}
	return out, nil
}

// discoverThemeFolder lists a Theme-Music/ folder; every audio file in it is a theme song.
func (sc *Scanner) discoverThemeFolder(ctx context.Context, dir storage.Entry) ([]discoveredExtra, error) {
	entries, err := sc.dav.ListDir(ctx, dir.RelPath)
	if err != nil {
		log.Printf("[scanner] skip %s: %v", dir.RelPath, err)
		return nil, err
	}
	var out []discoveredExtra
	for _, se := range entries {
		if se.IsDir || !isAudioFileName(se.Name) {
			continue
		}
		out = append(out, discoveredExtra{kind: "ThemeSong", entry: se})
	}
	return out, nil
}

// versionsDiffer reports whether the on-disk files no longer match the stored
// MediaVersion list, so an added/removed/replaced version triggers a re-probe.
func versionsDiffer(prev *store.Item, others []discoveredVideo) bool {
	if prev == nil || len(prev.Versions) != len(others) {
		return true
	}
	for i, alt := range others {
		v := prev.Versions[i]
		if v.RelPath != alt.entry.RelPath || v.SizeBytes != alt.entry.Size || v.MtimeUnix != alt.entry.ModTime.Unix() {
			return true
		}
	}
	return false
}

// persistLocalExtras stores discovered trailers/extras/theme songs as Item rows under
// their parent (a Movie or Series) so /Trailers, /SpecialFeatures and theme endpoints
// can serve them with zero transcode and zero extra network calls.
func (sc *Scanner) persistLocalExtras(ctx context.Context, lib store.Library, parentID, seriesID string, extras []discoveredExtra, existing map[string]*store.Item, seenIDs map[string]bool, forceReprobe bool, delta *scanDelta) {
	for _, ex := range extras {
		prefix := "extra:"
		switch ex.kind {
		case "Trailer":
			prefix = "trailer:"
		case "ThemeSong":
			prefix = "theme:"
		}
		id := store.DeterministicID(prefix + ex.entry.RelPath)
		if seenIDs[id] {
			continue
		}
		seenIDs[id] = true

		name := extraDisplayName(ex.kind, ex.entry.Name)
		container := strings.ToLower(strings.TrimPrefix(path.Ext(ex.entry.Name), "."))
		mtime := ex.entry.ModTime.Unix()
		prev := existing[id]
		it := prev
		if it == nil {
			delta.markAdded(id)
			it = &store.Item{
				ID:          id,
				LibraryID:   lib.ID,
				ParentID:    parentID,
				SeriesID:    seriesID,
				Kind:        ex.kind,
				Name:        name,
				SortName:    store.SortName(name),
				RelPath:     ex.entry.RelPath,
				SizeBytes:   ex.entry.Size,
				MtimeUnix:   mtime,
				Container:   container,
				ProviderIDs: map[string]string{},
				CreatedAt:   unixOrNow(ex.entry.ModTime),
			}
		} else {
			it.Name = name
			it.SortName = store.SortName(name)
			it.ParentID = parentID
			it.SeriesID = seriesID
			it.SizeBytes = ex.entry.Size
			it.MtimeUnix = mtime
		}

		sc.mu.Lock()
		sc.status.ScannedFiles++
		sc.mu.Unlock()

		// Theme songs are audio: there is nothing to probe, the extension is the container.
		if ex.kind == "ThemeSong" {
			it.Probed = true
			it.Container = container
			_ = sc.store.UpsertItem(it)
			continue
		}

		if forceReprobe || prev == nil || !prev.Probed || prev.SizeBytes != ex.entry.Size || (mtime > 0 && prev.MtimeUnix != mtime) {
			res, err := probe.Probe(ctx, sc.dav, ex.entry.RelPath, ex.entry.Size)
			it.Probed = true
			if err != nil {
				log.Printf("[probe] %s: %v", ex.entry.RelPath, err)
			} else if res != nil {
				if res.Container != "" {
					it.Container = res.Container
				}
				if res.RuntimeTicks > 0 {
					it.RuntimeTicks = res.RuntimeTicks
				}
				_ = sc.store.UpsertItem(it)
				_ = sc.store.ReplaceMediaStreams(it.ID, res.Streams)
			}
			sc.mu.Lock()
			sc.status.ProbedFiles++
			sc.mu.Unlock()
			if prev != nil {
				delta.markUpdated(id)
			}
		}
		_ = sc.store.UpsertItem(it)
	}
}

func attachSidecarSubs(videoName string, subEntries []storage.Entry, embedded []store.MediaStream) []store.MediaStream {
	out := append([]store.MediaStream{}, embedded...)
	videoStem := strings.TrimSuffix(videoName, path.Ext(videoName))
	nextIdx := len(out)
	for _, se := range subEntries {
		if ms, ok := probe.ParseSidecarSubtitle(videoStem, se.Name, se.RelPath, nextIdx); ok {
			out = append(out, ms)
			nextIdx++
		}
	}
	return out
}

// attachMovieSidecarSubs attaches sidecar subtitles matching the movie stem
// first, plus language-named subtitles inside a movie's Subs/ or Subtitles/
// folder (e.g. "English.eng.srt", "English [SDH].eng.srt").
func attachMovieSidecarSubs(videoName string, subEntries []storage.Entry, embedded []store.MediaStream) []store.MediaStream {
	out := append([]store.MediaStream{}, embedded...)
	videoStem := strings.TrimSuffix(videoName, path.Ext(videoName))
	nextIdx := len(out)
	for _, se := range subEntries {
		if ms, ok := probe.ParseSidecarSubtitle(videoStem, se.Name, se.RelPath, nextIdx); ok {
			out = append(out, ms)
			nextIdx++
			continue
		}
		if ms, ok := probe.ParseMovieFolderSubtitle(se.Name, se.RelPath, nextIdx); ok {
			out = append(out, ms)
			nextIdx++
		}
	}
	return out
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	m := make(map[string]int, len(a))
	for _, s := range a {
		m[s]++
	}
	for _, s := range b {
		if m[s] == 0 {
			return false
		}
		m[s]--
	}
	return true
}

func unixOrNow(t time.Time) int64 {
	if !t.IsZero() && t.Unix() > 0 {
		return t.Unix()
	}
	return time.Now().UTC().Unix()
}

type localFolderAssets struct {
	posterPath    string
	backdropPath  string
	logoPath      string
	tvshowNFO     string
	seasonPosters map[int]string    // season number -> local poster rel path
	episodeNFO    map[string]string // lowercase video stem -> sidecar .nfo rel path
	episodeThumb  map[string]string // lowercase video stem -> sidecar thumb rel path
}

func (a *localFolderAssets) ensureMaps() {
	if a.seasonPosters == nil {
		a.seasonPosters = map[int]string{}
	}
	if a.episodeNFO == nil {
		a.episodeNFO = map[string]string{}
	}
	if a.episodeThumb == nil {
		a.episodeThumb = map[string]string{}
	}
}

func classifyLocalAsset(e storage.Entry, out *localFolderAssets) {
	low := strings.ToLower(e.Name)
	switch low {
	case "poster.jpg", "poster.jpeg", "poster.png", "folder.jpg", "folder.png", "cover.jpg":
		if out.posterPath == "" {
			out.posterPath = e.RelPath
		}
	case "backdrop.jpg", "backdrop.jpeg", "backdrop.png", "fanart.jpg", "fanart.png":
		if out.backdropPath == "" {
			out.backdropPath = e.RelPath
		}
	case "logo.png", "clearlogo.png":
		if out.logoPath == "" {
			out.logoPath = e.RelPath
		}
	case "tvshow.nfo":
		out.tvshowNFO = e.RelPath
	default:
		if sNum, ok := parseSeasonPosterName(low); ok {
			out.ensureMaps()
			if out.seasonPosters[sNum] == "" {
				out.seasonPosters[sNum] = e.RelPath
			}
		}
	}
}

// classifySeasonFolderAsset collects assets that live inside a "Season NN" subfolder:
// the season's own poster/folder art plus per-episode .nfo and -thumb sidecars.
func classifySeasonFolderAsset(e storage.Entry, sNum int, out *localFolderAssets) {
	low := strings.ToLower(e.Name)
	ext := strings.ToLower(path.Ext(low))
	stem := low
	if ext != "" {
		stem = strings.TrimSuffix(low, ext)
	}
	switch {
	case low == "poster.jpg" || low == "poster.jpeg" || low == "poster.png" ||
		low == "folder.jpg" || low == "folder.jpeg" || low == "folder.png" || low == "cover.jpg":
		out.ensureMaps()
		if out.seasonPosters[sNum] == "" {
			out.seasonPosters[sNum] = e.RelPath
		}
	case ext == ".nfo":
		out.ensureMaps()
		if out.episodeNFO[stem] == "" {
			out.episodeNFO[stem] = e.RelPath
		}
	case strings.HasSuffix(stem, "-thumb") && isImageExt(ext):
		out.ensureMaps()
		videoStem := strings.TrimSuffix(stem, "-thumb")
		if out.episodeThumb[videoStem] == "" {
			out.episodeThumb[videoStem] = e.RelPath
		}
	}
}

func isImageExt(ext string) bool {
	switch ext {
	case ".jpg", ".jpeg", ".png":
		return true
	}
	return false
}

// parseSeasonPosterName recognizes Kodi/Jellyfin show-root season posters:
// season-specials-poster.jpg (season 0) and season01-poster.jpg / season1-poster.jpg (season N).
func parseSeasonPosterName(low string) (int, bool) {
	if !strings.HasPrefix(low, "season") {
		return 0, false
	}
	ext := strings.ToLower(path.Ext(low))
	if !isImageExt(ext) {
		return 0, false
	}
	stem := strings.TrimSuffix(low, ext)
	rest := strings.TrimLeft(strings.TrimPrefix(stem, "season"), "-_ ")
	if !strings.HasSuffix(rest, "-poster") {
		return 0, false
	}
	num := strings.TrimSpace(strings.TrimSuffix(rest, "-poster"))
	if num == "" {
		return 0, false
	}
	if strings.EqualFold(num, "specials") {
		return 0, true
	}
	n, err := strconv.Atoi(num)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (sc *Scanner) applyLocalFolderAssets(ctx context.Context, it *store.Item, assets localFolderAssets, forceMetadata bool) {
	changed := false
	if assets.tvshowNFO != "" && it.Kind == "Series" && (forceMetadata || !it.MetadataFetched) {
		if raw, err := sc.dav.ReadSmallFile(ctx, assets.tvshowNFO, 256*1024); err == nil {
			if nfo := ParseSeriesNFO(raw); nfo != nil {
				if nfo.Title != "" {
					it.Name = nfo.Title
					it.SortName = store.SortName(nfo.Title)
				}
				if nfo.Overview != "" {
					it.Overview = nfo.Overview
				}
				if nfo.Year > 0 {
					it.Year = nfo.Year
				}
				if len(nfo.Genres) > 0 {
					it.Genres = nfo.Genres
				}
				if len(nfo.Studios) > 0 {
					it.Studios = nfo.Studios
				}
				if len(nfo.Tags) > 0 {
					it.Tags = nfo.Tags
				}
				if nfo.OfficialRating != "" {
					it.OfficialRating = nfo.OfficialRating
				}
				if nfo.Rating > 0 {
					it.Rating = nfo.Rating
				}
				for k, v := range nfo.ProviderIDs {
					it.ProviderIDs[k] = v
				}
				changed = true
			}
		}
	}
	if assets.posterPath != "" && (forceMetadata || it.PrimaryImageTag == "") {
		if raw, err := sc.dav.ReadSmallFile(ctx, assets.posterPath, 4*1024*1024); err == nil {
			if tag, bh, width, height, err := sc.fetcher.CacheImageBytes(it.ID, "Primary", raw); err == nil && tag != "" {
				it.PrimaryImageTag = tag
				it.PrimaryImageWidth = width
				it.PrimaryImageHeight = height
				if bh != "" {
					it.PrimaryBlurHash = bh
				}
				changed = true
			}
		}
	}
	if assets.backdropPath != "" && (forceMetadata || it.BackdropImageTag == "") {
		if raw, err := sc.dav.ReadSmallFile(ctx, assets.backdropPath, 4*1024*1024); err == nil {
			if tag, bh, width, height, err := sc.fetcher.CacheImageBytes(it.ID, "Backdrop", raw); err == nil && tag != "" {
				it.BackdropImageTag = tag
				it.BackdropImageWidth = width
				it.BackdropImageHeight = height
				if bh != "" {
					it.BackdropBlurHash = bh
				}
				changed = true
			}
		}
	}
	if assets.logoPath != "" && (forceMetadata || it.LogoImageTag == "") {
		if raw, err := sc.dav.ReadSmallFile(ctx, assets.logoPath, 4*1024*1024); err == nil {
			// Logo never decodes pixels, so the dimensions are discarded.
			if tag, _, _, _, err := sc.fetcher.CacheImageBytes(it.ID, "Logo", raw); err == nil && tag != "" {
				it.LogoImageTag = tag
				changed = true
			}
		}
	}
	if changed {
		_ = sc.store.UpsertItem(it)
	}
}

// propagateParentalRating raises the parental level of a show's already-cached
// unrated seasons and episodes to the series' level, so the parental cap can
// gate them. Only the numeric level propagates (raise-only, matching official's
// plain-refresh asymmetry from probe Q3); official_rating stays direct-only.
// Without it a Series rating never reaches its episodes and a capped user sees
// the whole show.
func (sc *Scanner) propagateParentalRating(ser *store.Item) {
	if ser == nil || ser.OfficialRating == "" {
		return
	}
	if err := sc.store.PropagateSeriesParentalRating(ser.ID, ser.OfficialRating); err != nil {
		log.Printf("[metadata] %s: propagate parental rating: %v", ser.Name, err)
	}
}

// applyLocalSeasonPoster caches a locally stored season poster onto the Season item, respecting
// the same frugality rule as show/movie artwork (no re-download when a tag already exists).
func (sc *Scanner) applyLocalSeasonPoster(ctx context.Context, seaItem *store.Item, sNum int, assets localFolderAssets, forceMetadata bool) {
	p := assets.seasonPosters[sNum]
	if p == "" {
		return
	}
	if !forceMetadata && seaItem.PrimaryImageTag != "" {
		return
	}
	raw, err := sc.dav.ReadSmallFile(ctx, p, 4*1024*1024)
	if err != nil {
		return
	}
	tag, bh, width, height, err := sc.fetcher.CacheImageBytes(seaItem.ID, "Primary", raw)
	if err != nil || tag == "" {
		return
	}
	seaItem.PrimaryImageTag = tag
	seaItem.PrimaryImageWidth = width
	seaItem.PrimaryImageHeight = height
	if bh != "" {
		seaItem.PrimaryBlurHash = bh
	}
	_ = sc.store.UpsertItem(seaItem)
}

// applyLocalEpisodeSidecars applies a per-episode <stem>.nfo and <stem>-thumb.jpg sidecar,
// skipping both reads once the episode already has metadata/artwork (P2-7 frugality).
func (sc *Scanner) applyLocalEpisodeSidecars(ctx context.Context, epItem *store.Item, videoName string, assets localFolderAssets, forceMetadata bool) {
	if len(assets.episodeNFO) == 0 && len(assets.episodeThumb) == 0 {
		return
	}
	stem := strings.ToLower(strings.TrimSuffix(videoName, path.Ext(videoName)))

	if nfoPath := assets.episodeNFO[stem]; nfoPath != "" && (forceMetadata || !epItem.MetadataFetched) {
		if raw, err := sc.dav.ReadSmallFile(ctx, nfoPath, 256*1024); err == nil {
			if nfo := ParseEpisodeNFO(raw); nfo != nil {
				if nfo.Title != "" {
					epItem.Name = nfo.Title
				}
				if nfo.Overview != "" {
					epItem.Overview = nfo.Overview
				}
				if nfo.PremiereDate != "" {
					epItem.PremiereDate = nfo.PremiereDate
				}
				if nfo.Rating > 0 {
					epItem.Rating = nfo.Rating
				}
				// Official 10.10.7 reads <mpaa> from the episode's OWN episodedetails
				// NFO (digest-pinned probe Q2/S2); the series tvshow.nfo mpaa is never
				// handed down anymore. The NFO is the episode's direct rating source,
				// so a parsed sidecar rewrites the stored rating from it: a metadata
				// refresh restores true direct values on databases that still carry
				// ratings the old propagation copied onto children - direct episode
				// ratings survive because their mpaa is parsed here, while propagated
				// copies on unrated episodes are cleared. Plain periodic scans keep
				// the P2-7 frugality gate above and do not re-parse fetched episodes.
				epItem.OfficialRating = nfo.OfficialRating
				epItem.MetadataFetched = true
			}
		}
	}

	if thumbPath := assets.episodeThumb[stem]; thumbPath != "" && (forceMetadata || epItem.PrimaryImageTag == "") {
		if raw, err := sc.dav.ReadSmallFile(ctx, thumbPath, 4*1024*1024); err == nil {
			if tag, bh, width, height, err := sc.fetcher.CacheImageBytes(epItem.ID, "Primary", raw); err == nil && tag != "" {
				epItem.PrimaryImageTag = tag
				epItem.PrimaryImageWidth = width
				epItem.PrimaryImageHeight = height
				if bh != "" {
					epItem.PrimaryBlurHash = bh
				}
			}
		}
	}
}

// RefreshSingleItem refreshes metadata/artwork and/or re-probes a single Series, Season, Episode, or Movie!
func (sc *Scanner) RefreshSingleItem(ctx context.Context, itemID string, forceMeta, forceReprobe bool) error {
	it, err := sc.store.GetItem(itemID, "", false)
	if err != nil {
		return err
	}
	lib, err := sc.store.GetLibrary(it.LibraryID)
	if err != nil {
		return err
	}
	switch it.Kind {
	case "Episode", "Movie":
		if forceReprobe && it.RelPath != "" {
			res, err := probe.Probe(ctx, sc.dav, it.RelPath, it.SizeBytes)
			if err == nil && res != nil {
				it.Probed = true
				if res.Container != "" {
					it.Container = res.Container
				}
				if res.RuntimeTicks > 0 {
					it.RuntimeTicks = res.RuntimeTicks
				}
				if len(res.Chapters) > 0 {
					it.Chapters = res.Chapters
				}
				if len(res.Segments) > 0 {
					it.Segments = res.Segments
					it.SegmentsFetched = true
				}
				_ = sc.store.UpsertItem(it)
				// Preserve existing external sidecar streams when replacing embedded streams
				prevStreams, _ := sc.store.GetMediaStreams(it.ID)
				merged := append([]store.MediaStream{}, res.Streams...)
				for _, ps := range prevStreams {
					if ps.IsExternal {
						ps.StreamIndex = len(merged)
						merged = append(merged, ps)
					}
				}
				_ = sc.store.ReplaceMediaStreams(it.ID, merged)
			}
		}
		if forceMeta && it.Kind == "Movie" {
			meta, err := sc.fetcher.FetchMovie(ctx, it.Name, it.Year, nil)
			if err == nil && meta != nil {
				if meta.Overview != "" {
					it.Overview = meta.Overview
				}
				if meta.Tagline != "" {
					it.Tagline = meta.Tagline
				}
				if meta.Year > 0 {
					it.Year = meta.Year
				}
				if len(meta.Genres) > 0 {
					it.Genres = meta.Genres
				}
				if meta.Rating > 0 {
					it.Rating = meta.Rating
				}
				for k, v := range meta.ProviderIDs {
					it.ProviderIDs[k] = v
				}
				if meta.PosterURL != "" {
					if tag, bh, width, height, err := sc.fetcher.CacheImage(ctx, it.ID, "Primary", meta.PosterURL); err == nil && tag != "" {
						it.PrimaryImageTag = tag
						it.PrimaryImageWidth = width
						it.PrimaryImageHeight = height
						if bh != "" {
							it.PrimaryBlurHash = bh
						}
					}
				}
				if meta.BackdropURL != "" {
					if tag, bh, width, height, err := sc.fetcher.CacheImage(ctx, it.ID, "Backdrop", meta.BackdropURL); err == nil && tag != "" {
						it.BackdropImageTag = tag
						it.BackdropImageWidth = width
						it.BackdropImageHeight = height
						if bh != "" {
							it.BackdropBlurHash = bh
						}
					}
				}
				if meta.LogoURL != "" {
					if tag, _, _, _, err := sc.fetcher.CacheImage(ctx, it.ID, "Logo", meta.LogoURL); err == nil && tag != "" {
						it.LogoImageTag = tag
					}
				}
				it.MetadataFetched = true
				_ = sc.store.UpsertItem(it)
			}
		}
	case "Series":
		if forceMeta {
			meta, err := sc.fetcher.FetchSeries(ctx, it.Name, lib.IsAnime)
			if err == nil && meta != nil {
				if meta.Overview != "" {
					it.Overview = meta.Overview
				}
				if meta.Year > 0 {
					it.Year = meta.Year
				}
				if len(meta.Genres) > 0 {
					it.Genres = meta.Genres
				}
				if len(meta.Studios) > 0 {
					it.Studios = meta.Studios
				}
				if len(meta.People) > 0 {
					it.People = meta.People
				}
				if meta.Rating > 0 {
					it.Rating = meta.Rating
				}
				if meta.Status != "" {
					it.Status = meta.Status
				}
				for k, v := range meta.ProviderIDs {
					it.ProviderIDs[k] = v
				}
				if meta.PosterURL != "" {
					if tag, bh, width, height, err := sc.fetcher.CacheImage(ctx, it.ID, "Primary", meta.PosterURL); err == nil && tag != "" {
						it.PrimaryImageTag = tag
						it.PrimaryImageWidth = width
						it.PrimaryImageHeight = height
						if bh != "" {
							it.PrimaryBlurHash = bh
						}
					}
				}
				if meta.BackdropURL != "" {
					if tag, bh, width, height, err := sc.fetcher.CacheImage(ctx, it.ID, "Backdrop", meta.BackdropURL); err == nil && tag != "" {
						it.BackdropImageTag = tag
						it.BackdropImageWidth = width
						it.BackdropImageHeight = height
						if bh != "" {
							it.BackdropBlurHash = bh
						}
					}
				}
				if meta.LogoURL != "" {
					if tag, _, _, _, err := sc.fetcher.CacheImage(ctx, it.ID, "Logo", meta.LogoURL); err == nil && tag != "" {
						it.LogoImageTag = tag
					}
				}
				it.MetadataFetched = true
				_ = sc.store.UpsertItem(it)
				sc.propagateParentalRating(it)
				if len(meta.Upcoming) > 0 {
					_ = sc.store.ReplaceUpcomingForSeries(it.ID, it.Name, meta.Upcoming)
				}
			}
		}
	}
	return nil
}

// BackfillBlurHashes computes BlurHashes from already-cached disk artwork (fast, zero network calls).
func (sc *Scanner) BackfillBlurHashes() int {
	items, err := sc.store.ListItemsNeedingBlurHash()
	if err != nil {
		return 0
	}
	updated := 0
	for _, it := range items {
		pbh, bbh := it.PrimaryBlurHash, it.BackdropBlurHash
		if it.PrimaryImageTag != "" && pbh == "" {
			pbh = sc.fetcher.ComputeBlurHashFromDisk(it.ID, "Primary")
		}
		if it.BackdropImageTag != "" && bbh == "" {
			bbh = sc.fetcher.ComputeBlurHashFromDisk(it.ID, "Backdrop")
		}
		if pbh != it.PrimaryBlurHash || bbh != it.BackdropBlurHash {
			_ = sc.store.UpdateItemBlurHashes(it.ID, pbh, bbh)
			updated++
		}
	}
	return updated
}
