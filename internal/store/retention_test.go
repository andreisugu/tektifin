package store

import (
	"testing"
)

// TestPruneStaleSessions pins the sessions retention rule: an idle login session
// is deleted once it is older than the limit, while API keys (long-lived
// credentials, not logins) and recently active sessions always survive.
func TestPruneStaleSessions(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, err := st.CreateUser("alice", "pass-one", true, "auto")
	if err != nil {
		t.Fatal(err)
	}

	stale, err := st.CreateSession(u.ID, "Fladder", "OldPhone", "dev-old", "0.7.0", false, "")
	if err != nil {
		t.Fatalf("create stale session: %v", err)
	}
	fresh, err := st.CreateSession(u.ID, "Fladder", "NewPhone", "dev-new", "0.7.0", false, "")
	if err != nil {
		t.Fatalf("create fresh session: %v", err)
	}
	apiKey, err := st.CreateSession(u.ID, "Seerr", "Server", "", "1.0", true, "automation")
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}

	// Backdate the login session past the retention limit, and the API key even
	// further: the key must still be there afterwards.
	cutoff := nowUnix() - staleSessionMaxAge
	if _, err := st.db.Exec(`UPDATE sessions SET last_seen_at = ? WHERE token = ?`, cutoff-1, stale.Token); err != nil {
		t.Fatalf("age stale session: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE sessions SET last_seen_at = ? WHERE token = ?`, cutoff-10*staleSessionMaxAge, apiKey.Token); err != nil {
		t.Fatalf("age api key: %v", err)
	}

	removed, err := st.PruneStaleSessions(staleSessionMaxAge)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if removed != 1 {
		t.Fatalf("pruned %d sessions, want exactly the 1 stale login", removed)
	}
	if _, _, err := st.LookupSession(stale.Token); err == nil {
		t.Fatal("stale login session survived the prune")
	}
	if _, _, err := st.LookupSession(apiKey.Token); err != nil {
		t.Fatalf("api key was pruned: %v", err)
	}
	if _, _, err := st.LookupSession(fresh.Token); err != nil {
		t.Fatalf("fresh session was pruned: %v", err)
	}

	// A second prune is a no-op: retention is idempotent.
	if again, err := st.PruneStaleSessions(staleSessionMaxAge); err != nil || again != 0 {
		t.Fatalf("second prune removed %d sessions (err=%v), want 0", again, err)
	}
	// A non-positive limit must never delete anything.
	if none, err := st.PruneStaleSessions(0); err != nil || none != 0 {
		t.Fatalf("prune(0) removed %d sessions (err=%v), want 0", none, err)
	}
}

