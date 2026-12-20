package metadata

import (
	"log"
	"sort"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

type upcomingRefresh struct {
	series *store.Item
	remote []store.UpcomingEpisode
}

func (d *scanDelta) markUpcoming(series *store.Item, remote []store.UpcomingEpisode) {
	if d == nil || series == nil {
		return
	}
	if d.upcoming == nil {
		d.upcoming = make(map[string]*upcomingRefresh)
	}
	refresh := d.upcoming[series.ID]
	if refresh == nil {
		refresh = &upcomingRefresh{}
		d.upcoming[series.ID] = refresh
	}
	refresh.series = series
	if remote != nil {
		refresh.remote = remote
	}
}

func (d *scanDelta) mergeUpcoming(other *scanDelta) {
	if d == nil || other == nil || len(other.upcoming) == 0 {
		return
	}
	if d.upcoming == nil {
		d.upcoming = make(map[string]*upcomingRefresh)
	}
	for seriesID, incoming := range other.upcoming {
		if incoming == nil || incoming.series == nil {
			continue
		}
		current := d.upcoming[seriesID]
		if current == nil {
			d.upcoming[seriesID] = incoming
			continue
		}
		current.series = incoming.series
		if incoming.remote != nil {
			current.remote = incoming.remote
		}
	}
}

func (d *scanDelta) clearUpcoming(seriesID string) {
	if d != nil {
		delete(d.upcoming, seriesID)
	}
}

// flushUpcoming derives and replaces each affected series once after pruning.
// Sorting keeps database writes deterministic; clearing the queue releases
// remote snapshots before a full scan starts another library.
func (sc *Scanner) flushUpcoming(delta *scanDelta) {
	if delta == nil || len(delta.upcoming) == 0 {
		return
	}
	defer func() { delta.upcoming = nil }()
	seriesIDs := make([]string, 0, len(delta.upcoming))
	for seriesID := range delta.upcoming {
		seriesIDs = append(seriesIDs, seriesID)
	}
	sort.Strings(seriesIDs)
	for _, seriesID := range seriesIDs {
		refresh := delta.upcoming[seriesID]
		if refresh == nil || refresh.series == nil {
			continue
		}
		if err := sc.replaceUpcoming(refresh.series, refresh.remote); err != nil {
			log.Printf("[scanner] upcoming %s: %v", refresh.series.Name, err)
		}
	}
}

func localUpcomingAirDate(raw string, now time.Time) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	var parsed time.Time
	valid := false
	for _, layout := range [...]string{"2006-01-02", time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		candidate, err := time.Parse(layout, raw)
		if err == nil {
			parsed = candidate
			valid = true
			break
		}
	}
	if !valid {
		return "", false
	}
	day := parsed.UTC().Format("2006-01-02")
	if day < now.UTC().Format("2006-01-02") {
		return "", false
	}
	return day, true
}

// replaceUpcoming pages local Episode rows in bounded blocks and merges them
// with the optional remote snapshot in one store transaction.
func (sc *Scanner) replaceUpcoming(series *store.Item, remote []store.UpcomingEpisode) error {
	const pageSize = 500
	now := time.Now().UTC()
	local := make([]store.UpcomingEpisode, 0)
	seen := make(map[[2]int]struct{})
	for offset := 0; ; {
		episodes, _, err := sc.store.QueryItems(store.ItemFilter{
			SeriesID:       series.ID,
			IncludeKinds:   []string{"Episode"},
			StartIndex:     offset,
			Limit:          pageSize,
			SkipTotalCount: true,
			SortBy:         "IndexNumber",
			SortOrder:      "Ascending",
		})
		if err != nil {
			return err
		}
		if len(episodes) == 0 {
			break
		}
		for _, episode := range episodes {
			airDate, ok := localUpcomingAirDate(episode.PremiereDate, now)
			if !ok {
				continue
			}
			key := [2]int{episode.SeasonNum, episode.EpisodeNum}
			if _, duplicate := seen[key]; duplicate {
				continue
			}
			seen[key] = struct{}{}
			local = append(local, store.UpcomingEpisode{
				SeasonNum:  episode.SeasonNum,
				EpisodeNum: episode.EpisodeNum,
				Name:       episode.Name,
				Overview:   episode.Overview,
				AirDate:    airDate,
			})
		}
		offset += len(episodes)
		if len(episodes) < pageSize {
			break
		}
	}
	return sc.store.MergeUpcomingForSeries(series.ID, series.Name, remote, local)
}
