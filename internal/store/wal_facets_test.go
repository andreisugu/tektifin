package store

import (
	"database/sql"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// ---------- reader pool ----------

// walFixture is a small file-backed library: the only shape a separate reader
// pool can be opened against.
type walFixture struct {
	st    *Store
	path  string
	libID string
	user  *User
	items []*Item
}

func newWALFixture(t *testing.T) *walFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wal.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	libID := DeterministicID("library:WAL")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "WAL", CollectionType: "movies", Prefix: "WAL"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	u, err := st.CreateUser("wal-reader", "wal-pass-1", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	fx := &walFixture{st: st, path: path, libID: libID, user: u}
	for i := 0; i < 6; i++ {
		it := &Item{
			ID:        DeterministicID(fmt.Sprintf("movie:WAL/Movie %02d", i)),
			LibraryID: libID, ParentID: libID, Kind: "Movie",
			Name:   fmt.Sprintf("Movie %02d", i),
			Genres: []string{"Drama"},
			Year:   2000 + i,
		}
		if i%2 == 0 {
			it.Genres = append(it.Genres, "Comedy")
		}
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert movie %d: %v", i, err)
		}
		fx.items = append(fx.items, it)
	}
	return fx
}

func TestFileStoreOpensSeparateReadOnlyPool(t *testing.T) {
	fx := newWALFixture(t)
	st := fx.st

	if st.rdb == nil || st.rdb == st.db {
		t.Fatal("file-backed store did not open a separate reader pool")
	}
	// Reads work through the reader pool…
	if genres, err := st.ListGenres(""); err != nil || len(genres) == 0 {
		t.Fatalf("ListGenres through reader pool: %v %v", genres, err)
	}
	// …and it refuses writes, so a stray write path cannot corrupt the DB through it.
	if _, err := st.rdb.Exec(`INSERT INTO meta_kv(key, value) VALUES('ro-probe', 'x')`); err == nil {
		t.Fatal("reader pool accepted a write; the pool must be read-only")
	}
	if _, err := st.rdb.Exec(`DELETE FROM items`); err == nil {
		t.Fatal("reader pool accepted a delete; the pool must be read-only")
	}

	// An in-memory database cannot be reopened by a second pool, so readers share
	// the writer handle instead of silently reading an empty database.
	mem, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open :memory: store: %v", err)
	}
	defer mem.Close()
	if mem.rdb != mem.db {
		t.Fatal(":memory: store must alias its reader pool to the writer handle")
	}
	if err := mem.SetMeta("probe", "1"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if v, err := mem.GetMeta("probe"); err != nil || v != "1" {
		t.Fatalf("GetMeta through aliased pool = %q, %v", v, err)
	}
}

func TestReadersRunConcurrentlyWithWriter(t *testing.T) {
	fx := newWALFixture(t)
	st := fx.st

	const readers, readOps, writerOps = 8, 12, 40

	start := make(chan struct{})
	errs := make(chan error, readers+1)
	var wg sync.WaitGroup

	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			<-start
			for i := 0; i < readOps; i++ {
				if _, _, err := st.QueryItems(ItemFilter{IncludeKinds: []string{"Movie"}, Genres: []string{"Drama"}, Limit: 50}); err != nil {
					errs <- fmt.Errorf("reader %d QueryItems: %w", r, err)
					return
				}
				base := fx.items[i%len(fx.items)]
				if _, err := st.GetItem(base.ID, fx.user.ID, false); err != nil {
					errs <- fmt.Errorf("reader %d GetItem: %w", r, err)
					return
				}
				if _, err := st.ListGenres(""); err != nil {
					errs <- fmt.Errorf("reader %d ListGenres: %w", r, err)
					return
				}
				if _, err := st.SimilarItems(fx.user.ID, base, nil, 8, 0); err != nil {
					errs <- fmt.Errorf("reader %d SimilarItems: %w", r, err)
					return
				}
			}
		}(r)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < writerOps; i++ {
			it := &Item{
				ID:        DeterministicID(fmt.Sprintf("movie:WAL/Ingest %02d", i)),
				LibraryID: fx.libID, ParentID: fx.libID, Kind: "Movie",
				Name:   fmt.Sprintf("Ingest %02d", i),
				Genres: []string{"Drama"},
				Year:   1990 + i,
			}
			if err := st.UpsertItem(it); err != nil {
				errs <- fmt.Errorf("writer UpsertItem %d: %w", i, err)
				return
			}
			if _, err := st.UpdateProgress(fx.user.ID, fx.items[i%len(fx.items)].ID, int64(600+i)*10_000_000, false); err != nil {
				errs <- fmt.Errorf("writer UpdateProgress %d: %w", i, err)
				return
			}
		}
	}()

	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err == nil {
			continue
		}
		if msg := err.Error(); strings.Contains(msg, "database is locked") || strings.Contains(msg, "SQLITE_BUSY") {
			t.Fatalf("concurrent access hit write contention: %v", err)
		}
		t.Fatalf("concurrent access failed: %v", err)
	}

	// The writer's rows must be visible to readers on the other pool.
	items, total, err := st.QueryItems(ItemFilter{Genres: []string{"Drama"}, Limit: 500})
	if err != nil {
		t.Fatalf("QueryItems after concurrency: %v", err)
	}
	if total != len(items) || total < writerOps {
		t.Fatalf("reader pool missed writer rows: total=%d len=%d", total, len(items))
	}
}