// TestPropagateSeriesParentalRating pins the inheritance rule that keeps a
// restricted user out of a mature show's episodes under the official 10.10.7
// model (digest-pinned probes Q1-Q3): the Series' numeric level reaches its
// unrated Season and Episode rows, official_rating itself is NEVER copied
// (it is direct-only), a child with its own rating keeps its own string and
// level even when lower than the series' (own-wins, probe Q2), the raise is
// one-sided (probe Q3: a plain refresh never lowers inherited values), and
// the "latest" ordering is unaffected because updated_at is not touched.
func TestPropagateSeriesParentalRating(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	libID := DeterministicID("library:Shows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatal(err)
	}
	serID := DeterministicID("series:Shows/Grown")
	seaID := DeterministicID("season:Shows/Grown:S1")
	epID := DeterministicID("episode:Shows/Grown/S01E01.mkv")
	higherEpID := DeterministicID("episode:Shows/Grown/S01E02.mkv")
	lowerEpID := DeterministicID("episode:Shows/Grown/S01E03.mkv")

	// Children are upserted BEFORE the series row exists, so the own-wins
	// derivation in UpsertItem falls back to 0 for the unrated ones and
	// propagation below is what repairs them (the scanner order can do this).
	items := []*Item{
		{ID: seaID, LibraryID: libID, ParentID: serID, SeriesID: serID, Kind: "Season", Name: "Season 1", SeasonNum: 1},
		{ID: epID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode", Name: "Pilot", SeasonNum: 1, EpisodeNum: 1},
		// Own HIGHER rating than the series: must keep its own string and level.
		{ID: higherEpID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode", Name: "Uncut", OfficialRating: "NC-17", SeasonNum: 1, EpisodeNum: 2},
		// Own LOWER rating than the series: own-wins pin from probe Q2 — the
		// old max() propagation used to raise this child to the series level.
		{ID: lowerEpID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode", Name: "Edited", OfficialRating: "TV-PG", SeasonNum: 1, EpisodeNum: 3},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Name, err)
		}
	}

	// Precondition: unrated children sit at 0 while the series row is missing.
	for _, id := range []string{seaID, epID} {
		var lvl int
		if err := st.reader().QueryRow(`SELECT parental_level FROM items WHERE id = ?`, id).Scan(&lvl); err != nil {
			t.Fatalf("read level: %v", err)
		}
		if lvl != 0 {
			t.Fatalf("precondition: %s parental_level = %d, want 0 before the series row exists", id, lvl)
		}
	}

	// The series row arrives with its rating.
	if err := st.UpsertItem(&Item{ID: serID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Grown", OfficialRating: "TV-MA"}); err != nil {
		t.Fatalf("upsert series: %v", err)
	}

	before, err := st.GetItem(epID, "", false)
	if err != nil {
		t.Fatal(err)
	}

	if err := st.PropagateSeriesParentalRating(serID, "TV-MA"); err != nil {
		t.Fatalf("propagate: %v", err)
	}

	// The numeric level reaches the unrated children...
	for _, id := range []string{seaID, epID} {
		var lvl int
		var rating string
		if err := st.reader().QueryRow(`SELECT parental_level, official_rating FROM items WHERE id = ?`, id).Scan(&lvl, &rating); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if lvl != RatingLevel("TV-MA") {
			t.Fatalf("%s parental_level = %d, want %d", id, lvl, RatingLevel("TV-MA"))
		}
		// ...but the rating string itself is direct-only and is never copied.
		if rating != "" {
			t.Fatalf("%s official_rating = %q, want empty (direct-only, probe Q1)", id, rating)
		}
	}

	gotEp, err := st.GetItem(epID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if gotEp.UpdatedAt != before.UpdatedAt {
		t.Fatalf("propagation bumped updated_at from %d to %d", before.UpdatedAt, gotEp.UpdatedAt)
	}

	// Own-rated children keep their own string and level in both directions.
	var higherRating, lowerRating string
	var higherLvl, lowerLvl int
	if err := st.reader().QueryRow(`SELECT official_rating, parental_level FROM items WHERE id = ?`, higherEpID).Scan(&higherRating, &higherLvl); err != nil {
		t.Fatalf("read higher episode: %v", err)
	}
	if higherRating != "NC-17" || higherLvl != RatingLevel("NC-17") {
		t.Fatalf("own-higher episode rewritten to %q/%d", higherRating, higherLvl)
	}
	if err := st.reader().QueryRow(`SELECT official_rating, parental_level FROM items WHERE id = ?`, lowerEpID).Scan(&lowerRating, &lowerLvl); err != nil {
		t.Fatalf("read lower episode: %v", err)
	}
	if lowerRating != "TV-PG" || lowerLvl != RatingLevel("TV-PG") {
		t.Fatalf("own-lower episode rewritten to %q/%d (own-wins violated)", lowerRating, lowerLvl)
	}

	// The capped query the API runs must exclude the inherited TV-MA episode
	// while the own-lower-rated episode stays visible (probe Q2 list ACL:
	// own-wins with ancestor fallback).
	items2, _, err := st.QueryItems(ItemFilter{
		IncludeKinds:      []string{"Episode"},
		SeriesID:          serID,
		MaxParentalRating: RatingLevel("PG"),
		Limit:             50,
	})
	if err != nil {
		t.Fatalf("query with cap: %v", err)
	}
	gotIDs := map[string]bool{}
	for _, it := range items2 {
		gotIDs[it.ID] = true
	}
	if gotIDs[epID] {
		t.Fatal("capped query still returned the inherited TV-MA episode")
	}
	if gotIDs[higherEpID] {
		t.Fatal("capped query returned the own-NC-17 episode")
	}
	if !gotIDs[lowerEpID] {
		t.Fatal("capped query hid the own-TV-PG episode (own-wins violated, probe Q2)")
	}
	// An unrestricted filter still sees everything.
	all, _, err := st.QueryItems(ItemFilter{IncludeKinds: []string{"Episode"}, SeriesID: serID, Limit: 50})
	if err != nil {
		t.Fatalf("query without cap: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("uncapped query returned %d episodes, want 3", len(all))
	}

	// Propagation is idempotent, raise-only, and cheap to re-run.
	if err := st.PropagateSeriesParentalRating(serID, "TV-MA"); err != nil {
		t.Fatalf("re-propagate: %v", err)
	}
	// A lower rating must never lower an inherited level (probe Q3 asymmetry).
	if err := st.PropagateSeriesParentalRating(serID, "TV-PG"); err != nil {
		t.Fatalf("propagate lower rating: %v", err)
	}
	var lvl int
	if err := st.reader().QueryRow(`SELECT parental_level FROM items WHERE id = ?`, epID).Scan(&lvl); err != nil {
		t.Fatalf("read level after lower propagate: %v", err)
	}
	if lvl != RatingLevel("TV-MA") {
		t.Fatalf("raise-only violated: level dropped to %d after propagating a lower rating", lvl)
	}
	if err := st.PropagateSeriesParentalRating("", "TV-MA"); err != nil {
		t.Fatalf("propagate with no series id must be a no-op: %v", err)
	}
	if err := st.PropagateSeriesParentalRating(serID, ""); err != nil {
		t.Fatalf("propagate with no rating must be a no-op: %v", err)
	}
}
