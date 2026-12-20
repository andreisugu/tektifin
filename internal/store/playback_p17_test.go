package store

import (
	"errors"
	"math"
	"testing"
)

// p17TestSec is one second in ticks (10,000,000 ticks/second).
const p17TestSec = int64(10_000_000)

// seedPlaybackP17Media inserts Movie/Episode items with a fixed runtime into a
// fresh library. It reuses the store's existing SyncLibraries/UpsertItem helpers
// without modifying them.
func seedPlaybackP17Media(t *testing.T, st *Store, kind string, runtimeTicks int64, ids ...string) {
	t.Helper()
	libID := DeterministicID("library:p17-playback")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "P17", CollectionType: "movies", Prefix: "P17"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	for i, id := range ids {
		if err := st.UpsertItem(&Item{
			ID: id, LibraryID: libID, ParentID: libID, Kind: kind,
			Name: kind + " " + string(rune('A'+i)), RuntimeTicks: runtimeTicks,
		}); err != nil {
			t.Fatalf("upsert item %s: %v", id, err)
		}
	}
}

func p17User(t *testing.T, st *Store, name string) *User {
	t.Helper()
	u, err := st.CreateUser(name, "pw", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return u
}

// p17Reload re-reads the stored user data so assertions do not depend on the
// value returned by the slice methods themselves.
func p17Reload(t *testing.T, st *Store, userID, itemID string) *UserData {
	t.Helper()
	it, err := st.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	ud, err := st.GetUserData(userID, it)
	if err != nil {
		t.Fatalf("get user data: %v", err)
	}
	return ud
}

func TestPlaybackP17StartIncrementsPlayCountAndSetsLastPlayed(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-start")
	movieID := DeterministicID("movie:p17-start")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID)

	ud, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if ud.PlayCount != 1 || ud.LastPlayedAt != 1_700_000_000 || ud.Played || ud.PositionTicks != 0 {
		t.Fatalf("first start = %+v, want play count 1, supplied timestamp, unplayed", ud)
	}

	// A second start increments again; atUnix <= 0 means "now".
	before := nowUnix()
	ud, err = st.StartPlaybackP17(u.ID, movieID, 0)
	after := nowUnix()
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if ud.PlayCount != 2 {
		t.Fatalf("play count after second start = %d, want 2", ud.PlayCount)
	}
	if ud.LastPlayedAt < before || ud.LastPlayedAt > after {
		t.Fatalf("last played at %d outside [%d, %d]", ud.LastPlayedAt, before, after)
	}
	if ud.Played {
		t.Fatalf("start must reset played=false, got %+v", ud)
	}
}

func TestPlaybackP17ProgressAppliesPlayStateWithoutIncrement(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-progress")
	movieID := DeterministicID("movie:p17-progress")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID)

	if _, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	pos := int64(200_000_000) // 20s of a 310s movie, matching the official probe
	ud, err := st.ProgressPlaybackP17(u.ID, movieID, &pos)
	if err != nil {
		t.Fatalf("progress: %v", err)
	}
	if ud.PlayCount != 1 {
		t.Fatalf("progress changed play count to %d, want 1", ud.PlayCount)
	}
	if ud.LastPlayedAt != 1_700_000_000 {
		t.Fatalf("progress changed last played at to %d", ud.LastPlayedAt)
	}
	if ud.PositionTicks != pos || ud.Played {
		t.Fatalf("progress result = %+v, want position kept and unplayed", ud)
	}
	wantPct := float64(pos) * 100.0 / float64(310*p17TestSec)
	if math.Abs(ud.PlayedPercentage-wantPct) > 1e-9 {
		t.Fatalf("played percentage = %v, want %v", ud.PlayedPercentage, wantPct)
	}

	// Nil position: UpdatePlayState is not called, so nothing is mutated.
	ud, err = st.ProgressPlaybackP17(u.ID, movieID, nil)
	if err != nil {
		t.Fatalf("nil progress: %v", err)
	}
	if ud.PositionTicks != pos || ud.PlayCount != 1 || ud.Played || ud.LastPlayedAt != 1_700_000_000 {
		t.Fatalf("nil progress mutated state = %+v", ud)
	}
}

