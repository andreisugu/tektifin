package store

import (
	"testing"
)

func seedPlaystateMedia(t *testing.T, st *Store, ids ...string) {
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

func TestPlaystateRatingSchemaIdempotent(t *testing.T) {
	st := openUserStore(t)
	if err := st.EnsurePlaystateRatingSchema(); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	// Second call must be a no-op.
	if err := st.EnsurePlaystateRatingSchema(); err != nil {
		t.Fatalf("second migration: %v", err)
	}
}

func TestPlaystateRatingSetGetClear(t *testing.T) {
	st := openUserStore(t)
	if err := st.EnsurePlaystateRatingSchema(); err != nil {
		t.Fatalf("migration: %v", err)
	}
	u, err := st.CreateUser("rater", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:Rating/1")
	seedPlaystateMedia(t, st, itemID)

	// Initially no rating.
	likes, rating, err := st.GetPlaystateRating(u.ID, itemID)
	if err != nil {
		t.Fatalf("get initial: %v", err)
	}
	if likes != nil || rating != nil {
		t.Fatalf("expected nil rating, got likes=%v rating=%v", likes, rating)
	}

	// Set likes=true.
	likeTrue := true
	if err := st.SetPlaystateRating(u.ID, itemID, &likeTrue, nil); err != nil {
		t.Fatalf("set likes: %v", err)
	}
	likes, rating, err = st.GetPlaystateRating(u.ID, itemID)
	if err != nil {
		t.Fatalf("get after likes: %v", err)
	}
	if likes == nil || !*likes {
		t.Fatalf("expected likes=true, got %v", likes)
	}
	if rating != nil {
		t.Fatalf("expected rating=nil, got %v", *rating)
	}

	// Set rating=8.5 (likes unchanged).
	ratingVal := 8.5
	if err := st.SetPlaystateRating(u.ID, itemID, nil, &ratingVal); err != nil {
		t.Fatalf("set rating: %v", err)
	}
	likes, rating, err = st.GetPlaystateRating(u.ID, itemID)
	if err != nil {
		t.Fatalf("get after rating: %v", err)
	}
	if likes == nil || !*likes {
		t.Fatalf("expected likes=true (unchanged), got %v", likes)
	}
	if rating == nil || *rating != 8.5 {
		t.Fatalf("expected rating=8.5, got %v", rating)
	}

	// Set likes=false (rating unchanged).
	likeFalse := false
	if err := st.SetPlaystateRating(u.ID, itemID, &likeFalse, nil); err != nil {
		t.Fatalf("set likes=false: %v", err)
	}
	likes, rating, err = st.GetPlaystateRating(u.ID, itemID)
	if err != nil {
		t.Fatalf("get after likes=false: %v", err)
	}
	if likes == nil || *likes {
		t.Fatalf("expected likes=false, got %v", likes)
	}
	if rating == nil || *rating != 8.5 {
		t.Fatalf("expected rating=8.5 (unchanged), got %v", rating)
	}

	// Clear rating.
	if err := st.ClearPlaystateRating(u.ID, itemID); err != nil {
		t.Fatalf("clear: %v", err)
	}
	likes, rating, err = st.GetPlaystateRating(u.ID, itemID)
	if err != nil {
		t.Fatalf("get after clear: %v", err)
	}
	if likes != nil || rating != nil {
		t.Fatalf("expected nil after clear, got likes=%v rating=%v", likes, rating)
	}
}

func TestPlaystateRatingDoesNotTouchOtherUserData(t *testing.T) {
	st := openUserStore(t)
	if err := st.EnsurePlaystateRatingSchema(); err != nil {
		t.Fatalf("migration: %v", err)
	}
	u, err := st.CreateUser("rater2", "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	itemID := DeterministicID("movie:Rating/2")
	seedPlaystateMedia(t, st, itemID)

	// Set some progress first.
	if _, err := st.UpdateProgress(u.ID, itemID, 12345, false); err != nil {
		t.Fatalf("update progress: %v", err)
	}
	if _, err := st.SetFavorite(u.ID, itemID, true); err != nil {
		t.Fatalf("set favorite: %v", err)
	}

	// Set a rating.
	likeTrue := true
	if err := st.SetPlaystateRating(u.ID, itemID, &likeTrue, nil); err != nil {
		t.Fatalf("set rating: %v", err)
	}

	// Clear rating; other user data must be preserved.
	if err := st.ClearPlaystateRating(u.ID, itemID); err != nil {
		t.Fatalf("clear: %v", err)
	}

	it, err := st.GetItem(itemID, u.ID, false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	if it.UserData == nil {
		t.Fatalf("expected user data to exist")
	}
	if it.UserData.PositionTicks != 12345 {
		t.Fatalf("position ticks changed: %d", it.UserData.PositionTicks)
	}
	if !it.UserData.IsFavorite {
		t.Fatalf("favorite was cleared")
	}
}
