package store

import (
	"path/filepath"
	"testing"
)

func newUpcomingMergeStore(t *testing.T) (*Store, string) {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	libID := DeterministicID("library:Shows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatalf("SyncLibraries: %v", err)
	}
	seriesID := DeterministicID("series:Shows/Show A")
	if err := st.UpsertItem(&Item{ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Show A"}); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	return st, seriesID
}

func requireUpcomingMergeKeys(t *testing.T, st *Store, want ...[2]int) map[[2]int]UpcomingEpisode {
	t.Helper()
	rows, err := st.ListUpcomingEpisodes(nil, 30, 0)
	if err != nil {
		t.Fatalf("ListUpcomingEpisodes: %v", err)
	}
	got := make(map[[2]int]UpcomingEpisode, len(rows))
	for _, row := range rows {
		got[[2]int{row.SeasonNum, row.EpisodeNum}] = row
	}
	if len(got) != len(want) {
		t.Fatalf("upcoming rows = %+v, want %v", rows, want)
	}
	for _, key := range want {
		if _, ok := got[key]; !ok {
			t.Fatalf("upcoming rows = %+v, missing %v", rows, key)
		}
	}
	return got
}

func TestMergeUpcomingForSeriesDeduplicatesAndCleansOnlyLocal(t *testing.T) {
	st, seriesID := newUpcomingMergeStore(t)
	remote := []UpcomingEpisode{
		{SeasonNum: 1, EpisodeNum: 1, Name: "Remote duplicate", AirDate: "2099-01-01"},
		{SeasonNum: 2, EpisodeNum: 1, Name: "Remote only", AirDate: "2099-02-01"},
	}
	local := []UpcomingEpisode{
		{SeasonNum: 1, EpisodeNum: 1, Name: "Local duplicate", AirDate: "2099-01-01"},
		{SeasonNum: 1, EpisodeNum: 2, Name: "Local stale", AirDate: "2099-01-02"},
	}
	if err := st.MergeUpcomingForSeries(seriesID, "Show A", remote, local); err != nil {
		t.Fatalf("MergeUpcomingForSeries: %v", err)
	}
	duplicateKey := [2]int{1, 1}
	remoteOnlyKey := [2]int{2, 1}
	rows := requireUpcomingMergeKeys(t, st, duplicateKey, remoteOnlyKey, [2]int{1, 2})
	if got := rows[duplicateKey].Name; got != "Remote duplicate" {
		t.Fatalf("duplicate row = %q, want remote metadata preserved", got)
	}

	localFreshKey := [2]int{1, 3}
	if err := st.MergeUpcomingForSeries(seriesID, "Show A", nil, []UpcomingEpisode{{
		SeasonNum: 1, EpisodeNum: 3, Name: "Local fresh", AirDate: "2099-01-03",
	}}); err != nil {
		t.Fatalf("MergeUpcomingForSeries local refresh: %v", err)
	}
	rows = requireUpcomingMergeKeys(t, st, duplicateKey, remoteOnlyKey, localFreshKey)
	if got := rows[remoteOnlyKey].Name; got != "Remote only" {
		t.Fatalf("remote-only row = %q", got)
	}
	if got := rows[localFreshKey].Name; got != "Local fresh" {
		t.Fatalf("local fresh row = %q", got)
	}

	remoteReplacementKey := [2]int{2, 2}
	if err := st.ReplaceUpcomingForSeries(seriesID, "Show A", []UpcomingEpisode{{
		SeasonNum: 2, EpisodeNum: 2, Name: "Remote replacement", AirDate: "2099-02-02",
	}}); err != nil {
		t.Fatalf("ReplaceUpcomingForSeries: %v", err)
	}
	rows = requireUpcomingMergeKeys(t, st, localFreshKey, remoteReplacementKey)
	if got := rows[localFreshKey].Name; got != "Local fresh" {
		t.Fatalf("remote replacement erased local row: %q", got)
	}
}

func TestUpcomingSourceColumnUpgradeDefaultsRemote(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "upcoming.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	libID := DeterministicID("library:Shows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatalf("SyncLibraries: %v", err)
	}
	seriesID := DeterministicID("series:Shows/Show A")
	if err := st.UpsertItem(&Item{ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Show A"}); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	if err := st.ReplaceUpcomingForSeries(seriesID, "Show A", []UpcomingEpisode{{
		SeasonNum: 1, EpisodeNum: 1, Name: "Legacy remote", AirDate: "2099-01-01",
	}}); err != nil {
		t.Fatalf("ReplaceUpcomingForSeries: %v", err)
	}
	if _, err := st.db.Exec(`ALTER TABLE upcoming_episodes DROP COLUMN source`); err != nil {
		_ = st.Close()
		t.Fatalf("simulate legacy schema: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	var source string
	if err := reopened.db.QueryRow(`SELECT source FROM upcoming_episodes WHERE series_id = ?`, seriesID).Scan(&source); err != nil {
		t.Fatalf("source after upgrade: %v", err)
	}
	if source != "remote" {
		t.Fatalf("legacy row source = %q, want remote", source)
	}
	requireUpcomingMergeKeys(t, reopened, [2]int{1, 1})
}
