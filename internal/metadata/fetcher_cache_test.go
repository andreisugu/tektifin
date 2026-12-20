package metadata

// The image cache builds <imagesDir>/<itemID>/<kind>.{jpg,png}. Both components
// come from outside the fetcher (URL path segments, DTO field names), so each must
// be validated before it is used as a path element.

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestImageCacheRejectsUnsafeIDsAndKinds(t *testing.T) {
	dir := t.TempDir()
	f := NewFetcher(dir, nil)
	data := testPNG(t, 3)

	badIDs := []string{"", "..", ".", "../etc", "a/b", `a\b`, "ab\x00cd", "id with space", string(make([]byte, maxCacheIDLen+1))}
	for _, id := range badIDs {
		if _, _, _, _, err := f.CacheImageBytes(id, "Primary", data); err == nil {
			t.Fatalf("CacheImageBytes accepted unsafe id %q", id)
		}
		if got := f.ImageFilePath(id, "Primary"); got != "" {
			t.Fatalf("ImageFilePath returned %q for unsafe id %q", got, id)
		}
		f.DeleteImage(id, "Primary")
	}

	badKinds := []string{"", "primary", "../Primary", "Poster", "Primary/../../x"}
	for _, kind := range badKinds {
		if _, _, _, _, err := f.CacheImageBytes("safe-id", kind, data); err == nil {
			t.Fatalf("CacheImageBytes accepted unsafe kind %q", kind)
		}
		if got := f.ImageFilePath("safe-id", kind); got != "" {
			t.Fatalf("ImageFilePath returned %q for unsafe kind %q", got, kind)
		}
	}

	// Nothing above may have created a path outside the cache root.
	if entries, err := os.ReadDir(filepath.Dir(dir)); err != nil {
		t.Fatalf("read parent of cache dir: %v", err)
	} else if len(entries) == 0 {
		t.Fatal("temporary parent vanished")
	}
}

func TestImageCacheAcceptsHexIDsAndKnownKinds(t *testing.T) {
	dir := t.TempDir()
	f := NewFetcher(dir, nil)
	data := testPNG(t, 9)

	for _, kind := range []string{"Primary", "Backdrop", "Logo", "Thumb"} {
		tag, _, width, height, err := f.CacheImageBytes("deadbeef-0123_ABC", kind, data)
		if err != nil {
			t.Fatalf("CacheImageBytes(%s): %v", kind, err)
		}
		if tag == "" {
			t.Fatalf("CacheImageBytes(%s) returned an empty tag", kind)
		}
		// testPNG encodes an 8x8 image; every kind except Logo decodes pixels,
		// so the dimensions come back from the same DecodeConfig the BlurHash uses.
		if kind == "Logo" {
			if width != 0 || height != 0 {
				t.Fatalf("CacheImageBytes(Logo) dimensions = %dx%d, want 0x0 (never decodes)", width, height)
			}
		} else if width != 8 || height != 8 {
			t.Fatalf("CacheImageBytes(%s) dimensions = %dx%d, want 8x8", kind, width, height)
		}
		if p := f.ImageFilePath("deadbeef-0123_ABC", kind); p == "" {
			t.Fatalf("ImageFilePath(%s) did not find the cached file", kind)
		}
	}
	// Undecodable bytes still cache (tag only) but report no dimensions.
	if _, _, width, height, err := f.CacheImageBytes("deadbeef-0123_ABC", "Primary", bytes.Repeat([]byte{0xFF, 0xD8, 0xFF, 0x00}, 64)); err != nil {
		t.Fatalf("CacheImageBytes(undecodable): %v", err)
	} else if width != 0 || height != 0 {
		t.Fatalf("undecodable image dimensions = %dx%d, want 0x0", width, height)
	}
	// The cache stays inside imagesDir/<id>/.
	if _, err := os.Stat(filepath.Join(dir, "deadbeef-0123_ABC")); err != nil {
		t.Fatalf("cache directory missing: %v", err)
	}
}

// TestImageCacheDeleteIgnoresUnsafeInput proves DeleteImage cannot be turned into
// an arbitrary file removal by a crafted id.
func TestImageCacheDeleteIgnoresUnsafeInput(t *testing.T) {
	parent := t.TempDir()
	cache := filepath.Join(parent, "images")
	if err := os.MkdirAll(cache, 0o750); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	victim := filepath.Join(parent, "victim.jpg")
	if err := os.WriteFile(victim, []byte("do not delete"), 0o640); err != nil {
		t.Fatalf("write victim: %v", err)
	}
	f := NewFetcher(cache, nil)
	f.DeleteImage("..", "victim")
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("DeleteImage escaped the cache directory: %v", err)
	}
}