// ---------- query plans ----------

func TestFacetQueriesUseLookupIndexes(t *testing.T) {
	fx := newWALFixture(t)
	db := fx.st.reader()

	plan := explainPlan(t, db, `SELECT name FROM item_people WHERE person_id = ? LIMIT 1`, DeterministicID("person:bob"))
	if !planContains(plan, "idx_item_people_pid") {
		t.Fatalf("FindPersonByID does not use idx_item_people_pid: %v", plan)
	}

	// The predicates below are composed by the same helper QueryItems uses, so a
	// facet filter that regressed to a JSON scan would fail here.
	cases := []struct {
		label, table, column, index string
		values                      []string
	}{
		{"genres", "item_genres", "genre_lower", "idx_item_genres_lookup", []string{"Drama"}},
		{"studios", "item_studios", "studio_lower", "idx_item_studios_lookup", []string{"Studio A"}},
		{"tags", "item_tags", "tag_lower", "idx_item_tags_lookup", []string{"classic"}},
		{"person", "item_people", "name_lower", "idx_item_people_name", []string{"Bob"}},
	}
	for _, c := range cases {
		args := []any{}
		pred := facetIn(c.table, c.column, c.values, &args)
		if strings.Contains(pred, "_json") || strings.Contains(pred, "LIKE") {
			t.Fatalf("%s filter fell back to a JSON scan: %s", c.label, pred)
		}
		q := selectItemCols + ` FROM items i WHERE i.library_id = ? AND i.kind IN ('Series', 'Movie') AND ` +
			pred + ` ORDER BY i.sort_name ASC LIMIT 100`
		plan := explainPlan(t, db, q, append([]any{fx.libID}, args...)...)
		if !planContains(plan, c.index) {
			t.Errorf("%s filter does not use %s: %v", c.label, c.index, plan)
		}
	}

	q, args := similarItemsQuery(fx.items[0], []string{fx.libID}, 0)
	plan = explainPlan(t, db, q, append(args, similarMinScore, 12)...)
	if !planContains(plan, "idx_item_genres_lookup") {
		t.Fatalf("SimilarItems does not use idx_item_genres_lookup: %v", plan)
	}
	if planContains(plan, "SCAN items") {
		t.Fatalf("SimilarItems scans the whole items table: %v", plan)
	}
}

// ---------- facet lifecycle ----------

