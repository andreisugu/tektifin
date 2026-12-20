package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// openImageDimsTestStore opens an in-memory store seeded with one library and
// one movie item so the items row satisfies its foreign keys.
func openImageDimsTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	libID := DeterministicID("library:IMG")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "IMG", CollectionType: "movies", Prefix: "IMG"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	itemID := DeterministicID("movie:IMG/Fixture")
	if err := st.UpsertItem(&Item{
		ID: itemID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Fixture",
		RelPath: "IMG/Fixture (2024)/Fixture (2024).mkv", Container: "mkv",
	}); err != nil {
		t.Fatalf("upsert item: %v", err)
	}
	return st, itemID
}

// TestItemImageDimensionsRoundTrip pins that the four captured image-dimension
// columns survive every items SQL path: the UpsertItem insert, the conflict
// update, the shared selectItemCols/scanItem read, and the lazy-cache
// UpdateItemPrimaryTag write.
func TestItemImageDimensionsRoundTrip(t *testing.T) {
	st, itemID := openImageDimsTestStore(t)

	it, err := st.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("GetItem: %v", err)
	}
	it.PrimaryImageTag = "ptag"
	it.PrimaryBlurHash = "pbh"
	it.PrimaryImageWidth = 600
	it.PrimaryImageHeight = 900
	it.BackdropImageTag = "btag"
	it.BackdropImageWidth = 1280
	it.BackdropImageHeight = 720
	if err := st.UpsertItem(it); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}

	assertDims := func(got *Item, pw, ph, bw, bh int, ctx string) {
		t.Helper()
		if got.PrimaryImageWidth != pw || got.PrimaryImageHeight != ph ||
			got.BackdropImageWidth != bw || got.BackdropImageHeight != bh {
			t.Fatalf("%s: dims = primary %dx%d backdrop %dx%d, want primary %dx%d backdrop %dx%d",
				ctx, got.PrimaryImageWidth, got.PrimaryImageHeight, got.BackdropImageWidth, got.BackdropImageHeight,
				pw, ph, bw, bh)
		}
	}

	got, err := st.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("GetItem after upsert: %v", err)
	}
	assertDims(got, 600, 900, 1280, 720, "GetItem after insert")

	// The conflict-update path overwrites rather than merges.
	got.PrimaryImageWidth = 100
	got.PrimaryImageHeight = 200
	got.BackdropImageWidth = 0
	got.BackdropImageHeight = 0
	if err := st.UpsertItem(got); err != nil {
		t.Fatalf("UpsertItem update: %v", err)
	}
	got, err = st.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("GetItem after update: %v", err)
	}
	assertDims(got, 100, 200, 0, 0, "GetItem after conflict update")

	// The lazy on-demand thumbnail cache writes dimensions through its own UPDATE.
	if err := st.UpdateItemPrimaryTag(itemID, "lazytag", "lazybh", 320, 240); err != nil {
		t.Fatalf("UpdateItemPrimaryTag: %v", err)
	}
	got, err = st.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("GetItem after UpdateItemPrimaryTag: %v", err)
	}
	assertDims(got, 320, 240, 0, 0, "GetItem after UpdateItemPrimaryTag")
	if got.PrimaryImageTag != "lazytag" || got.ThumbImageTag != "lazytag" {
		t.Fatalf("UpdateItemPrimaryTag tags = primary %q thumb %q", got.PrimaryImageTag, got.ThumbImageTag)
	}

	// Unknown dimensions (0) round-trip as 0 — the DTO treats them as omitted.
	got.PrimaryImageWidth = 0
	got.PrimaryImageHeight = 0
	if err := st.UpsertItem(got); err != nil {
		t.Fatalf("UpsertItem zero dims: %v", err)
	}
	got, err = st.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("GetItem after zero dims: %v", err)
	}
	assertDims(got, 0, 0, 0, 0, "GetItem with unknown dims")
}

// TestItemImageDimensionsMigrationNoBackfill pins the deliberate no-backfill
// decision: a database migrated over EXISTING item rows gains the four columns
// with DEFAULT 0 and keeps them 0 (truthful unknown) — no force-recache and no
// meta_kv gate is scheduled, unlike the hearing_impaired reprobe flag.
func TestItemImageDimensionsMigrationNoBackfill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	libID := DeterministicID("library:IMG")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "IMG", CollectionType: "movies", Prefix: "IMG"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	itemID := DeterministicID("movie:IMG/Legacy")
	if err := st.UpsertItem(&Item{
		ID: itemID, LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Legacy",
		RelPath: "IMG/Legacy (2024)/Legacy (2024).mkv", Container: "mkv",
		PrimaryImageTag: "oldtag", PrimaryImageWidth: 600, PrimaryImageHeight: 900,
	}); err != nil {
		t.Fatalf("upsert item: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	// Rewind the schema to the pre-dimension shape over the existing row.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open raw: %v", err)
	}
	for _, col := range []string{"primary_image_width", "primary_image_height", "backdrop_image_width", "backdrop_image_height"} {
		if _, err := raw.Exec(`ALTER TABLE items DROP COLUMN ` + col); err != nil {
			raw.Close()
			t.Fatalf("rewind column %s: %v", col, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw: %v", err)
	}

	// Reopen: migrate re-adds the columns idempotently; the existing row keeps
	// DEFAULT 0 and no backfill rewrites it.
	leg, err := Open(path)
	if err != nil {
		t.Fatalf("reopen legacy store: %v", err)
	}
	defer leg.Close()
	got, err := leg.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("GetItem on migrated DB: %v", err)
	}
	if got.PrimaryImageWidth != 0 || got.PrimaryImageHeight != 0 ||
		got.BackdropImageWidth != 0 || got.BackdropImageHeight != 0 {
		t.Fatalf("migrated row dims = primary %dx%d backdrop %dx%d, want all 0 (no backfill)",
			got.PrimaryImageWidth, got.PrimaryImageHeight, got.BackdropImageWidth, got.BackdropImageHeight)
	}
	if got.PrimaryImageTag != "oldtag" {
		t.Fatalf("migrated row lost its image tag: %q", got.PrimaryImageTag)
	}

	// New caches on the migrated database persist dimensions normally.
	got.PrimaryImageWidth = 600
	got.PrimaryImageHeight = 900
	if err := leg.UpsertItem(got); err != nil {
		t.Fatalf("UpsertItem on migrated DB: %v", err)
	}
	got, err = leg.GetItem(itemID, "", false)
	if err != nil {
		t.Fatalf("GetItem after re-cache: %v", err)
	}
	if got.PrimaryImageWidth != 600 || got.PrimaryImageHeight != 900 {
		t.Fatalf("re-cached dims = %dx%d, want 600x900", got.PrimaryImageWidth, got.PrimaryImageHeight)
	}
}
