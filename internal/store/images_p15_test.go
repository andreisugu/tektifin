package store

import (
	"database/sql"
	"errors"
	"testing"
)

func newImagesP15Store(t *testing.T) *Store {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.MigrateImagesP15(); err != nil {
		t.Fatalf("migrate images_p15: %v", err)
	}
	return st
}

func seedImagesP15Item(t *testing.T, st *Store) string {
	t.Helper()
	libID := DeterministicID("library:test")
	if err := st.SyncLibraries([]Library{
		{ID: libID, Name: "Test", CollectionType: "movies", Prefix: "Test"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	itemID := DeterministicID("movie:Test/m.mkv")
	it := &Item{
		ID: itemID, LibraryID: libID, ParentID: libID,
		Kind: "Movie", Name: "M", RelPath: "Test/m.mkv",
	}
	if err := st.UpsertItem(it); err != nil {
		t.Fatalf("upsert item: %v", err)
	}
	return itemID
}

func TestImagesP15_MigrateIdempotent(t *testing.T) {
	st := newImagesP15Store(t)
	// Second call must be a no-op.
	if err := st.MigrateImagesP15(); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

func TestImagesP15_UpsertAndGet(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)

	img := &IndexedImage{
		ItemID: itemID, ImageType: "Primary", ImageIndex: 1,
		ImageTag: "abcd1234", BlurHash: "LEHV6nWB2yk8pyo0adR*.7kCMdnj",
		FileExt: ".jpg", SizeBytes: 1234,
	}
	if err := st.UpsertIndexedImage(img); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	got, err := st.GetIndexedImage(itemID, "Primary", 1)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ImageTag != "abcd1234" || got.SizeBytes != 1234 || got.FileExt != ".jpg" {
		t.Fatalf("unexpected record: %+v", got)
	}

	// Update in place.
	img.ImageTag = "ffff0000"
	img.SizeBytes = 5678
	if err := st.UpsertIndexedImage(img); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, _ = st.GetIndexedImage(itemID, "Primary", 1)
	if got.ImageTag != "ffff0000" || got.SizeBytes != 5678 {
		t.Fatalf("update not applied: %+v", got)
	}
}

func TestImagesP15_GetNotFound(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)

	if _, err := st.GetIndexedImage(itemID, "Primary", 99); err != sql.ErrNoRows {
		t.Fatalf("expected ErrNoRows, got %v", err)
	}
	if _, err := st.GetIndexedImage(itemID, "BadType", 0); err != sql.ErrNoRows {
		t.Fatalf("expected ErrNoRows for invalid type, got %v", err)
	}
	if _, err := st.GetIndexedImage(itemID, "Primary", -1); err != sql.ErrNoRows {
		t.Fatalf("expected ErrNoRows for negative index, got %v", err)
	}
}

func TestImagesP15_Delete(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)

	for _, idx := range []int{1, 2, 3} {
		img := &IndexedImage{ItemID: itemID, ImageType: "Backdrop", ImageIndex: idx, ImageTag: "tag", FileExt: ".jpg"}
		if err := st.UpsertIndexedImage(img); err != nil {
			t.Fatalf("upsert %d: %v", idx, err)
		}
	}
	if err := st.DeleteIndexedImage(itemID, "Backdrop", 2); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := st.GetIndexedImage(itemID, "Backdrop", 2); err != sql.ErrNoRows {
		t.Fatalf("expected deleted index to be gone, got %v", err)
	}

	// DeleteAllIndexedImages.
	if err := st.DeleteAllIndexedImages(itemID, "Backdrop"); err != nil {
		t.Fatalf("delete all: %v", err)
	}
	count, _ := st.CountIndexedImages(itemID, "Backdrop")
	if count != 0 {
		t.Fatalf("expected 0 remaining, got %d", count)
	}
}

func TestImagesP15_ContentTagRefs(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)
	const tag = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, idx := range []int{1, 2} {
		img := &IndexedImage{ItemID: itemID, ImageType: "Primary", ImageIndex: idx, ImageTag: tag, FileExt: ".jpg"}
		if err := st.UpsertIndexedImage(img); err != nil {
			t.Fatalf("upsert %d: %v", idx, err)
		}
	}
	refs, err := st.CountIndexedImageTagRefs(itemID, "Primary", tag)
	if err != nil || refs != 2 {
		t.Fatalf("refs = %d, err=%v; want 2", refs, err)
	}
	if err := st.DeleteIndexedImage(itemID, "Primary", 1); err != nil {
		t.Fatalf("delete first ref: %v", err)
	}
	refs, err = st.CountIndexedImageTagRefs(itemID, "Primary", tag)
	if err != nil || refs != 1 {
		t.Fatalf("refs after delete = %d, err=%v; want 1", refs, err)
	}
}

