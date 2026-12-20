package store

import (
	"testing"
)

func TestUpcomingP17HydratesDeterministicLocalItemID(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	libraryID := DeterministicID("library:Shows")
	seriesID := DeterministicID("series:Shows/Show A")
	seasonID := DeterministicID("season:Shows/Show A:S1")
	if err := st.SyncLibraries([]Library{{ID: libraryID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatalf("SyncLibraries: %v", err)
	}
	for _, item := range []*Item{
		{ID: seriesID, LibraryID: libraryID, ParentID: libraryID, Kind: "Series", Name: "Show A"},
		{ID: seasonID, LibraryID: libraryID, ParentID: seriesID, SeriesID: seriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1},
	} {
		if err := st.UpsertItem(item); err != nil {
			t.Fatalf("UpsertItem(%s): %v", item.ID, err)
		}
	}
	firstID := DeterministicID("episode:Shows/Show A/alternate-a.mkv")
	secondID := DeterministicID("episode:Shows/Show A/alternate-b.mkv")
	wantID := firstID
	if secondID < firstID {
		wantID = secondID
	}
	for _, item := range []*Item{
		{ID: firstID, LibraryID: libraryID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "Alternate A", RelPath: "Shows/Show A/alternate-a.mkv", SeasonNum: 1, EpisodeNum: 3},
		{ID: secondID, LibraryID: libraryID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "Alternate B", RelPath: "Shows/Show A/alternate-b.mkv", SeasonNum: 1, EpisodeNum: 3},
	} {
		if err := st.UpsertItem(item); err != nil {
			t.Fatalf("UpsertItem(%s): %v", item.ID, err)
		}
	}
	if err := st.ReplaceUpcomingForSeries(seriesID, "Show A", []UpcomingEpisode{
		{SeasonNum: 1, EpisodeNum: 3, Name: "Local", AirDate: "2099-01-01"},
		{SeasonNum: 2, EpisodeNum: 1, Name: "Remote only", AirDate: "2099-02-01"},
	}); err != nil {
		t.Fatalf("ReplaceUpcomingForSeries: %v", err)
	}

	rows, err := st.ListUpcomingEpisodesPagedP17(nil, 0, 0, 30)
	if err != nil {
		t.Fatalf("ListUpcomingEpisodesPagedP17: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("upcoming rows = %d, want 2", len(rows))
	}
	if rows[0].ItemID != wantID {
		t.Errorf("local ItemID = %q, want deterministic minimum %q", rows[0].ItemID, wantID)
	}
	if rows[1].ItemID != "" {
		t.Errorf("remote-only ItemID = %q, want empty", rows[1].ItemID)
	}

	legacy, err := st.ListUpcomingEpisodes(nil, 30, 0)
	if err != nil {
		t.Fatalf("ListUpcomingEpisodes: %v", err)
	}
	if len(legacy) != 2 || legacy[0].ItemID != wantID || legacy[1].ItemID != "" {
		t.Errorf("legacy hydration = %+v, want local %q and remote-only empty", legacy, wantID)
	}
}