func TestPlaybackP17StopWithPositionKeepsEligiblePartial(t *testing.T) {
	// Mirrors the official probe: a 310s movie stopped at 20s keeps
	// PositionTicks=200000000, Played=false, PlayCount=1, ~6.45%.
	st := openUserStore(t)
	u := p17User(t, st, "p17-partial")
	movieID := DeterministicID("movie:p17-partial")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID)

	if _, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	pos := int64(200_000_000)
	if _, err := st.ProgressPlaybackP17(u.ID, movieID, &pos); err != nil {
		t.Fatalf("progress: %v", err)
	}
	ud, err := st.StopPlaybackP17(u.ID, movieID, &pos, false)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if ud.PlayCount != 1 {
		t.Fatalf("stop with position incremented play count to %d, want 1", ud.PlayCount)
	}
	if ud.PositionTicks != pos || ud.Played {
		t.Fatalf("stop result = %+v, want eligible partial preserved", ud)
	}
	if ud.LastPlayedAt != 1_700_000_000 {
		t.Fatalf("stop changed last played at to %d", ud.LastPlayedAt)
	}
	wantPct := float64(pos) * 100.0 / float64(310*p17TestSec)
	if math.Abs(ud.PlayedPercentage-wantPct) > 1e-9 {
		t.Fatalf("played percentage = %v, want %v", ud.PlayedPercentage, wantPct)
	}
}

func TestPlaybackP17StopBelowMinResumePctResetsPosition(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-lowpct")
	movieID := DeterministicID("movie:p17-lowpct")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID)

	if _, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	pos := int64(124_000_000) // 4% < MinResumePct=5
	ud, err := st.StopPlaybackP17(u.ID, movieID, &pos, false)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if ud.PositionTicks != 0 || ud.Played || ud.PlayCount != 1 {
		t.Fatalf("below-5%% stop = %+v, want position cleared, unplayed, play count 1", ud)
	}
}

func TestPlaybackP17StopAboveMaxResumePctCompletes(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-highpct")
	movieID := DeterministicID("movie:p17-highpct")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID)

	if _, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	pos := int64(2_945_000_000) // 95% > MaxResumePct=90
	ud, err := st.StopPlaybackP17(u.ID, movieID, &pos, false)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if ud.PositionTicks != 0 || !ud.Played || ud.PlayCount != 1 {
		t.Fatalf("above-90%% stop = %+v, want position cleared, played, play count 1", ud)
	}

	// A position at/past the runtime completes as well.
	movieID2 := DeterministicID("movie:p17-highpct-full")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID2)
	if _, err := st.StartPlaybackP17(u.ID, movieID2, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	full := 310 * p17TestSec
	ud, err = st.StopPlaybackP17(u.ID, movieID2, &full, false)
	if err != nil {
		t.Fatalf("stop at runtime: %v", err)
	}
	if ud.PositionTicks != 0 || !ud.Played {
		t.Fatalf("stop at runtime = %+v, want cleared and played", ud)
	}
}

func TestPlaybackP17StopShortRuntimeCompletes(t *testing.T) {
	// MinResumeDurationSeconds=300: a 200s movie never keeps a partial position,
	// even inside the 5-90% band.
	st := openUserStore(t)
	u := p17User(t, st, "p17-short")
	movieID := DeterministicID("movie:p17-short")
	seedPlaybackP17Media(t, st, "Movie", 200*p17TestSec, movieID)

	if _, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	pos := int64(1_000_000_000) // 50%
	ud, err := st.StopPlaybackP17(u.ID, movieID, &pos, false)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if ud.PositionTicks != 0 || !ud.Played || ud.PlayCount != 1 {
		t.Fatalf("short-runtime stop = %+v, want cleared and played", ud)
	}
}

func TestPlaybackP17StopWithoutPositionAssumesCompletion(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-nilstop")
	movieID := DeterministicID("movie:p17-nilstop")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID)

	if _, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	ud, err := st.StopPlaybackP17(u.ID, movieID, nil, false)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if ud.PlayCount != 2 || !ud.Played || ud.PositionTicks != 0 {
		t.Fatalf("nil-position stop = %+v, want play count 2, played, cleared", ud)
	}
	if ud.LastPlayedAt != 1_700_000_000 {
		t.Fatalf("nil-position stop changed last played at to %d", ud.LastPlayedAt)
	}
}

func TestPlaybackP17StopFailedIsNoOp(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-failed")
	movieID := DeterministicID("movie:p17-failed")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID)

	if _, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	pos := int64(200_000_000)
	if _, err := st.ProgressPlaybackP17(u.ID, movieID, &pos); err != nil {
		t.Fatalf("progress: %v", err)
	}

	for _, p := range []*int64{&pos, nil} {
		ud, err := st.StopPlaybackP17(u.ID, movieID, p, true)
		if err != nil {
			t.Fatalf("failed stop: %v", err)
		}
		if ud.PlayCount != 1 || ud.PositionTicks != pos || ud.Played || ud.LastPlayedAt != 1_700_000_000 {
			t.Fatalf("failed stop mutated state = %+v", ud)
		}
	}
	// Re-read from the store to prove nothing was written.
	ud := p17Reload(t, st, u.ID, movieID)
	if ud.PlayCount != 1 || ud.PositionTicks != pos || ud.Played {
		t.Fatalf("stored state after failed stops = %+v", ud)
	}
}

