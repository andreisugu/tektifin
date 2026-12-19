package metadata

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func newImagesP15Fetcher(t *testing.T) *Fetcher {
	t.Helper()
	dir := t.TempDir()
	return NewFetcher(dir, nil)
}

func testJPEGBytes() []byte {
	// Minimal JPEG SOI + APP0 + EOI (enough for the 32-byte minimum check).
	b := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}
	b = append(b, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")...)
	for i := 0; i < 40; i++ {
		b = append(b, byte(i))
	}
	b = append(b, 0xFF, 0xD9)
	return b
}

func testPNGBytes() []byte {
	// PNG signature plus enough synthetic payload for the cache minimum.
	b := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}
	return append(b, make([]byte, 40)...)
}

func TestImagesP15_CacheAndPath(t *testing.T) {
	f := newImagesP15Fetcher(t)
	itemID := "abc123def456"
	data := testJPEGBytes()

	tag, bh, ext, err := f.CacheIndexedImageBytes(itemID, "Primary", 2, data)
	if err != nil {
		t.Fatalf("cache: %v", err)
	}
	if tag == "" || ext != ".jpg" {
		t.Fatalf("unexpected tag=%q ext=%q", tag, ext)
	}
	// BlurHash may be empty for synthetic (non-decodable) test data; the
	// existing CacheImageBytes has the same behavior. We only assert it is
	// a string (possibly empty).
	_ = bh

	p := f.IndexedImageFilePath(itemID, "Primary", 2)
	if p == "" {
		t.Fatalf("expected file path to exist")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("file not on disk: %v", err)
	}

	// Different index must not collide.
	if p := f.IndexedImageFilePath(itemID, "Primary", 3); p != "" {
		t.Fatalf("index 3 should not exist, got %q", p)
	}
}

func TestImagesP15_LogoUsesPNG(t *testing.T) {
	f := newImagesP15Fetcher(t)
	itemID := "abc123def456"
	data := testPNGBytes()

	_, _, ext, err := f.CacheIndexedImageBytes(itemID, "Logo", 0, data)
	if err != nil {
		t.Fatalf("cache: %v", err)
	}
	if ext != ".png" {
		t.Fatalf("expected .png for Logo, got %q", ext)
	}
	p := f.IndexedImageFilePath(itemID, "Logo", 0)
	if p == "" {
		t.Fatalf("expected Logo path")
	}
	if filepath.Ext(p) != ".png" {
		t.Fatalf("expected .png extension, got %q", filepath.Ext(p))
	}
}

func TestImagesP15_ExtensionFollowsBytesAndRemovesAlternate(t *testing.T) {
	f := newImagesP15Fetcher(t)
	itemID := "abc123def456"
	jpeg := testJPEGBytes()
	png := testPNGBytes()

	_, _, ext, err := f.CacheIndexedImageBytes(itemID, "Primary", 1, jpeg)
	if err != nil || ext != ".jpg" {
		t.Fatalf("JPEG cache: ext=%q err=%v", ext, err)
	}
	jpgPath := filepath.Join(f.imagesDir, itemID, "Primary_1.jpg")
	if _, err := os.Stat(jpgPath); err != nil {
		t.Fatalf("JPEG file missing: %v", err)
	}

	_, _, ext, err = f.CacheIndexedImageBytes(itemID, "Primary", 1, png)
	if err != nil || ext != ".png" {
		t.Fatalf("PNG cache: ext=%q err=%v", ext, err)
	}
	if _, err := os.Stat(jpgPath); !os.IsNotExist(err) {
		t.Fatalf("stale JPEG remains after PNG overwrite: %v", err)
	}
	pngPath := filepath.Join(f.imagesDir, itemID, "Primary_1.png")
	got, err := os.ReadFile(pngPath)
	if err != nil || !bytes.Equal(got, png) {
		t.Fatalf("PNG bytes mismatch: err=%v", err)
	}
	if p := f.IndexedImageFilePathForExt(itemID, "Primary", 1, ".jpg"); p != "" {
		t.Fatalf("recorded-extension lookup returned stale JPEG %q", p)
	}
	if p := f.IndexedImageFilePathForExt(itemID, "Primary", 1, ".png"); p != pngPath {
		t.Fatalf("recorded-extension lookup = %q, want %q", p, pngPath)
	}

	// Logo is not a format hint: JPEG stays JPEG and PNG becomes PNG.
	if _, _, ext, err = f.CacheIndexedImageBytes(itemID, "Logo", 0, jpeg); err != nil || ext != ".jpg" {
		t.Fatalf("JPEG Logo: ext=%q err=%v", ext, err)
	}
	if _, _, ext, err = f.CacheIndexedImageBytes(itemID, "Logo", 0, png); err != nil || ext != ".png" {
		t.Fatalf("PNG Logo: ext=%q err=%v", ext, err)
	}
}

