package store

import (
	"database/sql"
	"errors"
	"math"
	"testing"
)

// seedP17Media creates a library and movie items for P1-7 userdata tests.
func seedP17Media(t *testing.T, st *Store, ids ...string) {
	t.Helper()
	libID := DeterministicID("library:Movies")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	for i, id := range ids {
		if err := st.UpsertItem(&Item{
			ID: id, LibraryID: libID, ParentID: libID, Kind: "Movie",
			Name: "Movie " + string(rune('A'+i)),
		}); err != nil {
			t.Fatalf("upsert item %s: %v", id, err)
		}
	}
}

// seedP17Show creates one Series, one Season, and two Episodes under libID,
// marking the first nPlayed episodes played for userID. The caller must sync
// libID exactly once per test: SyncLibraries deletes unlisted libraries.
func seedP17Show(t *testing.T, st *Store, userID, libID, tag string, nPlayed int) (seriesID, seasonID string) {
	t.Helper()
	seriesID = DeterministicID("series:p17-show-" + tag)
	seasonID = DeterministicID("season:p17-show-" + tag)
	episodeIDs := []string{
		DeterministicID("episode:p17-show-" + tag + "-1"),
		DeterministicID("episode:p17-show-" + tag + "-2"),
	}
	items := []*Item{
		{ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Series " + tag},
		{ID: seasonID, LibraryID: libID, ParentID: seriesID, SeriesID: seriesID, Kind: "Season", Name: "Season " + tag, SeasonNum: 1},
		{ID: episodeIDs[0], LibraryID: libID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1},
		{ID: episodeIDs[1], LibraryID: libID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Kind, err)
		}
	}
	played := true
	for _, epID := range episodeIDs[:nPlayed] {
		if _, err := st.UpdateUserData(userID, epID, nil, &played, nil, nil, nil); err != nil {
			t.Fatalf("play episode: %v", err)
		}
	}
	return seriesID, seasonID
}

// p17RawRow is the raw user_data column subset P17 tests assert on.
type p17RawRow struct {
	played int
	likes  sql.NullInt64
	rating sql.NullFloat64
}

func p17ReadRaw(t *testing.T, st *Store, userID, itemID string) p17RawRow {
	t.Helper()
	var r p17RawRow
	if err := st.db.QueryRow(`SELECT played, likes, rating FROM user_data WHERE user_id = ? AND item_id = ?`, userID, itemID).
		Scan(&r.played, &r.likes, &r.rating); err != nil {
		t.Fatalf("read raw user_data row: %v", err)
	}
	return r
}