func TestPlaybackP17StopNegativePosition(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-neg")
	movieID := DeterministicID("movie:p17-neg")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID)

	if _, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	neg := int64(-5)
	for _, failed := range []bool{false, true} {
		ud, err := st.StopPlaybackP17(u.ID, movieID, &neg, failed)
		if !errors.Is(err, ErrPlaybackP17NegativePosition) {
			t.Fatalf("failed=%v: err = %v, want ErrPlaybackP17NegativePosition", failed, err)
		}
		if ud != nil {
			t.Fatalf("failed=%v: expected nil user data, got %+v", failed, ud)
		}
	}
	ud := p17Reload(t, st, u.ID, movieID)
	if ud.PlayCount != 1 || ud.PositionTicks != 0 || ud.Played || ud.LastPlayedAt != 1_700_000_000 {
		t.Fatalf("negative stop mutated state = %+v", ud)
	}
}

func TestPlaybackP17MissingItem(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-missing")
	missing := DeterministicID("movie:p17-missing")
	pos := int64(100)

	if _, err := st.StartPlaybackP17(u.ID, missing, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("start err = %v, want ErrNotFound", err)
	}
	if _, err := st.ProgressPlaybackP17(u.ID, missing, &pos); !errors.Is(err, ErrNotFound) {
		t.Fatalf("progress err = %v, want ErrNotFound", err)
	}
	if _, err := st.StopPlaybackP17(u.ID, missing, &pos, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stop err = %v, want ErrNotFound", err)
	}
	if _, err := st.StopPlaybackP17(u.ID, missing, nil, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nil stop err = %v, want ErrNotFound", err)
	}
}