func TestImagesP15_List(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)

	for _, idx := range []int{3, 1, 2} {
		img := &IndexedImage{ItemID: itemID, ImageType: "Thumb", ImageIndex: idx, ImageTag: "tag", FileExt: ".jpg"}
		if err := st.UpsertIndexedImage(img); err != nil {
			t.Fatalf("upsert %d: %v", idx, err)
		}
	}
	list, err := st.ListIndexedImages(itemID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("expected 3, got %d", len(list))
	}
	// Ordered by index ascending.
	for i, img := range list {
		if img.ImageIndex != i+1 {
			t.Fatalf("expected index %d at position %d, got %d", i+1, i, img.ImageIndex)
		}
	}
}

func TestImagesP15_ReorderForward(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)

	// Create indexes 0..4 with distinct tags.
	for i := 0; i <= 4; i++ {
		img := &IndexedImage{
			ItemID: itemID, ImageType: "Primary", ImageIndex: i,
			ImageTag: "tag" + string(rune('0'+i)), FileExt: ".jpg",
		}
		if err := st.UpsertIndexedImage(img); err != nil {
			t.Fatalf("upsert %d: %v", i, err)
		}
	}

	// Move index 1 to index 3: images 2,3 shift down to 1,2; source goes to 3.
	affected, err := st.ReorderIndexedImage(itemID, "Primary", 1, 3)
	if err != nil {
		t.Fatalf("reorder: %v", err)
	}
	if affected != 1 {
		t.Fatalf("expected 1 affected row, got %d", affected)
	}

	// Verify final state: index 0=tag0, 1=tag2, 2=tag3, 3=tag1, 4=tag4
	expected := map[int]string{0: "tag0", 1: "tag2", 2: "tag3", 3: "tag1", 4: "tag4"}
	for idx, wantTag := range expected {
		got, err := st.GetIndexedImage(itemID, "Primary", idx)
		if err != nil {
			t.Fatalf("get index %d: %v", idx, err)
		}
		if got.ImageTag != wantTag {
			t.Fatalf("index %d: expected tag %s, got %s", idx, wantTag, got.ImageTag)
		}
	}
}

func TestImagesP15_ReorderBackward(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)

	for i := 0; i <= 4; i++ {
		img := &IndexedImage{
			ItemID: itemID, ImageType: "Primary", ImageIndex: i,
			ImageTag: "tag" + string(rune('0'+i)), FileExt: ".jpg",
		}
		if err := st.UpsertIndexedImage(img); err != nil {
			t.Fatalf("upsert %d: %v", i, err)
		}
	}

	// Move index 4 to index 1: images 1,2,3 shift up to 2,3,4; source goes to 1.
	_, err := st.ReorderIndexedImage(itemID, "Primary", 4, 1)
	if err != nil {
		t.Fatalf("reorder: %v", err)
	}

	expected := map[int]string{0: "tag0", 1: "tag4", 2: "tag1", 3: "tag2", 4: "tag3"}
	for idx, wantTag := range expected {
		got, _ := st.GetIndexedImage(itemID, "Primary", idx)
		if got.ImageTag != wantTag {
			t.Fatalf("index %d: expected tag %s, got %s", idx, wantTag, got.ImageTag)
		}
	}
}