func facetRowCount(t *testing.T, st *Store, table, itemID string) int {
	t.Helper()
	var n int
	if err := st.reader().QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE item_id = ?`, itemID).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func queryTotal(t *testing.T, st *Store, f ItemFilter) int {
	t.Helper()
	items, total, err := st.QueryItems(f)
	if err != nil {
		t.Fatalf("QueryItems(%+v): %v", f, err)
	}
	if total != len(items) {
		t.Fatalf("QueryItems(%+v) reported total %d for %d items", f, total, len(items))
	}
	return total
}

func TestFacetsFollowUpsertUpdateAndDelete(t *testing.T) {
	fx := newWALFixture(t)
	st := fx.st

	seriesID := DeterministicID("series:WAL/Facet Series")
	series := &Item{
		ID: seriesID, LibraryID: fx.libID, ParentID: fx.libID, Kind: "Series",
		Name:    "Facet Series",
		Genres:  []string{"Noir", "Crime", "  noir  "},
		Studios: []string{"Studio Z"},
		Tags:    []string{"neo-noir"},
		People:  []Person{{Name: "Bob", Role: "Hero", Type: "Actor"}},
		Year:    2001,
	}
	if err := st.UpsertItem(series); err != nil {
		t.Fatalf("upsert series: %v", err)
	}

	// Duplicate and whitespace-padded values collapse onto one row each.
	if got := facetRowCount(t, st, "item_genres", seriesID); got != 2 {
		t.Fatalf("item_genres rows = %d, want 2", got)
	}
	for _, f := range []ItemFilter{
		{Genres: []string{"Noir"}},
		{Genre: "noir"},
		{Studios: []string{"Studio Z"}},
		{Studio: "studio z"},
		{Tags: []string{"neo-noir"}},
		{Tag: "NEO-NOIR"},
		{Person: "bob"},
		{Person: "BOB"},
	} {
		if got := queryTotal(t, st, f); got != 1 {
			t.Fatalf("QueryItems(%+v) matched %d items, want 1", f, got)
		}
	}

	genres, err := st.ListGenres("")
	if err != nil {
		t.Fatalf("ListGenres: %v", err)
	}
	if !contains(genres, "Noir") || !contains(genres, "Crime") {
		t.Fatalf("ListGenres = %v, want Noir and Crime", genres)
	}
	studios, err := st.ListStudios("")
	if err != nil {
		t.Fatalf("ListStudios: %v", err)
	}
	if !contains(studios, "Studio Z") {
		t.Fatalf("ListStudios = %v, want Studio Z", studios)
	}
	people, err := st.ListPeople("bo", 20)
	if err != nil {
		t.Fatalf("ListPeople: %v", err)
	}
	if len(people) != 1 || people[0].Name != "Bob" || people[0].Role != "Hero" {
		t.Fatalf("ListPeople = %+v, want Bob/Hero", people)
	}
	if name := st.FindPersonByID(DeterministicID("person:bob")); name != "Bob" {
		t.Fatalf("FindPersonByID = %q, want Bob", name)
	}
	if name := st.FindGenreByID(DeterministicID("genre:noir")); name != "Noir" {
		t.Fatalf("FindGenreByID = %q, want Noir", name)
	}
	if name := st.FindStudioByID(DeterministicID("studio:studio z")); name != "Studio Z" {
		t.Fatalf("FindStudioByID = %q, want Studio Z", name)
	}

	filterOptions, err := st.GetFilterOptions(fx.libID)
	if err != nil {
		t.Fatalf("GetFilterOptions: %v", err)
	}
	if !contains(filterOptions.Genres, "Noir") {
		t.Fatalf("GetFilterOptions genres = %v, want Noir", filterOptions.Genres)
	}
	if !contains(filterOptions.Tags, "neo-noir") {
		t.Fatalf("GetFilterOptions tags = %v, want neo-noir", filterOptions.Tags)
	}
	if !containsInt(filterOptions.Years, 2001) {
		t.Fatalf("GetFilterOptions years = %v, want 2001", filterOptions.Years)
	}
	if len(filterOptions.Years) == 0 || filterOptions.Years[0] != 2005 {
		t.Fatalf("GetFilterOptions years are not newest-first: %v", filterOptions.Years)
	}

	// Updating the item with fewer facets must not leave stale rows behind.
	series.Genres = []string{"Cryptic"}
	series.Studios = nil
	series.Tags = nil
	series.People = nil
	if err := st.UpsertItem(series); err != nil {
		t.Fatalf("re-upsert series: %v", err)
	}
	if got := facetRowCount(t, st, "item_genres", seriesID); got != 1 {
		t.Fatalf("item_genres rows after update = %d, want 1", got)
	}
	if got := facetRowCount(t, st, "item_studios", seriesID); got != 0 {
		t.Fatalf("item_studios rows after update = %d, want 0", got)
	}
	if got := facetRowCount(t, st, "item_tags", seriesID); got != 0 {
		t.Fatalf("item_tags rows after update = %d, want 0", got)
	}
	if got := facetRowCount(t, st, "item_people", seriesID); got != 0 {
		t.Fatalf("item_people rows after update = %d, want 0", got)
	}
	for _, f := range []ItemFilter{
		{Genres: []string{"Noir"}},
		{Studios: []string{"Studio Z"}},
		{Tags: []string{"neo-noir"}},
		{Person: "bob"},
	} {
		if got := queryTotal(t, st, f); got != 0 {
			t.Fatalf("stale facet still matches: QueryItems(%+v) = %d", f, got)
		}
	}
	if name := st.FindPersonByID(DeterministicID("person:bob")); name != "" {
		t.Fatalf("FindPersonByID kept a removed person: %q", name)
	}
	if got := queryTotal(t, st, ItemFilter{Genres: []string{"Cryptic"}}); got != 1 {
		t.Fatalf("new genre matched %d items, want 1", got)
	}

	// ON DELETE CASCADE must remove every facet row of a deleted item.
	if err := st.DeleteItems([]string{seriesID}); err != nil {
		t.Fatalf("delete item: %v", err)
	}
	for _, table := range []string{"item_genres", "item_studios", "item_tags", "item_people"} {
		if got := facetRowCount(t, st, table, seriesID); got != 0 {
			t.Fatalf("%s kept %d rows after the item was deleted", table, got)
		}
	}
	if got := queryTotal(t, st, ItemFilter{Genres: []string{"Cryptic"}}); got != 0 {
		t.Fatalf("deleted item's genre still matches: %d", got)
	}
}

func TestFacetBackfillOnLegacyDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	libID := DeterministicID("library:Legacy")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Legacy", CollectionType: "movies", Prefix: "Legacy"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	seriesID := DeterministicID("series:Legacy/Old Show")
	if err := st.UpsertItem(&Item{
		ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Old Show",
		Genres: []string{"Drama", "Mystery"}, Studios: []string{"Legacy Studio"}, Tags: []string{"vintage"},
		People: []Person{{Name: "Alice", Role: "Lead", Type: "Actor"}}, Year: 1999,
	}); err != nil {
		t.Fatalf("upsert legacy series: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Rewind the database to what a pre-facet build left behind: JSON columns
	// populated, facet tables absent, backfill marker unset.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("reopen raw: %v", err)
	}
	for _, table := range []string{"item_genres", "item_studios", "item_tags", "item_people"} {
		if _, err := raw.Exec(`DROP TABLE ` + table); err != nil {
			raw.Close()
			t.Fatalf("drop %s: %v", table, err)
		}
	}
	if _, err := raw.Exec(`DELETE FROM meta_kv WHERE key = ?`, facetBackfillKey); err != nil {
		raw.Close()
		t.Fatalf("clear backfill marker: %v", err)
	}
	// A distinctive timestamp proves the backfill never touches items.updated_at.
	if _, err := raw.Exec(`UPDATE items SET updated_at = 12345`); err != nil {
		raw.Close()
		t.Fatalf("pin updated_at: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	upgraded, err := Open(path)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer upgraded.Close()

	for _, table := range []string{"item_genres", "item_studios", "item_tags", "item_people"} {
		if got := facetRowCount(t, upgraded, table, seriesID); got == 0 {
			t.Fatalf("%s was not backfilled", table)
		}
	}
	if got := facetRowCount(t, upgraded, "item_genres", seriesID); got != 2 {
		t.Fatalf("item_genres backfilled %d rows, want 2", got)
	}
	if name := upgraded.FindPersonByID(DeterministicID("person:alice")); name != "Alice" {
		t.Fatalf("backfilled person lookup = %q, want Alice", name)
	}
	if name := upgraded.FindGenreByID(DeterministicID("genre:mystery")); name != "Mystery" {
		t.Fatalf("backfilled genre lookup = %q, want Mystery", name)
	}
	if got := queryTotal(t, upgraded, ItemFilter{Genres: []string{"Mystery"}, Studios: []string{"Legacy Studio"}}); got != 1 {
		t.Fatalf("backfilled facets matched %d items, want 1", got)
	}
	var updatedAt int64
	if err := upgraded.reader().QueryRow(`SELECT updated_at FROM items WHERE id = ?`, seriesID).Scan(&updatedAt); err != nil {
		t.Fatalf("read updated_at: %v", err)
	}
	if updatedAt != 12345 {
		t.Fatalf("backfill rewrote items.updated_at: got %d, want 12345", updatedAt)
	}
	if marker, err := upgraded.GetMeta(facetBackfillKey); err != nil || marker != "1" {
		t.Fatalf("backfill marker = %q, %v", marker, err)
	}
	if err := upgraded.Close(); err != nil {
		t.Fatalf("close upgraded store: %v", err)
	}

	// A second open must not duplicate facet rows.
	again, err := Open(path)
	if err != nil {
		t.Fatalf("reopen store again: %v", err)
	}
	defer again.Close()
	if got := facetRowCount(t, again, "item_genres", seriesID); got != 2 {
		t.Fatalf("re-run backfill duplicated genres: %d rows", got)
	}
	if got := facetRowCount(t, again, "item_people", seriesID); got != 1 {
		t.Fatalf("re-run backfill duplicated people: %d rows", got)
	}
}

// ---------- api key revocation ----------

func TestAPIKeyTokenIDRevocation(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	u, err := st.CreateUser("key-owner", "key-pass-1", true, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	sess, err := st.CreateSession(u.ID, "Seerr", "Script", "device-key", "1.0", true, "seerr")
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}

	id := TokenID(sess.Token)
	if len(id) != 16 {
		t.Fatalf("TokenID length = %d, want 16", len(id))
	}
	if id == sess.Token || strings.Contains(id, sess.Token) {
		t.Fatal("TokenID leaked the raw token")
	}
	if _, err := hex.DecodeString(id); err != nil {
		t.Fatalf("TokenID is not hex: %q", id)
	}
	if again := TokenID(sess.Token); again != id {
		t.Fatalf("TokenID is not deterministic: %q != %q", again, id)
	}
	if other := TokenID(sess.Token + "x"); other == id {
		t.Fatal("TokenID collision for differing tokens")
	}

	keys, err := st.ListAPIKeys()
	if err != nil || len(keys) != 1 || keys[0].Token != sess.Token {
		t.Fatalf("ListAPIKeys = %+v, %v", keys, err)
	}

	if err := st.DeleteAPIKeyByID(""); err != ErrNotFound {
		t.Fatalf("DeleteAPIKeyByID(\"\") = %v, want ErrNotFound", err)
	}
	if err := st.DeleteAPIKeyByID("0000000000000000"); err != ErrNotFound {
		t.Fatalf("DeleteAPIKeyByID(unknown) = %v, want ErrNotFound", err)
	}

	if err := st.DeleteAPIKeyByID(id); err != nil {
		t.Fatalf("DeleteAPIKeyByID(hash id): %v", err)
	}
	if _, _, err := st.LookupSession(sess.Token); err != ErrNotFound {
		t.Fatalf("revoked key still authenticates: %v", err)
	}
	if keys, err := st.ListAPIKeys(); err != nil || len(keys) != 0 {
		t.Fatalf("revoked key still listed: %+v, %v", keys, err)
	}

	// Revoking by the raw token keeps working for callers that already hold it.
	rawKey, err := st.CreateSession(u.ID, "Seerr", "Script", "device-key-2", "1.0", true, "seerr-2")
	if err != nil {
		t.Fatalf("create second api key: %v", err)
	}
	if err := st.DeleteAPIKeyByID(rawKey.Token); err != nil {
		t.Fatalf("DeleteAPIKeyByID(raw token): %v", err)
	}
	if _, _, err := st.LookupSession(rawKey.Token); err != ErrNotFound {
		t.Fatalf("raw-token revocation left the key usable: %v", err)
	}
}

func contains(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func containsInt(values []int, want int) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
