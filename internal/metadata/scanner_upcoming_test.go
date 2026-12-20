package metadata

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/probe"
	"github.com/andreisugu/tektifin/internal/store"
)

type upcomingTestKey struct {
	season  int
	episode int
}

func upcomingNFORel(videoRel string) string {
	return strings.TrimSuffix(videoRel, path.Ext(videoRel)) + ".nfo"
}

func writeUpcomingNFO(t *testing.T, root, videoRel, title, aired string) {
	t.Helper()
	episode := probe.ParseEpisodeFilename(path.Base(videoRel), 1)
	writeTree(t, root, upcomingNFORel(videoRel), []byte(fmt.Sprintf(`<episodedetails>
		<title>%s</title><season>%d</season><episode>%d</episode><aired>%s</aired>
		<plot>Local upcoming plot.</plot>
	</episodedetails>`, title, episode.Season, episode.Episode, aired)))
}

func writeUpcomingEpisode(t *testing.T, root, videoRel, title, aired string) {
	t.Helper()
	writeTree(t, root, videoRel, bytes.Repeat([]byte("V"), 64))
	writeUpcomingNFO(t, root, videoRel, title, aired)
}

func requireUpcomingTestKeys(t *testing.T, st *store.Store, want ...upcomingTestKey) map[upcomingTestKey]store.UpcomingEpisode {
	t.Helper()
	rows, err := st.ListUpcomingEpisodes(nil, 100, 0)
	if err != nil {
		t.Fatalf("ListUpcomingEpisodes: %v", err)
	}
	got := make(map[upcomingTestKey]store.UpcomingEpisode, len(rows))
	for _, row := range rows {
		key := upcomingTestKey{season: row.SeasonNum, episode: row.EpisodeNum}
		if _, exists := got[key]; exists {
			t.Fatalf("duplicate upcoming row for S%dE%d: %+v", key.season, key.episode, rows)
		}
		got[key] = row
	}
	if len(got) != len(want) {
		t.Fatalf("upcoming rows = %+v, want keys %v", rows, want)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Fatalf("upcoming rows = %+v, missing S%dE%d", rows, key.season, key.episode)
		}
	}
	return got
}

func TestScannerLocalNFOUpcomingFiltersDates(t *testing.T) {
	root := t.TempDir()
	today := time.Now().UTC().Format("2006-01-02")
	writeUpcomingEpisode(t, root, "Shows/Show A/Season 01/Show A S01E01.mkv", "Past local", "2024-01-01")
	writeUpcomingEpisode(t, root, "Shows/Show A/Season 01/Show A S01E02.mkv", "Future local", "2099-01-01")
	writeUpcomingEpisode(t, root, "Shows/Show A/Season 01/Show A S01E03.mkv", "Today local", today)
	writeUpcomingEpisode(t, root, "Shows/Show A/Season 01/Show A S01E04.mkv", "Invalid local", "not-a-date")
	writeUpcomingEpisode(t, root, "Shows/Show A/Season 01/Show A S01E05.mkv", "Timestamp local", "2099-01-02T00:00:00.0000000Z")

	st, _ := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	sc := NewScanner(st, newParityBackend(t, root), newParityFetcher(t, offlineHandler()))
	scanOnce(t, sc, false)

	rows := requireUpcomingTestKeys(t, st,
		upcomingTestKey{season: 1, episode: 2},
		upcomingTestKey{season: 1, episode: 3},
		upcomingTestKey{season: 1, episode: 5},
	)
	if got := rows[upcomingTestKey{season: 1, episode: 2}].Name; got != "Future local" {
		t.Fatalf("future NFO name = %q", got)
	}
	if got := rows[upcomingTestKey{season: 1, episode: 5}].AirDate; got != "2099-01-02" {
		t.Fatalf("timestamp NFO air date = %q", got)
	}
}

func TestScannerLocalNFOUpcomingTargetedScans(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target string
	}{
		{name: "series", target: "Shows/Show A"},
		{name: "season", target: "Shows/Show A/Season 01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeUpcomingEpisode(t, root, "Shows/Show A/Season 01/Show A S01E01.mkv", "Past local", "2024-01-01")
			st, _ := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
			sc := NewScanner(st, newParityBackend(t, root), newParityFetcher(t, offlineHandler()))
			scanOnce(t, sc, false)

			writeUpcomingEpisode(t, root, "Shows/Show A/Season 01/Show A S01E02.mkv", "Future targeted", "2099-01-01")
			if _, err := sc.ScanPaths(context.Background(), []string{tc.target}, false, false); err != nil {
				t.Fatalf("ScanPaths(%q): %v", tc.target, err)
			}
			rows := requireUpcomingTestKeys(t, st, upcomingTestKey{season: 1, episode: 2})
			if got := rows[upcomingTestKey{season: 1, episode: 2}].Name; got != "Future targeted" {
				t.Fatalf("targeted NFO name = %q", got)
			}
		})
	}
}

