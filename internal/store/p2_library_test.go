package store

import (
	"errors"
	"testing"
)

func newP2LibraryStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	libA := DeterministicID("library:P2-A")
	libB := DeterministicID("library:P2-B")
	if err := st.SyncLibraries([]Library{
		{ID: libA, Name: "P2 A", CollectionType: "movies", Prefix: "P2-A"},
		{ID: libB, Name: "P2 B", CollectionType: "movies", Prefix: "P2-B"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	return st, libA, libB
}

func p2PutItem(t *testing.T, st *Store, item *Item) {
	t.Helper()
	if err := st.UpsertItem(item); err != nil {
		t.Fatalf("upsert %s: %v", item.ID, err)
	}
}

func p2RowCount(t *testing.T, st *Store, query string, args ...any) int {
	t.Helper()
	var count int
	if err := st.reader().QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return count
}

func TestP2_2DeleteItemsByIDsCleanup(t *testing.T) {
	st, libA, libB := newP2LibraryStore(t)
	user, err := st.CreateUser("p2-delete-user", "", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	seriesID := DeterministicID("p2:series")
	seasonID := DeterministicID("p2:season")
	episodeID := DeterministicID("p2:episode")
	movieID := DeterministicID("p2:movie")
	p2PutItem(t, st, &Item{ID: seriesID, LibraryID: libA, ParentID: libA, Kind: "Series", Name: "Series"})
	p2PutItem(t, st, &Item{ID: seasonID, LibraryID: libA, ParentID: seriesID, SeriesID: seriesID, Kind: "Season", Name: "Season 1"})
	p2PutItem(t, st, &Item{ID: episodeID, LibraryID: libA, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "Pilot"})
	p2PutItem(t, st, &Item{ID: movieID, LibraryID: libB, ParentID: libB, Kind: "Movie", Name: "Movie"})
	if err := st.ReplaceMediaStreams(episodeID, []MediaStream{{StreamIndex: 0, StreamType: "Video", Codec: "avc"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO user_data(user_id, item_id) VALUES(?, ?)`, user.ID, episodeID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO watch_history(user_id, item_id, item_name, watched_at) VALUES(?, ?, ?, ?)`, user.ID, episodeID, "Pilot", 1); err != nil {
		t.Fatal(err)
	}

	removed, err := st.DeleteItemsByIDsWithRemoved([]string{seriesID})
	if err != nil {
		t.Fatalf("delete series: %v", err)
	}
	if len(removed) != 3 {
		t.Fatalf("removed IDs = %v, want series, season and episode", removed)
	}
	for _, id := range []string{seriesID, seasonID, episodeID} {
		if _, err := st.GetItem(id, "", false); !errors.Is(err, ErrNotFound) {
			t.Fatalf("GetItem(%s) error = %v, want ErrNotFound", id, err)
		}
	}
	if _, err := st.GetItem(movieID, "", false); err != nil {
		t.Fatalf("unrelated movie was deleted: %v", err)
	}
	for _, query := range []string{
		`SELECT COUNT(*) FROM media_streams WHERE item_id = ?`,
		`SELECT COUNT(*) FROM user_data WHERE item_id = ?`,
		`SELECT COUNT(*) FROM watch_history WHERE item_id = ?`,
	} {
		if got := p2RowCount(t, st, query, episodeID); got != 0 {
			t.Fatalf("%s left %d rows", query, got)
		}
	}
	if got := p2RowCount(t, st, `SELECT COUNT(*) FROM items WHERE id = ?`, movieID); got != 1 {
		t.Fatalf("unrelated movie count = %d", got)
	}
}

func TestP2_2YearsACLAndPaging(t *testing.T) {
	st, libA, libB := newP2LibraryStore(t)
	p2PutItem(t, st, &Item{ID: DeterministicID("p2:year-2024-a"), LibraryID: libA, ParentID: libA, Kind: "Movie", Name: "A", Year: 2024, OfficialRating: "PG-13"})
	p2PutItem(t, st, &Item{ID: DeterministicID("p2:year-2023-a"), LibraryID: libA, ParentID: libA, Kind: "Movie", Name: "B", Year: 2023, OfficialRating: "R"})
	p2PutItem(t, st, &Item{ID: DeterministicID("p2:year-2024-b"), LibraryID: libB, ParentID: libB, Kind: "Movie", Name: "C", Year: 2024, OfficialRating: "PG"})
	p2PutItem(t, st, &Item{ID: DeterministicID("p2:year-2022-a"), LibraryID: libA, ParentID: libA, Kind: "Series", Name: "D", Year: 2022})

	years, total, err := st.ListYears(P2LibraryQuery{AllowedLibraryIDs: []string{libA}, MaxParentalRating: 7})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(years) != 2 || years[0] != 2024 || years[1] != 2022 {
		t.Fatalf("scoped years = %v total %d, want [2024 2022] total 2", years, total)
	}
	if _, err := st.GetYearItem(2023, P2LibraryQuery{AllowedLibraryIDs: []string{libA}, MaxParentalRating: 7}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restricted year error = %v, want ErrNotFound", err)
	}
	yearItem, err := st.GetYearItem(2024, P2LibraryQuery{AllowedLibraryIDs: []string{libA}, MaxParentalRating: 7})
	if err != nil {
		t.Fatal(err)
	}
	if yearItem.ID != DeterministicID("year:2024") || yearItem.Kind != "Year" || yearItem.Name != "2024" {
		t.Fatalf("year item = %+v", yearItem)
	}

	years, total, err = st.ListYears(P2LibraryQuery{AllowedLibraryIDs: []string{DenyAllLibrariesID}})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(years) != 0 {
		t.Fatalf("deny-all years = %v total %d", years, total)
	}
	years, total, err = st.ListYears(P2LibraryQuery{SortOrder: "Ascending", StartIndex: 1, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(years) != 1 || years[0] != 2023 {
		t.Fatalf("paged ascending years = %v total %d", years, total)
	}
}

func TestP2_2TrailersAndSimilarScope(t *testing.T) {
	st, libA, libB := newP2LibraryStore(t)
	baseID := DeterministicID("p2:trailer-base")
	trailerID := DeterministicID("p2:trailer-child")
	similarID := DeterministicID("p2:trailer-similar")
	otherID := DeterministicID("p2:trailer-other")
	restrictedID := DeterministicID("p2:trailer-restricted")
	p2PutItem(t, st, &Item{ID: baseID, LibraryID: libA, ParentID: libA, Kind: "Movie", Name: "Base", Year: 2024, Genres: []string{"Drama"}, Studios: []string{"Studio"}})
	p2PutItem(t, st, &Item{ID: trailerID, LibraryID: libA, ParentID: baseID, SeriesID: baseID, Kind: "Trailer", Name: "Base trailer", Year: 2024})
	p2PutItem(t, st, &Item{ID: similarID, LibraryID: libA, ParentID: libA, Kind: "Movie", Name: "Similar", Year: 2024, Genres: []string{"Drama"}, Studios: []string{"Studio"}})
	p2PutItem(t, st, &Item{ID: otherID, LibraryID: libA, ParentID: libA, Kind: "Movie", Name: "Other", Year: 1990, Genres: []string{"Comedy"}})
	p2PutItem(t, st, &Item{ID: restrictedID, LibraryID: libB, ParentID: libB, Kind: "Movie", Name: "Restricted", Year: 2024, Genres: []string{"Drama"}, Studios: []string{"Studio"}})

	items, total, err := st.ListTrailerItems(P2LibraryQuery{AllowedLibraryIDs: []string{libA}, MaxParentalRating: 7})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("trailer items = %+v total %d, want base and trailer", items, total)
	}
	seen := map[string]bool{}
	for _, item := range items {
		seen[item.ID] = true
	}
	if !seen[baseID] || !seen[trailerID] || seen[otherID] || seen[restrictedID] {
		t.Fatalf("trailer scope IDs = %v", seen)
	}
	items, _, err = st.ListTrailerItems(P2LibraryQuery{AllowedLibraryIDs: []string{libA}, IncludeKinds: []string{"Trailer"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != trailerID {
		t.Fatalf("trailer-only items = %+v", items)
	}

	base, err := st.GetItem(baseID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	similar, err := st.SimilarTrailers(base, P2LibraryQuery{AllowedLibraryIDs: []string{libA}, MaxParentalRating: 7, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	seen = map[string]bool{}
	for _, item := range similar {
		seen[item.ID] = true
	}
	if !seen[similarID] || seen[baseID] || seen[restrictedID] || seen[otherID] {
		t.Fatalf("similar IDs = %v", seen)
	}
	if _, err := st.SimilarTrailers(base, P2LibraryQuery{AllowedLibraryIDs: []string{libB}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("restricted base error = %v, want ErrNotFound", err)
	}
}