func p17RowCount(t *testing.T, st *Store, userID, itemID string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM user_data WHERE user_id = ? AND item_id = ?`, userID, itemID).Scan(&n); err != nil {
		t.Fatalf("count raw user_data rows: %v", err)
	}
	return n
}

func p17Bool(v bool) *bool        { return &v }
func p17Float(v float64) *float64 { return &v }
func p17Int64(v int64) *int64     { return &v }
func p17Int(v int) *int           { return &v }

func TestUpdateUserDataP17InitialNil(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17init", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/initial")
	seedP17Media(t, st, itemID)

	ud, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{})
	if err != nil {
		t.Fatalf("empty update: %v", err)
	}
	if ud.Likes != nil || ud.Rating != nil {
		t.Fatalf("expected nil likes/rating after empty update, got likes=%v rating=%v", ud.Likes, ud.Rating)
	}
}

func TestUpdateUserDataP17LikesTrueFalse(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17likes", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/likes")
	seedP17Media(t, st, itemID)

	// Likes true -> Rating 10, Likes true.
	ud, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Likes: p17Bool(true)})
	if err != nil {
		t.Fatalf("likes true: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 10 {
		t.Fatalf("expected rating=10, got %v", ud.Rating)
	}
	if ud.Likes == nil || !*ud.Likes {
		t.Fatalf("expected likes=true, got %v", ud.Likes)
	}

	// Likes false -> Rating 1, Likes false.
	ud, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Likes: p17Bool(false)})
	if err != nil {
		t.Fatalf("likes false: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 1 {
		t.Fatalf("expected rating=1, got %v", ud.Rating)
	}
	if ud.Likes == nil || *ud.Likes {
		t.Fatalf("expected likes=false, got %v", ud.Likes)
	}
}

func TestUpdateUserDataP17RatingZeroAndTen(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17rating", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/rating")
	seedP17Media(t, st, itemID)

	// Rating 0 is accepted; likes = false (0 < 6.5).
	ud, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(0)})
	if err != nil {
		t.Fatalf("rating 0: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 0 {
		t.Fatalf("expected rating=0, got %v", ud.Rating)
	}
	if ud.Likes == nil || *ud.Likes {
		t.Fatalf("expected likes=false for rating 0, got %v", ud.Likes)
	}

	// Rating 10; likes = true (10 >= 6.5).
	ud, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(10)})
	if err != nil {
		t.Fatalf("rating 10: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 10 {
		t.Fatalf("expected rating=10, got %v", ud.Rating)
	}
	if ud.Likes == nil || !*ud.Likes {
		t.Fatalf("expected likes=true for rating 10, got %v", ud.Likes)
	}
}

func TestUpdateUserDataP17Threshold(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17threshold", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/threshold")
	seedP17Media(t, st, itemID)

	// 6.4 -> likes = false (6.4 < 6.5).
	ud, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(6.4)})
	if err != nil {
		t.Fatalf("rating 6.4: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 6.4 {
		t.Fatalf("expected rating=6.4, got %v", ud.Rating)
	}
	if ud.Likes == nil || *ud.Likes {
		t.Fatalf("expected likes=false for rating 6.4, got %v", ud.Likes)
	}

	// 6.5 -> likes = true (6.5 >= 6.5).
	ud, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(6.5)})
	if err != nil {
		t.Fatalf("rating 6.5: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 6.5 {
		t.Fatalf("expected rating=6.5, got %v", ud.Rating)
	}
	if ud.Likes == nil || !*ud.Likes {
		t.Fatalf("expected likes=true for rating 6.5, got %v", ud.Likes)
	}
}

func TestUpdateUserDataP17InvalidRatingPreservesState(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17invalid", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/invalid")
	seedP17Media(t, st, itemID)

	// Set a known valid state first.
	ud, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(8.0)})
	if err != nil {
		t.Fatalf("initial rating: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 8.0 {
		t.Fatalf("expected rating=8.0, got %v", ud.Rating)
	}

	// Negative rating -> error, prior state preserved.
	_, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(-1)})
	if !errors.Is(err, ErrInvalidRatingP17) {
		t.Fatalf("expected ErrInvalidRatingP17 for negative, got %v", err)
	}
	ud, err = st.GetUserData(u.ID, mustGetItem(t, st, itemID))
	if err != nil {
		t.Fatalf("get after negative: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 8.0 {
		t.Fatalf("prior rating not preserved after negative: got %v", ud.Rating)
	}
	if ud.Likes == nil || !*ud.Likes {
		t.Fatalf("prior likes not preserved after negative: got %v", ud.Likes)
	}

	// Over-10 rating -> error, prior state preserved.
	_, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(10.1)})
	if !errors.Is(err, ErrInvalidRatingP17) {
		t.Fatalf("expected ErrInvalidRatingP17 for over-10, got %v", err)
	}
	ud, err = st.GetUserData(u.ID, mustGetItem(t, st, itemID))
	if err != nil {
		t.Fatalf("get after over-10: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 8.0 {
		t.Fatalf("prior rating not preserved after over-10: got %v", ud.Rating)
	}
}

func TestUpdateUserDataP17NullNoOp(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17null", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/null")
	seedP17Media(t, st, itemID)

	// Set a known state.
	ud, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(7.5)})
	if err != nil {
		t.Fatalf("initial rating: %v", err)
	}

	// nil Likes and nil Rating is a no-op (not a clear).
	ud, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{})
	if err != nil {
		t.Fatalf("empty update: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 7.5 {
		t.Fatalf("rating changed on empty update: got %v", ud.Rating)
	}
	if ud.Likes == nil || !*ud.Likes {
		t.Fatalf("likes changed on empty update: got %v", ud.Likes)
	}
}

func TestUpdateUserDataP17CombinedLikesAndRatingOrdering(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17combined", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/combined")
	seedP17Media(t, st, itemID)

	// Both present: Likes applied first (->10), then Rating wins (->3.0).
	// Final likes computed from final rating: 3.0 < 6.5 -> false.
	ud, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{
		Likes:  p17Bool(true),
		Rating: p17Float(3.0),
	})
	if err != nil {
		t.Fatalf("combined update: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 3.0 {
		t.Fatalf("expected rating=3.0 (Rating wins), got %v", ud.Rating)
	}
	if ud.Likes == nil || *ud.Likes {
		t.Fatalf("expected likes=false computed from rating 3.0, got %v", ud.Likes)
	}

	// Both present: Likes false (->1), then Rating 9.0 wins.
	// Final likes: 9.0 >= 6.5 -> true.
	ud, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{
		Likes:  p17Bool(false),
		Rating: p17Float(9.0),
	})
	if err != nil {
		t.Fatalf("combined update 2: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 9.0 {
		t.Fatalf("expected rating=9.0, got %v", ud.Rating)
	}
	if ud.Likes == nil || !*ud.Likes {
		t.Fatalf("expected likes=true computed from rating 9.0, got %v", ud.Likes)
	}
}

func TestUpdateUserDataP17PreservesOtherFields(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17preserve", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/preserve")
	seedP17Media(t, st, itemID)

	// Set non-rating fields first.
	pos := int64(12345)
	played := true
	fav := true
	pc := 3
	last := int64(99999)
	ud, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{
		PlaybackPositionTicks: &pos,
		Played:                &played,
		IsFavorite:            &fav,
		PlayCount:             &pc,
		LastPlayedAt:          &last,
	})
	if err != nil {
		t.Fatalf("set non-rating fields: %v", err)
	}

	// Set hide_from_resume.
	if err := st.SetHideFromResume(u.ID, itemID, true); err != nil {
		t.Fatalf("set hide_from_resume: %v", err)
	}

	// Now update only rating; all non-rating fields and hide_from_resume preserved.
	ud, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(8.5)})
	if err != nil {
		t.Fatalf("rating update: %v", err)
	}
	if ud.PositionTicks != pos {
		t.Fatalf("position changed: got %d, want %d", ud.PositionTicks, pos)
	}
	if ud.Played != played {
		t.Fatalf("played changed: got %v, want %v", ud.Played, played)
	}
	if ud.IsFavorite != fav {
		t.Fatalf("favorite changed: got %v, want %v", ud.IsFavorite, fav)
	}
	if ud.PlayCount != pc {
		t.Fatalf("play count changed: got %d, want %d", ud.PlayCount, pc)
	}
	if ud.LastPlayedAt != last {
		t.Fatalf("last played changed: got %d, want %d", ud.LastPlayedAt, last)
	}
	if !ud.HideFromResume {
		t.Fatalf("hide_from_resume was lost")
	}
	if ud.Rating == nil || *ud.Rating != 8.5 {
		t.Fatalf("rating not updated: got %v", ud.Rating)
	}
}

func TestUpdateUserDataP17MissingItem(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17missing", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	_, err = st.UpdateUserDataP17(u.ID, DeterministicID("movie:P17/missing"), UserDataUpdateP17{Rating: p17Float(5)})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing item, got %v", err)
	}
}

func TestUpdateUserDataP17NonRatingFieldsStillWork(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17nonrating", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/nonrating")
	seedP17Media(t, st, itemID)

	// Update only non-rating fields; likes/rating should remain nil.
	pos := int64(5000)
	ud, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{PlaybackPositionTicks: &pos})
	if err != nil {
		t.Fatalf("non-rating update: %v", err)
	}
	if ud.PositionTicks != pos {
		t.Fatalf("position not updated: got %d, want %d", ud.PositionTicks, pos)
	}
	if ud.Likes != nil || ud.Rating != nil {
		t.Fatalf("likes/rating should remain nil, got likes=%v rating=%v", ud.Likes, ud.Rating)
	}

	// Set rating, then update position only; rating should be preserved.
	ud, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(7.0)})
	if err != nil {
		t.Fatalf("rating update: %v", err)
	}
	pos2 := int64(9000)
	ud, err = st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{PlaybackPositionTicks: &pos2})
	if err != nil {
		t.Fatalf("position-only update: %v", err)
	}
	if ud.PositionTicks != pos2 {
		t.Fatalf("position not updated: got %d, want %d", ud.PositionTicks, pos2)
	}
	if ud.Rating == nil || *ud.Rating != 7.0 {
		t.Fatalf("rating not preserved: got %v", ud.Rating)
	}
	if ud.Likes == nil || !*ud.Likes {
		t.Fatalf("likes not preserved: got %v", ud.Likes)
	}
}

func TestUpdateUserDataP17RatingPreservesRawFolderPlayedState(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17folderrating", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	libID := DeterministicID("library:p17-folder-rating")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	seriesID := DeterministicID("series:p17-folder-rating")
	seasonID := DeterministicID("season:p17-folder-rating")
	episodeIDs := []string{
		DeterministicID("episode:p17-folder-rating-1"),
		DeterministicID("episode:p17-folder-rating-2"),
	}
	items := []*Item{
		{ID: seriesID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Series"},
		{ID: seasonID, LibraryID: libID, ParentID: seriesID, SeriesID: seriesID, Kind: "Season", Name: "Season", SeasonNum: 1},
		{ID: episodeIDs[0], LibraryID: libID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1},
		{ID: episodeIDs[1], LibraryID: libID, ParentID: seasonID, SeriesID: seriesID, SeasonID: seasonID, Kind: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Kind, err)
		}
	}
	played := true
	for _, episodeID := range episodeIDs {
		if _, err := st.UpdateUserData(u.ID, episodeID, nil, &played, nil, nil, nil); err != nil {
			t.Fatalf("play episode: %v", err)
		}
	}

	for _, targetID := range []string{seriesID, seasonID} {
		rawPlayed := false
		if _, err := st.UpdateUserData(u.ID, targetID, nil, &rawPlayed, nil, nil, nil); err != nil {
			t.Fatalf("seed raw played=false: %v", err)
		}
		it, err := st.GetItem(targetID, u.ID, false)
		if err != nil {
			t.Fatalf("get hydrated target: %v", err)
		}
		if it.UserData == nil || !it.UserData.Played {
			t.Fatalf("expected aggregate played=true before update, got %+v", it.UserData)
		}

		ud, err := st.UpdateUserDataP17(u.ID, targetID, UserDataUpdateP17{Rating: p17Float(8)})
		if err != nil {
			t.Fatalf("rating update: %v", err)
		}
		if !ud.Played || ud.UnplayedItemCount != 0 || ud.PlayedPercentage != 100 {
			t.Fatalf("aggregate user data changed: %+v", ud)
		}
		var rawPlayedInt, likesInt int
		var rating float64
		if err := st.db.QueryRow(`SELECT played, likes, rating FROM user_data WHERE user_id = ? AND item_id = ?`, u.ID, targetID).Scan(&rawPlayedInt, &likesInt, &rating); err != nil {
			t.Fatalf("read raw row: %v", err)
		}
		if rawPlayedInt != 0 || likesInt != 1 || rating != 8 {
			t.Fatalf("raw row = played %d likes %d rating %v, want 0/1/8", rawPlayedInt, likesInt, rating)
		}
	}
}

// TestUpdateUserDataP17RawPlayedMergePreserved pins the raw-merge semantics for
// Series/Season played: the official UserDataManager.UpdateUserData applies only
// the provided (HasValue) dto fields onto the stored UserItemData row, so an
// unprovided Played keeps the stored raw value. Folder aggregates are computed at
// READ time (which local mirrors via the GetUserData/batchUserData hydration
// rollup), not persisted on write. A non-Played update must therefore leave the
// stored raw played column untouched even when it diverges from the episode
// rollup; an explicit Played update still wins.
func TestUpdateUserDataP17RawPlayedMergePreserved(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17rawmerge", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	libID := DeterministicID("library:p17-raw-merge")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	for _, kind := range []string{"Series", "Season"} {
		t.Run(kind, func(t *testing.T) {
			// All episodes played; the parent row is then seeded with raw
			// played=0 so the stored column diverges from the read-side rollup.
			seriesID, seasonID := seedP17Show(t, st, u.ID, libID, kind+"-raw", 2)
			targetID := seriesID
			if kind == "Season" {
				targetID = seasonID
			}
			rawPlayed := false
			if _, err := st.UpdateUserData(u.ID, targetID, nil, &rawPlayed, nil, nil, nil); err != nil {
				t.Fatalf("seed raw played=false: %v", err)
			}

			// Sanity: the read path reports the aggregate (rollup), not the raw
			// column, confirming the divergence is intentional.
			it, err := st.GetItem(targetID, u.ID, false)
			if err != nil {
				t.Fatalf("get hydrated target: %v", err)
			}
			if it.UserData == nil || !it.UserData.Played {
				t.Fatalf("expected aggregate played=true before update, got %+v", it.UserData)
			}

			// An IsFavorite-only update must keep the stored raw played=0: the
			// merge base is the raw stored row, not the episode rollup.
			fav := true
			if _, err := st.UpdateUserDataP17(u.ID, targetID, UserDataUpdateP17{IsFavorite: &fav}); err != nil {
				t.Fatalf("IsFavorite-only update: %v", err)
			}
			if raw := p17ReadRaw(t, st, u.ID, targetID); raw.played != 0 {
				t.Fatalf("raw played = %d after IsFavorite-only update, want 0 (raw merge preserves stored value)", raw.played)
			}

			// A rating-only update must also keep the stored raw played=0.
			if _, err := st.UpdateUserDataP17(u.ID, targetID, UserDataUpdateP17{Rating: p17Float(8)}); err != nil {
				t.Fatalf("rating-only update: %v", err)
			}
			if raw := p17ReadRaw(t, st, u.ID, targetID); raw.played != 0 {
				t.Fatalf("raw played = %d after rating-only update, want 0 (raw merge preserves stored value)", raw.played)
			}

			// An explicit Played update still wins over the raw merge base.
			explicitPlayed := true
			if _, err := st.UpdateUserDataP17(u.ID, targetID, UserDataUpdateP17{Played: &explicitPlayed}); err != nil {
				t.Fatalf("explicit Played update: %v", err)
			}
			if raw := p17ReadRaw(t, st, u.ID, targetID); raw.played != 1 {
				t.Fatalf("raw played = %d after explicit Played=true, want 1 (explicit update wins)", raw.played)
			}
		})
	}
}

// TestUpdateUserDataP17NormalizesLikesRatingPair covers review finding 2: the
// final likes/rating pair is derived from the current rating on EVERY write, so
// legacy inconsistent rows seeded through the p13 rating API are normalized
// instead of preserved verbatim. This matches the dto read path, which derives
// Likes from Rating.
func TestUpdateUserDataP17NormalizesLikesRatingPair(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17normalize", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	ids := []string{
		DeterministicID("movie:P17/norm-likes-no-rating"),
		DeterministicID("movie:P17/norm-stale-likes"),
		DeterministicID("movie:P17/norm-missing-likes"),
		DeterministicID("movie:P17/norm-consistent"),
	}
	seedP17Media(t, st, ids...)
	pos := int64(5000)

	// (a) likes=true, rating=NULL: likes must be nil when rating is nil, so a
	// non-rating P17 write normalizes the pair to (NULL, NULL).
	a := ids[0]
	if err := st.SetPlaystateRating(u.ID, a, p17Bool(true), nil); err != nil {
		t.Fatalf("seed inconsistent pair: %v", err)
	}
	if raw := p17ReadRaw(t, st, u.ID, a); !raw.likes.Valid || raw.likes.Int64 != 1 || raw.rating.Valid {
		t.Fatalf("seed = %+v, want likes=1 rating=NULL", raw)
	}
	ud, err := st.UpdateUserDataP17(u.ID, a, UserDataUpdateP17{PlaybackPositionTicks: &pos})
	if err != nil {
		t.Fatalf("non-rating update: %v", err)
	}
	if raw := p17ReadRaw(t, st, u.ID, a); raw.likes.Valid || raw.rating.Valid {
		t.Fatalf("pair not normalized: %+v, want likes=NULL rating=NULL", raw)
	}
	if ud.Likes != nil || ud.Rating != nil {
		t.Fatalf("returned likes/rating = %v/%v, want nil/nil", ud.Likes, ud.Rating)
	}
	if ud.PositionTicks != pos {
		t.Fatalf("position not applied: got %d, want %d", ud.PositionTicks, pos)
	}

	// (b) likes=false, rating=8: likes contradicts the >= 6.5 rule and is
	// recomputed as true.
	b := ids[1]
	if err := st.SetPlaystateRating(u.ID, b, p17Bool(false), p17Float(8)); err != nil {
		t.Fatalf("seed stale likes: %v", err)
	}
	ud, err = st.UpdateUserDataP17(u.ID, b, UserDataUpdateP17{PlaybackPositionTicks: &pos})
	if err != nil {
		t.Fatalf("non-rating update: %v", err)
	}
	if raw := p17ReadRaw(t, st, u.ID, b); !raw.likes.Valid || raw.likes.Int64 != 1 || !raw.rating.Valid || raw.rating.Float64 != 8 {
		t.Fatalf("pair = %+v, want likes=1 rating=8", raw)
	}
	if ud.Likes == nil || !*ud.Likes || ud.Rating == nil || *ud.Rating != 8 {
		t.Fatalf("returned likes/rating = %v/%v, want true/8", ud.Likes, ud.Rating)
	}

	// (c) likes=NULL, rating=3: the missing likes is filled in as false.
	c := ids[2]
	if err := st.SetPlaystateRating(u.ID, c, nil, p17Float(3)); err != nil {
		t.Fatalf("seed missing likes: %v", err)
	}
	ud, err = st.UpdateUserDataP17(u.ID, c, UserDataUpdateP17{PlaybackPositionTicks: &pos})
	if err != nil {
		t.Fatalf("non-rating update: %v", err)
	}
	if raw := p17ReadRaw(t, st, u.ID, c); !raw.likes.Valid || raw.likes.Int64 != 0 || !raw.rating.Valid || raw.rating.Float64 != 3 {
		t.Fatalf("pair = %+v, want likes=0 rating=3", raw)
	}
	if ud.Likes == nil || *ud.Likes || ud.Rating == nil || *ud.Rating != 3 {
		t.Fatalf("returned likes/rating = %v/%v, want false/3", ud.Likes, ud.Rating)
	}

	// (d) An already-consistent pair (likes=true, rating=10) is rewritten
	// identically.
	d := ids[3]
	if err := st.SetPlaystateRating(u.ID, d, p17Bool(true), p17Float(10)); err != nil {
		t.Fatalf("seed consistent pair: %v", err)
	}
	ud, err = st.UpdateUserDataP17(u.ID, d, UserDataUpdateP17{PlaybackPositionTicks: &pos})
	if err != nil {
		t.Fatalf("non-rating update: %v", err)
	}
	if raw := p17ReadRaw(t, st, u.ID, d); !raw.likes.Valid || raw.likes.Int64 != 1 || !raw.rating.Valid || raw.rating.Float64 != 10 {
		t.Fatalf("pair = %+v, want likes=1 rating=10", raw)
	}
	if ud.Likes == nil || !*ud.Likes || ud.Rating == nil || *ud.Rating != 10 {
		t.Fatalf("returned likes/rating = %v/%v, want true/10", ud.Likes, ud.Rating)
	}
}

// TestUpdateUserDataP17EmptyUpdateUpserts pins the review finding 3 decision:
// keep insert-on-empty to match UpdateUserData, which also inserts a row on an
// empty update. Row existence and count are asserted so the semantics stay
// deliberate rather than accidental.
func TestUpdateUserDataP17EmptyUpdateUpserts(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17empty", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	movieLibID := DeterministicID("library:Movies")
	showLibID := DeterministicID("library:p17-empty-shows")
	if err := st.SyncLibraries([]Library{
		{ID: movieLibID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
		{ID: showLibID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	movieID := DeterministicID("movie:P17/empty")
	seriesID := DeterministicID("series:p17-empty-a")
	for _, it := range []*Item{
		{ID: movieID, LibraryID: movieLibID, ParentID: movieLibID, Kind: "Movie", Name: "Movie"},
		{ID: seriesID, LibraryID: showLibID, ParentID: showLibID, Kind: "Series", Name: "Series A"},
	} {
		if err := st.UpsertItem(it); err != nil {
			t.Fatalf("upsert %s: %v", it.Kind, err)
		}
	}

	// Fresh movie: an empty update inserts a row (UpdateUserData parity).
	if _, err := st.UpdateUserDataP17(u.ID, movieID, UserDataUpdateP17{}); err != nil {
		t.Fatalf("empty update on fresh item: %v", err)
	}
	if n := p17RowCount(t, st, u.ID, movieID); n != 1 {
		t.Fatalf("rows after empty update on fresh item = %d, want 1 (insert-on-empty)", n)
	}
	if raw := p17ReadRaw(t, st, u.ID, movieID); raw.played != 0 || raw.likes.Valid || raw.rating.Valid {
		t.Fatalf("raw = %+v, want played=0 likes=NULL rating=NULL", raw)
	}

	// A second empty update upserts the same row instead of duplicating it.
	if _, err := st.UpdateUserDataP17(u.ID, movieID, UserDataUpdateP17{}); err != nil {
		t.Fatalf("second empty update: %v", err)
	}
	if n := p17RowCount(t, st, u.ID, movieID); n != 1 {
		t.Fatalf("rows after second empty update = %d, want 1", n)
	}

	// An empty update on a row with state preserves it.
	if _, err := st.UpdateUserDataP17(u.ID, movieID, UserDataUpdateP17{Rating: p17Float(7.5)}); err != nil {
		t.Fatalf("seed rating: %v", err)
	}
	ud, err := st.UpdateUserDataP17(u.ID, movieID, UserDataUpdateP17{})
	if err != nil {
		t.Fatalf("empty update with state: %v", err)
	}
	if ud.Rating == nil || *ud.Rating != 7.5 || ud.Likes == nil || !*ud.Likes {
		t.Fatalf("state not preserved on empty update: %+v", ud)
	}
	if n := p17RowCount(t, st, u.ID, movieID); n != 1 {
		t.Fatalf("rows after empty update with state = %d, want 1", n)
	}

	// Zero-episode Series: the inserted row carries the raw played default (0),
	// not the read-side vacuous-truth rollup. The official server computes
	// folder aggregates at read time; the write path merges from the raw stored
	// row only.
	if _, err := st.UpdateUserDataP17(u.ID, seriesID, UserDataUpdateP17{}); err != nil {
		t.Fatalf("P17 empty update on zero-episode series: %v", err)
	}
	if raw := p17ReadRaw(t, st, u.ID, seriesID); raw.played != 0 {
		t.Fatalf("zero-episode series raw played = %d, want 0 (raw merge, not read-side rollup)", raw.played)
	}
}

// TestUpdateUserDataP17RejectsNaNAndInf covers review finding 4: NaN and ±Inf
// must not bypass the [0,10] rating validation through unordered comparisons.
// JSON cannot carry NaN/Inf (encoding/json rejects them), so this is
// store-level hardening for non-JSON callers; prior state must be preserved.
func TestUpdateUserDataP17RejectsNaNAndInf(t *testing.T) {
	st := openUserStore(t)
	u, err := st.CreateUser("p17nan", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:P17/nan")
	seedP17Media(t, st, itemID)

	if _, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: p17Float(8)}); err != nil {
		t.Fatalf("seed rating: %v", err)
	}
	before := p17ReadRaw(t, st, u.ID, itemID)

	for _, tc := range []struct {
		name string
		v    float64
	}{
		{"NaN", math.NaN()},
		{"+Inf", math.Inf(1)},
		{"-Inf", math.Inf(-1)},
	} {
		if _, err := st.UpdateUserDataP17(u.ID, itemID, UserDataUpdateP17{Rating: &tc.v}); !errors.Is(err, ErrInvalidRatingP17) {
			t.Fatalf("%s: expected ErrInvalidRatingP17, got %v", tc.name, err)
		}
		if after := p17ReadRaw(t, st, u.ID, itemID); after != before {
			t.Fatalf("%s: prior state mutated: before %+v after %+v", tc.name, before, after)
		}
	}
}
