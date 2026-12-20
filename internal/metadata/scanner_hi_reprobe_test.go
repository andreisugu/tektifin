package metadata

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// hiCountingBackend wraps LocalFS and counts probe Range reads so a test can
// prove whether a scan actually re-probed files.
type hiCountingBackend struct {
	*storage.LocalFS
	mu         sync.Mutex
	rangeReads int
}

func (b *hiCountingBackend) ReadRange(ctx context.Context, relPath string, start, end int64) ([]byte, int64, error) {
	b.mu.Lock()
	b.rangeReads++
	b.mu.Unlock()
	return b.LocalFS.ReadRange(ctx, relPath, start, end)
}

func (b *hiCountingBackend) resetCount() {
	b.mu.Lock()
	b.rangeReads = 0
	b.mu.Unlock()
}

func (b *hiCountingBackend) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rangeReads
}

// hiEBMLElem builds one EBML element with a 2-byte VINT size (test fixtures
// stay well under 16 KiB).
func hiEBMLElem(id uint32, payload []byte) []byte {
	var out bytes.Buffer
	switch {
	case id <= 0xFF:
		out.WriteByte(byte(id))
	case id <= 0xFFFF:
		out.Write([]byte{byte(id >> 8), byte(id)})
	case id <= 0xFFFFFF:
		out.Write([]byte{byte(id >> 16), byte(id >> 8), byte(id)})
	default:
		out.Write([]byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)})
	}
	sz := uint16(len(payload))
	out.Write([]byte{byte(0x40 | (sz >> 8)), byte(sz)})
	out.Write(payload)
	return out.Bytes()
}

// syntheticHIMKV builds a minimal parseable MKV: one h264 video track and one
// eng subrip subtitle track carrying the FlagHearingImpaired (0x55AB)
// disposition — the shape the official 10.10.7 captures prove maps to
// IsHearingImpaired=true.
func syntheticHIMKV(t *testing.T) []byte {
	t.Helper()
	videoTrack := bytes.Join([][]byte{
		hiEBMLElem(0x83, []byte{1}), // TrackType = video
		hiEBMLElem(0x86, []byte("V_MPEG4/ISO/AVC")),
		hiEBMLElem(0xE0, bytes.Join([][]byte{
			hiEBMLElem(0xB0, []byte{64}), // PixelWidth
			hiEBMLElem(0xBA, []byte{64}), // PixelHeight
		}, nil)),
	}, nil)
	subTrack := bytes.Join([][]byte{
		hiEBMLElem(0x83, []byte{17}), // TrackType = subtitle
		hiEBMLElem(0x86, []byte("S_TEXT/UTF8")),
		hiEBMLElem(0x22B59C, []byte("eng")),
		hiEBMLElem(0x55AB, []byte{1}), // FlagHearingImpaired
	}, nil)
	tracks := hiEBMLElem(0x1654AE6B, bytes.Join([][]byte{
		hiEBMLElem(0xAE, videoTrack),
		hiEBMLElem(0xAE, subTrack),
	}, nil))
	seg := hiEBMLElem(0x18538067, tracks)
	header := hiEBMLElem(0x1A45DFA3, []byte{0x42, 0x82, 0x88, 'm', 'a', 't', 'r', 'o', 's', 'k', 'a'})
	return append(header, seg...)
}