func TestPlaybackP17PreservesUnrelatedFields(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-preserve")
	movieID := DeterministicID("movie:p17-preserve")
	seedPlaybackP17Media(t, st, "Movie", 310*p17TestSec, movieID)

	fav := true
	if _, err := st.UpdateUserData(u.ID, movieID, nil, nil, &fav, nil, nil); err != nil {
		t.Fatalf("set favorite: %v", err)
	}
	like := true
	rating := 8.5
	if err := st.SetPlaystateRating(u.ID, movieID, &like, &rating); err != nil {
		t.Fatalf("set rating: %v", err)
	}
	if err := st.SetHideFromResume(u.ID, movieID, true); err != nil {
		t.Fatalf("set hide from resume: %v", err)
	}

	assertPreserved := func(ud *UserData) {
		t.Helper()
		if !ud.IsFavorite || !ud.HideFromResume {
			t.Fatalf("favorite/hide_from_resume lost: %+v", ud)
		}
		if ud.Likes == nil || !*ud.Likes || ud.Rating == nil || *ud.Rating != rating {
			t.Fatalf("likes/rating lost: %+v", ud)
		}
	}

	if _, err := st.StartPlaybackP17(u.ID, movieID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	pos := int64(200_000_000)
	ud, err := st.ProgressPlaybackP17(u.ID, movieID, &pos)
	if err != nil {
		t.Fatalf("progress: %v", err)
	}
	assertPreserved(ud)

	ud, err = st.StopPlaybackP17(u.ID, movieID, &pos, false)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	assertPreserved(ud)
	if ud.PositionTicks != pos {
		t.Fatalf("eligible partial position lost: %+v", ud)
	}

	// A later start keeps the resume position (the source leaves it untouched)
	// while incrementing the play count and resetting played.
	ud, err = st.StartPlaybackP17(u.ID, movieID, 1_700_000_100)
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	assertPreserved(ud)
	if ud.PositionTicks != pos || ud.PlayCount != 2 || ud.Played {
		t.Fatalf("second start = %+v, want position kept, play count 2, unplayed", ud)
	}
}

func TestPlaybackP17UnsupportedKind(t *testing.T) {
	st := openUserStore(t)
	u := p17User(t, st, "p17-kind")
	seriesID := DeterministicID("series:p17-kind")
	seedPlaybackP17Media(t, st, "Series", 0, seriesID)
	pos := int64(100)

	if _, err := st.StartPlaybackP17(u.ID, seriesID, 0); !errors.Is(err, ErrPlaybackP17UnsupportedKind) {
		t.Fatalf("start err = %v, want ErrPlaybackP17UnsupportedKind", err)
	}
	if _, err := st.ProgressPlaybackP17(u.ID, seriesID, &pos); !errors.Is(err, ErrPlaybackP17UnsupportedKind) {
		t.Fatalf("progress err = %v, want ErrPlaybackP17UnsupportedKind", err)
	}
	if _, err := st.StopPlaybackP17(u.ID, seriesID, &pos, false); !errors.Is(err, ErrPlaybackP17UnsupportedKind) {
		t.Fatalf("stop err = %v, want ErrPlaybackP17UnsupportedKind", err)
	}
}

func TestPlaybackP17EpisodePartialStop(t *testing.T) {
	// Episodes are the second resumable kind and share the movie semantics;
	// 40s of a 310s episode matches the official queue probe (12.90%).
	st := openUserStore(t)
	u := p17User(t, st, "p17-episode")
	epID := DeterministicID("episode:p17-partial")
	seedPlaybackP17Media(t, st, "Episode", 310*p17TestSec, epID)

	if _, err := st.StartPlaybackP17(u.ID, epID, 1_700_000_000); err != nil {
		t.Fatalf("start: %v", err)
	}
	pos := int64(400_000_000)
	ud, err := st.StopPlaybackP17(u.ID, epID, &pos, false)
	if err != nil {
		t.Fatalf("stop: %v", err)
	}
	if ud.PlayCount != 1 || ud.PositionTicks != pos || ud.Played {
		t.Fatalf("episode stop = %+v, want eligible partial preserved", ud)
	}
	wantPct := float64(pos) * 100.0 / float64(310*p17TestSec)
	if math.Abs(ud.PlayedPercentage-wantPct) > 1e-9 {
		t.Fatalf("played percentage = %v, want %v", ud.PlayedPercentage, wantPct)
	}
}

func TestPlaybackP17NoRuntimeMarksPlayed(t *testing.T) {
	// UpdatePlayState's no-runtime branch assumes the item was fully played.
	st := openUserStore(t)
	u := p17User(t, st, "p17-noruntime")
	movieID := DeterministicID("movie:p17-noruntime")
	seedPlaybackP17Media(t, st, "Movie", 0, movieID)

	pos := int64(100_000_000)
	ud, err := st.ProgressPlaybackP17(u.ID, movieID, &pos)
	if err != nil {
		t.Fatalf("progress: %v", err)
	}
	if !ud.Played || ud.PositionTicks != 0 {
		t.Fatalf("no-runtime progress = %+v, want played with cleared position", ud)
	}
}

func TestPlaybackP17UpdatePlayStateBoundaries(t *testing.T) {
	tests := []struct {
		name         string
		runtime      int64
		reported     int64
		wantPosition int64
		wantPlayed   bool
	}{
		{name: "exactly 5 percent kept", runtime: 300 * p17TestSec, reported: 15 * p17TestSec, wantPosition: 15 * p17TestSec},
		{name: "below 5 percent cleared", runtime: 300 * p17TestSec, reported: 15*p17TestSec - 1, wantPosition: 0},
		{name: "exactly 90 percent kept", runtime: 300 * p17TestSec, reported: 270 * p17TestSec, wantPosition: 270 * p17TestSec},
		{name: "above 90 percent completed", runtime: 300 * p17TestSec, reported: 270*p17TestSec + 1, wantPlayed: true},
		{name: "exactly 300 seconds keeps partial", runtime: 300 * p17TestSec, reported: 150 * p17TestSec, wantPosition: 150 * p17TestSec},
		{name: "below 300 seconds completes", runtime: 300*p17TestSec - 1, reported: 150 * p17TestSec, wantPlayed: true},
		{name: "runtime completes", runtime: 300 * p17TestSec, reported: 300 * p17TestSec, wantPlayed: true},
		{name: "zero position leaves played unchanged", runtime: 300 * p17TestSec, reported: 0, wantPosition: 0},
		{name: "negative with runtime stored", runtime: 300 * p17TestSec, reported: -5, wantPosition: -5},
		{name: "negative without runtime completes", runtime: 0, reported: -5, wantPlayed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			position, played := updatePlayStateP17(tt.runtime, tt.reported)
			if position != tt.wantPosition || played != tt.wantPlayed {
				t.Fatalf("updatePlayStateP17(%d, %d) = (%d, %v), want (%d, %v)", tt.runtime, tt.reported, position, played, tt.wantPosition, tt.wantPlayed)
			}
		})
	}
}
