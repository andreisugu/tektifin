package store

import (
	"errors"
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