func TestScannerUpcomingMergesRemoteLocalAndCleansRemovedEpisode(t *testing.T) {
	root := t.TempDir()
	writeUpcomingEpisode(t, root, "Shows/Show A/Season 01/Show A S01E02.mkv", "Local duplicate", "2099-01-01")
	writeUpcomingEpisode(t, root, "Shows/Show A/Season 01/Show A S01E03.mkv", "Local only", "2099-01-03")

	var remoteCalls atomic.Int32
	fetcher := newParityFetcher(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/singlesearch/shows") {
			http.NotFound(w, r)
			return
		}
		remoteCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"name":"Show A","premiered":"2020-01-01","status":"Running","genres":[],"rating":{"average":8},"externals":{},"_embedded":{"episodes":[` +
			`{"name":"Remote duplicate","season":1,"number":2,"airdate":"2099-01-01"},` +
			`{"name":"Remote only","season":2,"number":1,"airdate":"2099-02-01"}],"cast":[],"seasons":[]}}`))
	})
	st, libs := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	sc := NewScanner(st, newParityBackend(t, root), fetcher)
	scanOnce(t, sc, false)

	duplicateKey := upcomingTestKey{season: 1, episode: 2}
	localOnlyKey := upcomingTestKey{season: 1, episode: 3}
	remoteOnlyKey := upcomingTestKey{season: 2, episode: 1}
	rows := requireUpcomingTestKeys(t, st, duplicateKey, localOnlyKey, remoteOnlyKey)
	if got := rows[duplicateKey].Name; got != "Remote duplicate" {
		t.Fatalf("duplicate precedence = %q, want remote row preserved", got)
	}
	if got := rows[localOnlyKey].Name; got != "Local only" {
		t.Fatalf("local-only row = %q", got)
	}

	ser := requireItem(t, st, libs["Shows"].ID, "Series", func(*store.Item) bool { return true })
	ser.MetadataFetched = true
	ser.PrimaryImageTag = "already-cached"
	if err := st.UpsertItem(ser); err != nil {
		t.Fatalf("pin series metadata state: %v", err)
	}
	calls := remoteCalls.Load()
	scanOnce(t, sc, false)
	if got := remoteCalls.Load(); got != calls {
		t.Fatalf("unchanged series triggered remote enrichment: calls %d -> %d", calls, got)
	}
	requireUpcomingTestKeys(t, st, duplicateKey, localOnlyKey, remoteOnlyKey)

	removedRel := "Shows/Show A/Season 01/Show A S01E03.mkv"
	for _, rel := range []string{removedRel, upcomingNFORel(removedRel)} {
		if err := os.Remove(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("remove %s: %v", rel, err)
		}
	}
	scanOnce(t, sc, false)
	rows = requireUpcomingTestKeys(t, st, duplicateKey, remoteOnlyKey)
	if got := rows[remoteOnlyKey].Name; got != "Remote only" {
		t.Fatalf("remote-only row lost during local cleanup: %q", got)
	}
}

func TestScannerLocalUpcomingCleansPassedDateAndPreservesRemote(t *testing.T) {
	root := t.TempDir()
	videoRel := "Shows/Show A/Season 01/Show A S01E01.mkv"
	writeUpcomingEpisode(t, root, videoRel, "Future local", "2099-01-01")
	st, libs := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	sc := NewScanner(st, newParityBackend(t, root), newParityFetcher(t, offlineHandler()))
	scanOnce(t, sc, false)

	localKey := upcomingTestKey{season: 1, episode: 1}
	remoteKey := upcomingTestKey{season: 2, episode: 1}
	ser := requireItem(t, st, libs["Shows"].ID, "Series", func(*store.Item) bool { return true })
	if err := st.ReplaceUpcomingForSeries(ser.ID, ser.Name, []store.UpcomingEpisode{{
		SeasonNum: 2, EpisodeNum: 1, Name: "Remote only", AirDate: "2099-02-01",
	}}); err != nil {
		t.Fatalf("seed remote upcoming: %v", err)
	}
	requireUpcomingTestKeys(t, st, localKey, remoteKey)

	writeUpcomingNFO(t, root, videoRel, "Future local", "2024-01-01")
	scanOnce(t, sc, true)
	rows := requireUpcomingTestKeys(t, st, remoteKey)
	if got := rows[remoteKey].Name; got != "Remote only" {
		t.Fatalf("remote row after passed-date cleanup = %q", got)
	}
}

func TestScannerLocalUpcomingPagesPast500(t *testing.T) {
	root := t.TempDir()
	const total = 501
	for i := 1; i <= total; i++ {
		rel := fmt.Sprintf("Shows/Show A/Season 01/Show A S01E%03d.mkv", i)
		writeTree(t, root, rel, bytes.Repeat([]byte("V"), 64))
		if i == total {
			writeUpcomingNFO(t, root, rel, "Future last page", "2099-01-01")
		}
	}
	st, _ := newParityStore(t, store.Library{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"})
	sc := NewScanner(st, newParityBackend(t, root), newParityFetcher(t, offlineHandler()))
	scanOnce(t, sc, false)

	rows := requireUpcomingTestKeys(t, st, upcomingTestKey{season: 1, episode: total})
	if got := rows[upcomingTestKey{season: 1, episode: total}].Name; got != "Future last page" {
		t.Fatalf("last-page NFO name = %q", got)
	}
}
