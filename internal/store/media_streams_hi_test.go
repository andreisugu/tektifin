package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// openHITestStore opens an in-memory store seeded with one library and one
// movie item so media_streams rows satisfy their foreign keys.
func openHITestStore(t *testing.T) (*Store, string) {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	libID := DeterministicID("library:HI")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "HI", CollectionType: "movies", Prefix: "HI"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	itemID := DeterministicID("movie:HI/Fixture")
	if err := st.UpsertItem(&Item{
		ID: itemID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Fixture",
		RelPath: "HI/Fixture (2024)/Fixture (2024).mkv", Container: "mkv",
	}); err != nil {
		t.Fatalf("upsert item: %v", err)
	}
	return st, itemID
}

// TestMediaStreamsHearingImpairedRoundTrip pins that the persisted subtitle
// hearing-impaired flag survives every media_streams SQL path: the atomic
// replace, the single-item read, the chunked batch read (no N+1), and the
// append used for downloaded sidecars.
func TestMediaStreamsHearingImpairedRoundTrip(t *testing.T) {
	st, itemID := openHITestStore(t)

	streams := []MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "h264", Width: 64, Height: 64},
		{StreamIndex: 1, StreamType: "Subtitle", Codec: "subrip", Language: "eng", HearingImpaired: true},
		{StreamIndex: 2, StreamType: "Subtitle", Codec: "subrip", Language: "spa", IsForced: true},
	}
	if err := st.ReplaceMediaStreams(itemID, streams); err != nil {
		t.Fatalf("ReplaceMediaStreams: %v", err)
	}

	assertHI := func(got []MediaStream, want []bool, ctx string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: streams=%d, want %d", ctx, len(got), len(want))
		}
		for i, w := range want {
			if got[i].HearingImpaired != w {
				t.Errorf("%s: stream %d HearingImpaired=%v, want %v (%+v)", ctx, i, got[i].HearingImpaired, w, got[i])
			}
		}
	}

	got, err := st.GetMediaStreams(itemID)
	if err != nil {
		t.Fatalf("GetMediaStreams: %v", err)
	}
	assertHI(got, []bool{false, true, false}, "GetMediaStreams")
	if !got[2].IsForced || got[1].IsForced {
		t.Errorf("neighbouring flags must not bleed into hearing_impaired: %+v", got)
	}

	batch := st.batchMediaStreams([]string{itemID})
	assertHI(batch[itemID], []bool{false, true, false}, "batchMediaStreams")

	nextIdx, err := st.AppendMediaStream(itemID, MediaStream{
		StreamType: "Subtitle", Codec: "subrip", Language: "eng",
		IsExternal: true, ExternalRelPath: "HI/Fixture (2024)/Fixture (2024).eng.sdh.srt",
		HearingImpaired: true,
	})
	if err != nil {
		t.Fatalf("AppendMediaStream: %v", err)
	}
	if nextIdx != 3 {
		t.Fatalf("AppendMediaStream idx=%d, want 3", nextIdx)
	}
	got, err = st.GetMediaStreams(itemID)
	if err != nil {
		t.Fatalf("GetMediaStreams after append: %v", err)
	}
	assertHI(got, []bool{false, true, false, true}, "GetMediaStreams after append")

	// Replacing again must overwrite the flag, not merge with the old rows.
	if err := st.ReplaceMediaStreams(itemID, []MediaStream{
		{StreamIndex: 0, StreamType: "Subtitle", Codec: "subrip", Language: "eng"},
	}); err != nil {
		t.Fatalf("ReplaceMediaStreams overwrite: %v", err)
	}
	got, err = st.GetMediaStreams(itemID)
	if err != nil {
		t.Fatalf("GetMediaStreams after overwrite: %v", err)
	}
	assertHI(got, []bool{false}, "GetMediaStreams after overwrite")
}

// TestHearingImpairedReprobeFlag pins the one-time backfill gate: a fresh
// database is marked done immediately (its first scan probes everything), while
// a database migrated over existing stream rows stays pending until
// MarkHearingImpairedReprobeDone records the completed force-reprobe pass.
func TestHearingImpairedReprobeFlag(t *testing.T) {
	// Fresh database: flag set during migrate, nothing pending.
	fresh, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open fresh store: %v", err)
	}
	defer fresh.Close()
	if pending, err := fresh.HearingImpairedReprobePending(); err != nil || pending {
		t.Fatalf("fresh DB pending=%v err=%v, want pending=false", pending, err)
	}

	// Legacy database: current schema rewound to the pre-HI shape (column
	// dropped, flag cleared) with stream rows already present.
	path := filepath.Join(t.TempDir(), "legacy.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	libID := DeterministicID("library:HI")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "HI", CollectionType: "movies", Prefix: "HI"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	itemID := DeterministicID("movie:HI/Legacy")
	if err := st.UpsertItem(&Item{
		ID: itemID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Legacy",
		RelPath: "HI/Legacy (2024)/Legacy (2024).mkv", Container: "mkv",
	}); err != nil {
		t.Fatalf("upsert item: %v", err)
	}
	if err := st.ReplaceMediaStreams(itemID, []MediaStream{
		{StreamIndex: 0, StreamType: "Subtitle", Codec: "subrip", Language: "eng"},
	}); err != nil {
		t.Fatalf("seed streams: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if _, err := raw.Exec(`ALTER TABLE media_streams DROP COLUMN hearing_impaired`); err != nil {
		raw.Close()
		t.Fatalf("rewind column: %v", err)
	}
	if _, err := raw.Exec(`DELETE FROM meta_kv WHERE key = ?`, hearingImpairedReprobeKey); err != nil {
		raw.Close()
		t.Fatalf("clear flag: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	// Reopen: migrate re-adds the column over the existing rows, so the
	// one-time force-reprobe stays pending.
	leg, err := Open(path)
	if err != nil {
		t.Fatalf("reopen legacy store: %v", err)
	}
	defer leg.Close()
	if pending, err := leg.HearingImpairedReprobePending(); err != nil || !pending {
		t.Fatalf("legacy DB pending=%v err=%v, want pending=true", pending, err)
	}
	// The re-added column defaults existing rows to not-HI.
	got, err := leg.GetMediaStreams(itemID)
	if err != nil {
		t.Fatalf("GetMediaStreams on migrated DB: %v", err)
	}
	if len(got) != 1 || got[0].HearingImpaired {
		t.Fatalf("migrated rows must default HI=false, got %+v", got)
	}

	// The completed backfill pass marks the flag; re-runs are no-ops and the
	// next startup stays done (column already present, flag already set).
	if err := leg.MarkHearingImpairedReprobeDone(); err != nil {
		t.Fatalf("MarkHearingImpairedReprobeDone: %v", err)
	}
	if err := leg.MarkHearingImpairedReprobeDone(); err != nil {
		t.Fatalf("MarkHearingImpairedReprobeDone re-run: %v", err)
	}
	if pending, err := leg.HearingImpairedReprobePending(); err != nil || pending {
		t.Fatalf("after mark pending=%v err=%v, want pending=false", pending, err)
	}
	if err := leg.Close(); err != nil {
		t.Fatalf("close legacy store: %v", err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatalf("reopen migrated store: %v", err)
	}
	defer again.Close()
	if pending, err := again.HearingImpairedReprobePending(); err != nil || pending {
		t.Fatalf("reopened DB pending=%v err=%v, want pending=false", pending, err)
	}
}
