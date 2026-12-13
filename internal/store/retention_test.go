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
// restricted user out of a mature show's episodes: a Series rating reaches its
// Season and Episode rows, an explicit higher rating is never downgraded, and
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
	customEpID := DeterministicID("episode:Shows/Grown/S01E02.mkv")

	items := []*Item{
		{ID: serID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Grown", OfficialRating: "TV-MA"},
		{ID: seaID, LibraryID: libID, ParentID: serID, SeriesID: serID, Kind: "Season", Name: "Season 1", SeasonNum: 1},
		{ID: epID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode", Name: "Pilot", SeasonNum: 1, EpisodeNum: 1},
		// A row that already carries its own, higher level must survive untouched.
		{ID: customEpID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode", Name: "Uncut", OfficialRating: "NC-17", SeasonNum: 1, EpisodeNum: 2},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Name, err)
		}
	}

	before, err := st.GetItem(epID, "", false)
	if err != nil {
		t.Fatal(err)
	}

	if err := st.PropagateSeriesParentalRating(serID, "TV-MA"); err != nil {
		t.Fatalf("propagate: %v", err)
	}

	gotSea, err := st.GetItem(seaID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if gotSea.OfficialRating != "TV-MA" {
		t.Fatalf("season rating = %q, want TV-MA", gotSea.OfficialRating)
	}
	gotEp, err := st.GetItem(epID, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if gotEp.OfficialRating != "TV-MA" {
		t.Fatalf("episode rating = %q, want TV-MA", gotEp.OfficialRating)
	}
	if gotEp.UpdatedAt != before.UpdatedAt {
		t.Fatalf("propagation bumped updated_at from %d to %d", before.UpdatedAt, gotEp.UpdatedAt)
	}

	// The parental level, not just the label, must reach the SQL filter.
	var lvl int
	if err := st.reader().QueryRow(`SELECT parental_level FROM items WHERE id = ?`, epID).Scan(&lvl); err != nil {
		t.Fatalf("read parental_level: %v", err)
	}
	if lvl != RatingLevel("TV-MA") {
		t.Fatalf("episode parental_level = %d, want %d", lvl, RatingLevel("TV-MA"))
	}
	var customLvl int
	var customRating string
	if err := st.reader().QueryRow(`SELECT parental_level, official_rating FROM items WHERE id = ?`, customEpID).Scan(&customLvl, &customRating); err != nil {
		t.Fatalf("read custom episode: %v", err)
	}
	if customRating != "NC-17" || customLvl != RatingLevel("NC-17") {
		t.Fatalf("explicitly rated episode was rewritten to %q/%d", customRating, customLvl)
	}

	// The capped query the API runs must now exclude the mature episode.
	items2, _, err := st.QueryItems(ItemFilter{
		IncludeKinds:      []string{"Episode"},
		SeriesID:          serID,
		MaxParentalRating: 5,
		Limit:             50,
	})
	if err != nil {
		t.Fatalf("query with cap: %v", err)
	}
	for _, it := range items2 {
		if it.ID == epID {
			t.Fatal("capped query still returned the TV-MA episode")
		}
	}
	// An unrestricted filter still sees it.
	all, _, err := st.QueryItems(ItemFilter{IncludeKinds: []string{"Episode"}, SeriesID: serID, Limit: 50})
	if err != nil {
		t.Fatalf("query without cap: %v", err)
	}
	found := false
	for _, it := range all {
		if it.ID == epID {
			found = true
		}
	}
	if !found {
		t.Fatal("uncapped query lost the episode")
	}

	// Propagation is idempotent and cheap to re-run.
	if err := st.PropagateSeriesParentalRating(serID, "TV-MA"); err != nil {
		t.Fatalf("re-propagate: %v", err)
	}
	if err := st.PropagateSeriesParentalRating("", "TV-MA"); err != nil {
		t.Fatalf("propagate with no series id must be a no-op: %v", err)
	}
	if err := st.PropagateSeriesParentalRating(serID, ""); err != nil {
		t.Fatalf("propagate with no rating must be a no-op: %v", err)
	}
}
