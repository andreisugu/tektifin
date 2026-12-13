package store

import (
	"testing"
)

func TestMultiUserIsolationAndNextUp(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sid1, err := st.GetOrCreateServerID()
	if err != nil || len(sid1) != 32 {
		t.Fatalf("bad server id: %q %v", sid1, err)
	}
	sid2, _ := st.GetOrCreateServerID()
	if sid1 != sid2 {
		t.Fatalf("server id not stable: %q != %q", sid1, sid2)
	}

	u1, err := st.CreateUser("alice", "pass-one", true, "auto")
	if err != nil {
		t.Fatal(err)
	}
	u2, err := st.CreateUser("bob", "pass-two", false, "redirect")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.AuthenticateUser("ALICE", "pass-one"); err != nil {
		t.Fatalf("case-insensitive auth failed: %v", err)
	}
	if _, err := st.AuthenticateUser("alice", "wrong"); err != ErrAuthFailed {
		t.Fatalf("expected ErrAuthFailed, got %v", err)
	}

	sess, err := st.CreateSession(u1.ID, "Fladder", "Phone", "dev-1", "0.7.0", false, "")
	if err != nil {
		t.Fatal(err)
	}
	gotSess, gotUser, err := st.LookupSession(sess.Token)
	if err != nil || gotSess.Token != sess.Token || gotUser.Username != "alice" {
		t.Fatalf("lookup session failed: %v %+v %+v", err, gotSess, gotUser)
	}

	// Setup library -> Series -> Season 1 -> Ep 1, 2, 3
	libID := DeterministicID("library:Shows")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}}); err != nil {
		t.Fatal(err)
	}
	serID := DeterministicID("series:Shows/The Mentalist")
	seaID := DeterministicID("season:Shows/The Mentalist:S1")
	ep1ID := DeterministicID("episode:Shows/The Mentalist/Season 01/S01E01.mkv")
	ep2ID := DeterministicID("episode:Shows/The Mentalist/Season 01/S01E02.mkv")
	ep3ID := DeterministicID("episode:Shows/The Mentalist/Season 01/S01E03.mkv")

	items := []*Item{
		{ID: serID, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "The Mentalist", Genres: []string{"Crime", "Drama"}},
		{ID: seaID, LibraryID: libID, ParentID: serID, SeriesID: serID, Kind: "Season", Name: "Season 1", SeasonNum: 1},
		{ID: ep1ID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode", Name: "Pilot", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 10_000_000},
		{ID: ep2ID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode", Name: "Red Hair", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 2400 * 10_000_000},
		{ID: ep3ID, LibraryID: libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode", Name: "Red Tide", SeasonNum: 1, EpisodeNum: 3, RuntimeTicks: 2400 * 10_000_000},
	}
	for _, it := range items {
		if err := st.UpsertItem(it); err != nil {
			t.Fatal(err)
		}
	}

	// User 1 finishes Ep 1 (95% -> auto-played) and pauses Ep 2 halfway
	ud1, err := st.UpdateProgress(u1.ID, ep1ID, 2300*10_000_000, true)
	if err != nil || !ud1.Played || ud1.PositionTicks != 0 {
		t.Fatalf("expected ep1 auto-played, got %+v err=%v", ud1, err)
	}
	if _, err := st.UpdateProgress(u1.ID, ep2ID, 1200*10_000_000, false); err != nil {
		t.Fatal(err)
	}

	// User 1 sees Ep 2 in Resume, and Ep 2 in NextUp when enableResumable=true
	res1, total1, err := st.ResumeItems(u1.ID, "", nil, 10, 0)
	if err != nil || total1 != 1 || res1[0].ID != ep2ID {
		t.Fatalf("u1 resume mismatch: total=%d res=%+v err=%v", total1, res1, err)
	}
	nu1, _, err := st.NextUpItems(u1.ID, "", "", nil, 10, true, 0)
	if err != nil || len(nu1) != 1 || nu1[0].ID != ep2ID {
		t.Fatalf("u1 nextup mismatch: %+v err=%v", nu1, err)
	}

	// HideFromResume removes ep2 from Resume without marking played
	if err := st.SetHideFromResume(u1.ID, ep2ID, true); err != nil {
		t.Fatal(err)
	}
	_, totalHidden, _ := st.ResumeItems(u1.ID, "", nil, 10, 0)
	if totalHidden != 0 {
		t.Fatalf("expected HideFromResume to hide ep2, got %d", totalHidden)
	}

	// User 2 must see 0 resume, 0 nextup, and 3 unplayed episodes on the series!
	res2, total2, _ := st.ResumeItems(u2.ID, "", nil, 10, 0)
	if total2 != 0 || len(res2) != 0 {
		t.Fatalf("user 2 leaked user 1 resume: %+v", res2)
	}
	serForU1, _ := st.GetItem(serID, u1.ID, false)
	serForU2, _ := st.GetItem(serID, u2.ID, false)
	if serForU1.UserData.UnplayedItemCount != 2 {
		t.Fatalf("u1 expected 2 unplayed, got %d", serForU1.UserData.UnplayedItemCount)
	}
	if serForU2.UserData.UnplayedItemCount != 3 {
		t.Fatalf("u2 expected 3 unplayed, got %d", serForU2.UserData.UnplayedItemCount)
	}

	// Mark Ep 2 played for u1 -> NextUp advances to Ep 3!
	if _, err := st.SetPlayed(u1.ID, ep2ID, true); err != nil {
		t.Fatal(err)
	}
	nu1b, _, _ := st.NextUpItems(u1.ID, "", "", nil, 10, false, 0)
	if len(nu1b) != 1 || nu1b[0].ID != ep3ID {
		t.Fatalf("expected NextUp to advance to ep3, got %+v", nu1b)
	}

	// Collections + WatchState Export/Import + Devices
	col, err := st.CreateCollection("Detective Classics", "Best detective shows", []string{serID})
	if err != nil || col.ItemCount != 1 {
		t.Fatalf("collection failed: %+v err=%v", col, err)
	}
	exp, err := st.ExportUserWatchState(u1.ID)
	if err != nil || len(exp.Items) < 2 {
		t.Fatalf("export watch state failed: %+v err=%v", exp, err)
	}
	restored, err := st.ImportUserWatchState(u2.ID, exp)
	if err != nil || restored < 2 {
		t.Fatalf("import watch state failed: restored=%d err=%v", restored, err)
	}
	devs, err := st.ListDevices(u1.ID, true)
	if err != nil || len(devs) != 1 {
		t.Fatalf("list devices failed: %+v err=%v", devs, err)
	}

	// Regression test: LatestItems early-break with >limit rows must NEVER deadlock MaxOpenConns(1)!
	for i := 0; i < 6; i++ {
		id := DeterministicID("series:Shows/Extra" + string(rune('A'+i)))
		_ = st.UpsertItem(&Item{ID: id, LibraryID: libID, ParentID: libID, Kind: "Series", Name: "Extra " + string(rune('A'+i)), OfficialRating: "TV-14"})
	}
	latest, err := st.LatestItems(u1.ID, "", nil, nil, 7, false, 2)
	if err != nil || len(latest) != 2 {
		t.Fatalf("LatestItems early-break regression failed: len=%d err=%v", len(latest), err)
	}
}
