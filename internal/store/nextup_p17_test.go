package store

import "testing"

func nextUpP17IDs(items []*Item) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

func nextUpP17RequireIDs(t *testing.T, items []*Item, total int, wantTotal int, wantIDs ...string) {
	t.Helper()
	got := nextUpP17IDs(items)
	if total != wantTotal || len(got) != len(wantIDs) {
		t.Fatalf("NextUp page IDs/total = %v/%d, want %v/%d", got, total, wantIDs, wantTotal)
	}
	for i := range wantIDs {
		if got[i] != wantIDs[i] {
			t.Fatalf("NextUp page IDs = %v, want %v", got, wantIDs)
		}
	}
}

func TestNextUpPagedP17ResumableScopeAndLegacyParity(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	user, err := st.CreateUser("nextup-p17", "password", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateUser("nextup-p17-other", "password", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	libA := DeterministicID("library:NextUpA")
	libB := DeterministicID("library:NextUpB")
	if err := st.SyncLibraries([]Library{
		{ID: libA, Name: "NextUpA", CollectionType: "tvshows", Prefix: "NextUpA"},
		{ID: libB, Name: "NextUpB", CollectionType: "tvshows", Prefix: "NextUpB"},
	}); err != nil {
		t.Fatal(err)
	}

	seriesIDs := make(map[string]string)
	episodeIDs := make(map[string][]string)
	for _, libraryID := range []string{libA, libB} {
		seriesID := DeterministicID("series:" + libraryID)
		seasonID := DeterministicID("season:" + libraryID)
		seriesIDs[libraryID] = seriesID
		if err := st.UpsertItem(&Item{ID: seriesID, LibraryID: libraryID, ParentID: libraryID, Kind: "Series", Name: "Series " + libraryID}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertItem(&Item{ID: seasonID, LibraryID: libraryID, ParentID: seriesID, SeriesID: seriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1}); err != nil {
			t.Fatal(err)
		}
		for episode := 1; episode <= 3; episode++ {
			episodeID := DeterministicID("episode:" + libraryID + ":" + string(rune('0'+episode)))
			episodeIDs[libraryID] = append(episodeIDs[libraryID], episodeID)
			if err := st.UpsertItem(&Item{
				ID: episodeID, LibraryID: libraryID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID,
				Kind: "Episode", Name: "Episode", SeasonNum: 1, EpisodeNum: episode,
			}); err != nil {
				t.Fatal(err)
			}
		}
		position := int64(0)
		played := true
		lastPlayed := int64(100)
		if libraryID == libB {
			lastPlayed = 200
		}
		if _, err := st.UpdateUserData(user.ID, episodeIDs[libraryID][0], &position, &played, nil, nil, &lastPlayed); err != nil {
			t.Fatal(err)
		}
		position = 50
		played = false
		lastPlayed++
		if _, err := st.UpdateUserData(user.ID, episodeIDs[libraryID][1], &position, &played, nil, nil, &lastPlayed); err != nil {
			t.Fatal(err)
		}
	}

	items, total, err := st.NextUpItemsPagedP17(user.ID, "", "", []string{libA}, 0, 0, 20, false, true)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, items, total, 1, episodeIDs[libA][2])
	legacy, _, err := st.NextUpItems(user.ID, "", "", []string{libA}, 20, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, legacy, len(legacy), 1, episodeIDs[libA][2])

	items, total, err = st.NextUpItemsPagedP17(user.ID, "", "", []string{libA}, 0, 0, 20, true, true)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, items, total, 1, episodeIDs[libA][1])
	items, total, err = st.NextUpItemsPagedP17(user.ID, libB, "", nil, 0, 0, 20, false, true)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, items, total, 1, episodeIDs[libB][2])
	items, total, err = st.NextUpItemsPagedP17(user.ID, libB, "", []string{libA}, 0, 0, 20, false, true)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, items, total, 0)

	items, total, err = st.NextUpItemsPagedP17(user.ID, "", "", []string{libA}, 0, 0, 0, false, true)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, items, total, 1)
	items, total, err = st.NextUpItemsPagedP17(user.ID, "", "", []string{libA}, 0, 0, 1, false, false)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, items, total, 0, episodeIDs[libA][2])

	items, total, err = st.NextUpItemsPagedP17(other.ID, "", seriesIDs[libA], nil, 0, 0, 20, false, true)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, items, total, 1, episodeIDs[libA][0])
	legacy, _, err = st.NextUpItems(other.ID, "", seriesIDs[libA], nil, 20, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, legacy, len(legacy), 1, episodeIDs[libA][0])

	capped, err := st.GetItem(episodeIDs[libA][2], "", false)
	if err != nil {
		t.Fatal(err)
	}
	capped.OfficialRating = "TV-MA"
	if err := st.UpsertItem(capped); err != nil {
		t.Fatal(err)
	}
	items, total, err = st.NextUpItemsPagedP17(user.ID, "", "", []string{libA}, RatingLevel("TV-14"), 0, 20, false, true)
	if err != nil {
		t.Fatal(err)
	}
	nextUpP17RequireIDs(t, items, total, 0)
}

func TestNextUpPagedP17TieOrdersBySeriesSortName(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	user, err := st.CreateUser("nextup-p17-tie", "password", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	libraryID := DeterministicID("library:NextUpTie")
	if err := st.SyncLibraries([]Library{{ID: libraryID, Name: "NextUpTie", CollectionType: "tvshows", Prefix: "NextUpTie"}}); err != nil {
		t.Fatal(err)
	}

	// ID order is Zulu then Alpha; official's equal-recency order is the reverse.
	for _, seed := range []struct {
		seriesID string
		name     string
	}{
		{seriesID: "00000000000000000000000000000001", name: "Zulu"},
		{seriesID: "ffffffffffffffffffffffffffffffff", name: "Alpha"},
	} {
		seasonID := DeterministicID("season:" + seed.seriesID)
		episode1ID := DeterministicID("episode:" + seed.seriesID + ":1")
		episode2ID := DeterministicID("episode:" + seed.seriesID + ":2")
		for _, item := range []*Item{
			{ID: seed.seriesID, LibraryID: libraryID, ParentID: libraryID, Kind: "Series", Name: seed.name},
			{ID: seasonID, LibraryID: libraryID, ParentID: seed.seriesID, SeriesID: seed.seriesID, Kind: "Season", Name: "Season 1", SeasonNum: 1},
			{ID: episode1ID, LibraryID: libraryID, ParentID: seasonID, SeriesID: seed.seriesID, SeasonID: seasonID, Kind: "Episode", Name: seed.name + " E1", SeasonNum: 1, EpisodeNum: 1},
			{ID: episode2ID, LibraryID: libraryID, ParentID: seasonID, SeriesID: seed.seriesID, SeasonID: seasonID, Kind: "Episode", Name: seed.name + " E2", SeasonNum: 1, EpisodeNum: 2},
		} {
			if err := st.UpsertItem(item); err != nil {
				t.Fatal(err)
			}
		}
		position := int64(0)
		played := true
		lastPlayed := int64(0)
		if _, err := st.UpdateUserData(user.ID, episode1ID, &position, &played, nil, nil, &lastPlayed); err != nil {
			t.Fatal(err)
		}
	}

	items, total, err := st.NextUpItemsPagedP17(user.ID, "", "", nil, 0, 0, 20, false, true)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(items) != 2 || items[0].Name != "Alpha E2" || items[1].Name != "Zulu E2" {
		t.Fatalf("equal-recency NextUp = total %d items %+v, want Alpha E2 then Zulu E2", total, nextUpP17IDs(items))
	}
}