// TestScanHearingImpairedOneTimeForceReprobe pins the one-time backfill gate
// end to end: a database migrated over existing stream rows stays pending,
// the next full scan force-reprobes (rewriting streams from the file,
// including the persisted HI flag) and marks the flag done only on success,
// and the following scan is incremental again (zero probe reads).
func TestScanHearingImpairedOneTimeForceReprobe(t *testing.T) {
	root := t.TempDir()
	relPath := "Movies/Fixture (2024)/Fixture (2024).mkv"
	mkv := syntheticHIMKV(t)
	writeTree(t, root, relPath, mkv)
	fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(relPath)))
	if err != nil {
		t.Fatalf("stat fixture: %v", err)
	}

	// Legacy file-backed DB: opened once on the current schema (which sets
	// the fresh-DB flag), seeded with a probed item and pre-HI stream rows,
	// then rewound to the pre-HI shape — column dropped, flag cleared.
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := st.SyncLibraries([]store.Library{{Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	libs, err := st.ListLibraries()
	if err != nil || len(libs) != 1 {
		t.Fatalf("list libraries: %v %v", libs, err)
	}
	itemID := store.DeterministicID("movie:" + relPath)
	if err := st.UpsertItem(&store.Item{
		ID: itemID, LibraryID: libs[0].ID, ParentID: libs[0].ID, Kind: "Movie",
		Name: "Fixture", RelPath: relPath, Container: "mkv",
		SizeBytes: fi.Size(), MtimeUnix: fi.ModTime().Unix(), Probed: true,
	}); err != nil {
		t.Fatalf("upsert item: %v", err)
	}
	// Pre-HI build's rows: no hearing-impaired data anywhere.
	if err := st.ReplaceMediaStreams(itemID, []store.MediaStream{
		{StreamIndex: 0, StreamType: "Video", Codec: "h264", Width: 64, Height: 64},
		{StreamIndex: 1, StreamType: "Subtitle", Codec: "subrip", Language: "eng"},
	}); err != nil {
		t.Fatalf("seed stale streams: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	if _, err := raw.Exec(`ALTER TABLE media_streams DROP COLUMN hearing_impaired`); err != nil {
		raw.Close()
		t.Fatalf("rewind column: %v", err)
	}
	// hearingImpairedReprobeKey is unexported in package store; the literal
	// is pinned here deliberately so the test fails if the key ever changes.
	if _, err := raw.Exec(`DELETE FROM meta_kv WHERE key = 'hearing_impaired_reprobe_v1'`); err != nil {
		raw.Close()
		t.Fatalf("clear flag: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	// Reopen: migrate re-adds the column over the existing rows, so the
	// one-time force-reprobe is pending.
	st2, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen legacy store: %v", err)
	}
	defer st2.Close()
	if pending, err := st2.HearingImpairedReprobePending(); err != nil || !pending {
		t.Fatalf("legacy DB pending=%v err=%v, want pending=true", pending, err)
	}

	lfs, err := storage.NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	be := &hiCountingBackend{LocalFS: lfs}
	sc := NewScanner(st2, be, newParityFetcher(t, offlineHandler()))

	// First full scan: the gate upgrades it to a force-reprobe.
	scanOnce(t, sc, false)
	if be.count() == 0 {
		t.Fatal("pending backfill scan performed no probe Range reads; force-reprobe did not fire")
	}
	streams, err := st2.GetMediaStreams(itemID)
	if err != nil {
		t.Fatalf("GetMediaStreams: %v", err)
	}
	if len(streams) != 2 {
		t.Fatalf("streams=%d, want 2 rewrote-from-file streams: %+v", len(streams), streams)
	}
	if streams[1].StreamType != "Subtitle" || !streams[1].HearingImpaired {
		t.Fatalf("HI subtitle stream not persisted from the MKV disposition: %+v", streams[1])
	}
	if streams[0].HearingImpaired {
		t.Fatalf("video stream must not carry the HI flag: %+v", streams[0])
	}
	if pending, err := st2.HearingImpairedReprobePending(); err != nil || pending {
		t.Fatalf("after successful backfill scan pending=%v err=%v, want pending=false", pending, err)
	}

	// Second full scan: flag done, file unchanged — fully incremental, zero
	// probe Range reads.
	be.resetCount()
	scanOnce(t, sc, false)
	if n := be.count(); n != 0 {
		t.Fatalf("post-backfill scan re-probed %d ranges; want 0 (incremental)", n)
	}
}

// TestScanFreshDBNeverForceReprobes pins the fresh-database half of the gate:
// migrate sets the flag immediately on an empty database, so the first scan
// of a new library probes only because items are new — and a second scan of
// unchanged files stays incremental without any gate involvement.
func TestScanFreshDBNeverForceReprobes(t *testing.T) {
	root := t.TempDir()
	relPath := "Movies/Fixture (2024)/Fixture (2024).mkv"
	writeTree(t, root, relPath, syntheticHIMKV(t))

	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	if pending, err := st.HearingImpairedReprobePending(); err != nil || pending {
		t.Fatalf("fresh DB pending=%v err=%v, want pending=false", pending, err)
	}
	if err := st.SyncLibraries([]store.Library{{Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	lfs, err := storage.NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	be := &hiCountingBackend{LocalFS: lfs}
	sc := NewScanner(st, be, newParityFetcher(t, offlineHandler()))

	scanOnce(t, sc, false)
	if be.count() == 0 {
		t.Fatal("first scan of a new library performed no probe reads")
	}
	be.resetCount()
	scanOnce(t, sc, false)
	if n := be.count(); n != 0 {
		t.Fatalf("second scan re-probed %d ranges; want 0", n)
	}
	if pending, err := st.HearingImpairedReprobePending(); err != nil || pending {
		t.Fatalf("fresh DB pending after scans=%v err=%v, want pending=false", pending, err)
	}
}