func TestImagesP15_ReorderNoOp(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)

	img := &IndexedImage{ItemID: itemID, ImageType: "Primary", ImageIndex: 1, ImageTag: "tag", FileExt: ".jpg"}
	if err := st.UpsertIndexedImage(img); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// Same index: no-op.
	affected, err := st.ReorderIndexedImage(itemID, "Primary", 1, 1)
	if err != nil || affected != 0 {
		t.Fatalf("expected no-op, got affected=%d err=%v", affected, err)
	}

	// Source does not exist.
	affected, err = st.ReorderIndexedImage(itemID, "Primary", 99, 2)
	if err != nil || affected != 0 {
		t.Fatalf("expected no-op for missing source, got affected=%d err=%v", affected, err)
	}
}

func TestImagesP15_ReorderRejectsOutOfRangeAndGaps(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)
	for i := 0; i <= 2; i++ {
		img := &IndexedImage{
			ItemID: itemID, ImageType: "Primary", ImageIndex: i,
			ImageTag: "tag" + string(rune('0'+i)), FileExt: ".jpg",
		}
		if err := st.UpsertIndexedImage(img); err != nil {
			t.Fatalf("upsert %d: %v", i, err)
		}
	}

	for _, target := range []int{3, 999} {
		affected, err := st.ReorderIndexedImage(itemID, "Primary", 1, target)
		if !errors.Is(err, ErrIndexedImageIndexOutOfRange) || affected != 0 {
			t.Fatalf("target %d: affected=%d err=%v", target, affected, err)
		}
	}
	got, err := st.GetIndexedImage(itemID, "Primary", 1)
	if err != nil || got.ImageTag != "tag1" {
		t.Fatalf("invalid reorder changed source: record=%+v err=%v", got, err)
	}

	// A target inside the numeric range but absent from the sequence is also
	// rejected rather than leaving a gap.
	if err := st.DeleteIndexedImage(itemID, "Primary", 1); err != nil {
		t.Fatalf("delete middle row: %v", err)
	}
	affected, err := st.ReorderIndexedImage(itemID, "Primary", 2, 1)
	if !errors.Is(err, ErrIndexedImageIndexOutOfRange) || affected != 0 {
		t.Fatalf("gap target: affected=%d err=%v", affected, err)
	}
}

func TestImagesP15_MaxAndCount(t *testing.T) {
	st := newImagesP15Store(t)
	itemID := seedImagesP15Item(t, st)

	maxIdx, _ := st.MaxIndexedImageIndex(itemID, "Primary")
	if maxIdx != -1 {
		t.Fatalf("expected -1 for empty, got %d", maxIdx)
	}

	for _, idx := range []int{0, 2, 5} {
		img := &IndexedImage{ItemID: itemID, ImageType: "Logo", ImageIndex: idx, ImageTag: "tag", FileExt: ".png"}
		if err := st.UpsertIndexedImage(img); err != nil {
			t.Fatalf("upsert %d: %v", idx, err)
		}
	}
	maxIdx, _ = st.MaxIndexedImageIndex(itemID, "Logo")
	if maxIdx != 5 {
		t.Fatalf("expected max 5, got %d", maxIdx)
	}
	count, _ := st.CountIndexedImages(itemID, "Logo")
	if count != 3 {
		t.Fatalf("expected count 3, got %d", count)
	}
}

func TestImagesP15_CanonicalImageType(t *testing.T) {
	cases := map[string]string{
		"primary":  "Primary",
		"Primary":  "Primary",
		"backdrop": "Backdrop",
		"Backdrop": "Backdrop",
		"art":      "Backdrop",
		"banner":   "Backdrop",
		"thumb":    "Thumb",
		"Thumb":    "Thumb",
		"logo":     "Logo",
		"Logo":     "Logo",
		"unknown":  "",
		"":         "",
	}
	for in, want := range cases {
		if got := CanonicalImageType(in); got != want {
			t.Fatalf("CanonicalImageType(%q): expected %q, got %q", in, want, got)
		}
	}
}