func TestImagesP15_IndexZeroLegacyPathAndDelete(t *testing.T) {
	f := newImagesP15Fetcher(t)
	itemID := "abc123def456"
	data := testJPEGBytes()
	if _, _, ext, err := f.CacheIndexedImageBytes(itemID, "Primary", 0, data); err != nil || ext != ".jpg" {
		t.Fatalf("cache index zero: ext=%q err=%v", ext, err)
	}
	legacy := filepath.Join(f.imagesDir, itemID, "Primary.jpg")
	if p := f.IndexedImageFilePath(itemID, "Primary", 0); p != legacy {
		t.Fatalf("index-zero path = %q, want legacy %q", p, legacy)
	}
	stale := filepath.Join(f.imagesDir, itemID, "Primary_0.jpg")
	if err := os.WriteFile(stale, data, 0o640); err != nil {
		t.Fatalf("write stale _0 file: %v", err)
	}
	if _, _, _, err := f.CacheIndexedImageBytes(itemID, "Primary", 0, testPNGBytes()); err != nil {
		t.Fatalf("overwrite index zero: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("stale legacy JPEG remains: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale _0 file remains: %v", err)
	}

	f.DeleteIndexedImage(itemID, "Primary", 0)
	if p := f.IndexedImageFilePath(itemID, "Primary", 0); p != "" {
		t.Fatalf("index zero still resolves after delete: %q", p)
	}
	if _, err := os.Stat(filepath.Join(f.imagesDir, itemID, "Primary.png")); !os.IsNotExist(err) {
		t.Fatalf("legacy PNG remains after delete: %v", err)
	}
}

func TestImagesP15_Delete(t *testing.T) {
	f := newImagesP15Fetcher(t)
	itemID := "abc123def456"
	data := testJPEGBytes()

	for _, idx := range []int{1, 2, 3} {
		if _, _, _, err := f.CacheIndexedImageBytes(itemID, "Backdrop", idx, data); err != nil {
			t.Fatalf("cache %d: %v", idx, err)
		}
	}

	f.DeleteIndexedImage(itemID, "Backdrop", 2)
	if p := f.IndexedImageFilePath(itemID, "Backdrop", 2); p != "" {
		t.Fatalf("index 2 should be deleted, got %q", p)
	}
	if p := f.IndexedImageFilePath(itemID, "Backdrop", 1); p == "" {
		t.Fatalf("index 1 should still exist")
	}

	f.DeleteAllIndexedImages(itemID, "Backdrop")
	for _, idx := range []int{1, 3} {
		if p := f.IndexedImageFilePath(itemID, "Backdrop", idx); p != "" {
			t.Fatalf("index %d should be swept, got %q", idx, p)
		}
	}
}

func TestImagesP15_UnsafeInputs(t *testing.T) {
	f := newImagesP15Fetcher(t)
	data := testJPEGBytes()

	if _, _, _, err := f.CacheIndexedImageBytes("../escape", "Primary", 0, data); err == nil {
		t.Fatalf("expected error for unsafe id")
	}
	if _, _, _, err := f.CacheIndexedImageBytes("safeid", "BadKind", 0, data); err == nil {
		t.Fatalf("expected error for unsafe kind")
	}
	if _, _, _, err := f.CacheIndexedImageBytes("safeid", "Primary", -1, data); err == nil {
		t.Fatalf("expected error for negative index")
	}
	if _, _, _, err := f.CacheIndexedImageBytes("safeid", "Primary", 10000, data); err == nil {
		t.Fatalf("expected error for index too large")
	}
	if _, _, _, err := f.CacheIndexedImageBytes("safeid", "Primary", 0, []byte("short")); err == nil {
		t.Fatalf("expected error for tiny data")
	}

	if p := f.IndexedImageFilePath("../escape", "Primary", 0); p != "" {
		t.Fatalf("expected empty path for unsafe id")
	}
	if p := f.IndexedImageFilePath("safeid", "BadKind", 0); p != "" {
		t.Fatalf("expected empty path for unsafe kind")
	}
}

func TestImagesP15_IndexedFileName(t *testing.T) {
	name := indexedImageFileName("Primary", 5, ".jpg")
	if name != "Primary_5.jpg" {
		t.Fatalf("expected Primary_5.jpg, got %q", name)
	}
	name = indexedImageFileName("Logo", 0, ".png")
	if name != "Logo_0.png" {
		t.Fatalf("expected Logo_0.png, got %q", name)
	}
}
