package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

// TestItemImagesInventoryShapeP9 pins the digest-pinned P9 official shape for
// GET /Items/{id}/Images: the Primary entry omits the ImageIndex key and emits
// Height/Width when the dimensions were captured at cache time, the Backdrop
// entry emits ImageIndex 0 plus Height/Width, and a legacy row whose dimensions
// are unknown (stored 0) omits Height/Width entirely (truthful unknown).
func TestItemImagesInventoryShapeP9(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)

	getInventory := func() map[string]map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/Items/"+env.itemID+"/Images", nil)
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleItemImages(rec, req, env.itemID)
		if rec.Code != http.StatusOK {
			t.Fatalf("inventory status = %d body=%s", rec.Code, rec.Body.String())
		}
		var entries []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil {
			t.Fatalf("decode inventory: %v", err)
		}
		byType := map[string]map[string]any{}
		for _, e := range entries {
			byType[e["ImageType"].(string)] = e
		}
		return byType
	}

	// Legacy row: tag present but dimensions unknown (stored 0, no decode ever
	// happened for it) — Height/Width and ImageIndex must all be omitted.
	it, err := env.st.GetItem(env.itemID, "", false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	it.PrimaryImageTag = "legacytag0"
	if err := env.st.UpsertItem(it); err != nil {
		t.Fatalf("upsert legacy item: %v", err)
	}
	inv := getInventory()
	primary, ok := inv["Primary"]
	if !ok {
		t.Fatalf("legacy inventory missing Primary entry: %v", inv)
	}
	for _, key := range []string{"ImageIndex", "Height", "Width"} {
		if _, present := primary[key]; present {
			t.Fatalf("legacy Primary entry must omit %s, got %v", key, primary)
		}
	}

	// Fresh caches via admin upload of real decodable JPEGs persist dimensions.
	upload := func(kind string, data []byte) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/Items/"+env.itemID+"/Images/"+kind, bytes.NewReader(data))
		req = withAuth(req, env.admin, nil, ClientMeta{})
		rec := httptest.NewRecorder()
		env.h.handleUploadItemImage(rec, req, env.itemID, kind)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("upload %s = %d body=%s", kind, rec.Code, rec.Body.String())
		}
	}
	upload("Primary", tinyJPEG(t, 40, 30, 0x11))
	upload("Backdrop", tinyJPEG(t, 64, 48, 0x22))

	inv = getInventory()
	primary = inv["Primary"]
	if primary == nil {
		t.Fatalf("inventory missing Primary entry: %v", inv)
	}
	if _, present := primary["ImageIndex"]; present {
		t.Fatalf("Primary entry must omit ImageIndex (P9), got %v", primary)
	}
	if primary["Width"] != float64(40) || primary["Height"] != float64(30) {
		t.Fatalf("Primary entry dimensions = %vx%v, want 40x30: %v", primary["Width"], primary["Height"], primary)
	}

	backdrop := inv["Backdrop"]
	if backdrop == nil {
		t.Fatalf("inventory missing Backdrop entry: %v", inv)
	}
	if backdrop["ImageIndex"] != float64(0) {
		t.Fatalf("Backdrop entry ImageIndex = %v, want 0 (P9)", backdrop["ImageIndex"])
	}
	if backdrop["Width"] != float64(64) || backdrop["Height"] != float64(48) {
		t.Fatalf("Backdrop entry dimensions = %vx%v, want 64x48: %v", backdrop["Width"], backdrop["Height"], backdrop)
	}

	// Deleting an image clears its stored dimensions with the tag.
	req := httptest.NewRequest(http.MethodDelete, "/Items/"+env.itemID+"/Images/Primary", nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleDeleteItemImage(rec, req, env.itemID, "Primary")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete Primary = %d", rec.Code)
	}
	cleared, err := env.st.GetItem(env.itemID, "", false)
	if err != nil {
		t.Fatalf("get item after delete: %v", err)
	}
	if cleared.PrimaryImageWidth != 0 || cleared.PrimaryImageHeight != 0 {
		t.Fatalf("dimensions survived delete: %dx%d", cleared.PrimaryImageWidth, cleared.PrimaryImageHeight)
	}
	if inv = getInventory(); inv["Primary"] != nil {
		t.Fatalf("Primary entry still listed after delete: %v", inv["Primary"])
	}
}

// TestChapterDtoSentinelP8 pins the digest-pinned P8 official ChapterInfo shape
// on BaseItemDto.Chapters: StartPositionTicks/Name emitted, ImageDateModified
// ALWAYS the .NET DateTime.MinValue sentinel "0001-01-01T00:00:00.0000000Z", and
// ImageTag/ImagePath omitted (Tektifin never extracts chapter images).
func TestChapterDtoSentinelP8(t *testing.T) {
	t.Parallel()
	env := newP15Env(t)

	it, err := env.st.GetItem(env.itemID, "", false)
	if err != nil {
		t.Fatalf("get item: %v", err)
	}
	it.Chapters = []store.Chapter{
		{StartTicks: 0, Name: "Chapter One"},
		{StartTicks: 10_000_000, Name: "Chapter Two"},
	}
	if err := env.st.UpsertItem(it); err != nil {
		t.Fatalf("upsert item with chapters: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/Items/"+env.itemID, nil)
	req = withAuth(req, env.admin, nil, ClientMeta{})
	rec := httptest.NewRecorder()
	env.h.handleGetItem(rec, req, env.itemID)
	if rec.Code != http.StatusOK {
		t.Fatalf("item detail status = %d body=%s", rec.Code, rec.Body.String())
	}
	var dto map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
		t.Fatalf("decode item detail: %v", err)
	}
	chapters, ok := dto["Chapters"].([]any)
	if !ok || len(chapters) != 2 {
		t.Fatalf("Chapters = %v, want 2 entries", dto["Chapters"])
	}
	wantTicks := []float64{0, 10_000_000}
	wantNames := []string{"Chapter One", "Chapter Two"}
	for i, raw := range chapters {
		ch, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("chapter %d is not an object: %v", i, raw)
		}
		if ch["StartPositionTicks"] != wantTicks[i] || ch["Name"] != wantNames[i] {
			t.Fatalf("chapter %d = %v, want ticks=%v name=%q", i, ch, wantTicks[i], wantNames[i])
		}
		if ch["ImageDateModified"] != "0001-01-01T00:00:00.0000000Z" {
			t.Fatalf("chapter %d ImageDateModified = %v, want the MinValue sentinel", i, ch["ImageDateModified"])
		}
		for _, key := range []string{"ImageTag", "ImagePath"} {
			if _, present := ch[key]; present {
				t.Fatalf("chapter %d must omit %s (P8), got %v", i, key, ch)
			}
		}
		if len(ch) != 3 {
			t.Fatalf("chapter %d carries unexpected keys: %v", i, ch)
		}
	}
}
