package metadata

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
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
	if !ValidIndexedImageContentTag(tag) || ext != ".jpg" {
		t.Fatalf("unexpected tag=%q ext=%q", tag, ext)
	}
	if bh != "" {
		t.Fatalf("indexed upload decoded pixels for blurhash %q", bh)
	}

	p := f.IndexedImageFilePathForRecord(itemID, "Primary", 2, tag, ext)
	if p == "" {
		t.Fatalf("expected file path to exist")
	}
	if want := "Primary_" + tag + ".jpg"; filepath.Base(p) != want {
		t.Fatalf("content path = %q, want %q", filepath.Base(p), want)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("file not on disk: %v", err)
	}
	missingTag := strings.Repeat("0", 64)
	if missingTag == tag {
		missingTag = strings.Repeat("1", 64)
	}
	if p := f.IndexedImageFilePathForRecord(itemID, "Primary", 2, missingTag, ext); p != "" {
		t.Fatalf("unknown content tag resolved to %q", p)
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

func TestImagesP15_ExtensionFollowsBytes(t *testing.T) {
	f := newImagesP15Fetcher(t)
	itemID := "abc123def456"
	jpeg := testJPEGBytes()
	png := testPNGBytes()

	jpegTag, _, ext, err := f.CacheIndexedImageBytes(itemID, "Primary", 1, jpeg)
	if err != nil || ext != ".jpg" {
		t.Fatalf("JPEG cache: ext=%q err=%v", ext, err)
	}
	jpgPath := f.IndexedImageFilePathForRecord(itemID, "Primary", 1, jpegTag, ext)
	got, err := os.ReadFile(jpgPath)
	if err != nil || !bytes.Equal(got, jpeg) {
		t.Fatalf("JPEG bytes mismatch: err=%v", err)
	}

	pngTag, _, ext, err := f.CacheIndexedImageBytes(itemID, "Primary", 1, png)
	if err != nil || ext != ".png" {
		t.Fatalf("PNG cache: ext=%q err=%v", ext, err)
	}
	pngPath := f.IndexedImageFilePathForRecord(itemID, "Primary", 1, pngTag, ext)
	got, err = os.ReadFile(pngPath)
	if err != nil || !bytes.Equal(got, png) {
		t.Fatalf("PNG bytes mismatch: err=%v", err)
	}
	if jpgPath == pngPath {
		t.Fatal("different content received the same path")
	}

	// Logo is not a format hint: JPEG stays JPEG and PNG becomes PNG. Index
	// zero retains the legacy alternate-extension cleanup.
	if _, _, ext, err = f.CacheIndexedImageBytes(itemID, "Logo", 0, jpeg); err != nil || ext != ".jpg" {
		t.Fatalf("JPEG Logo: ext=%q err=%v", ext, err)
	}
	if _, _, ext, err = f.CacheIndexedImageBytes(itemID, "Logo", 0, png); err != nil || ext != ".png" {
		t.Fatalf("PNG Logo: ext=%q err=%v", ext, err)
	}
	if _, err := os.Stat(filepath.Join(f.imagesDir, itemID, "Logo.jpg")); !os.IsNotExist(err) {
		t.Fatalf("stale legacy JPEG remains: %v", err)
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

func TestImagesP15_DeleteAndSweepContentFiles(t *testing.T) {
	f := newImagesP15Fetcher(t)
	itemID := "abc123def456"
	tags := map[int]string{}
	exts := map[int]string{}
	for _, idx := range []int{1, 2, 3} {
		data := append(testJPEGBytes(), byte(idx))
		tag, _, ext, err := f.CacheIndexedImageBytes(itemID, "Backdrop", idx, data)
		if err != nil {
			t.Fatalf("cache %d: %v", idx, err)
		}
		tags[idx], exts[idx] = tag, ext
	}

	f.DeleteIndexedImageFile(itemID, "Backdrop", 2, tags[2], exts[2])
	if p := f.IndexedImageFilePathForRecord(itemID, "Backdrop", 2, tags[2], exts[2]); p != "" {
		t.Fatalf("index 2 should be deleted, got %q", p)
	}
	if p := f.IndexedImageFilePathForRecord(itemID, "Backdrop", 1, tags[1], exts[1]); p == "" {
		t.Fatalf("index 1 should still exist")
	}

	f.DeleteAllIndexedImages(itemID, "Backdrop")
	for _, idx := range []int{1, 3} {
		if p := f.IndexedImageFilePathForRecord(itemID, "Backdrop", idx, tags[idx], exts[idx]); p != "" {
			t.Fatalf("index %d should be swept, got %q", idx, p)
		}
	}
}

func TestImagesP15_DuplicateContentSharesStablePath(t *testing.T) {
	f := newImagesP15Fetcher(t)
	data := testJPEGBytes()
	tag1, _, ext1, err := f.CacheIndexedImageBytes("abc123", "Primary", 1, data)
	if err != nil {
		t.Fatalf("cache index 1: %v", err)
	}
	tag2, _, ext2, err := f.CacheIndexedImageBytes("abc123", "Primary", 2, data)
	if err != nil {
		t.Fatalf("cache index 2: %v", err)
	}
	if tag1 != tag2 || ext1 != ext2 {
		t.Fatalf("duplicate content tags differ: %q/%q", tag1, tag2)
	}
	p1 := f.IndexedImageFilePathForRecord("abc123", "Primary", 1, tag1, ext1)
	p2 := f.IndexedImageFilePathForRecord("abc123", "Primary", 2, tag2, ext2)
	if p1 == "" || p1 != p2 {
		t.Fatalf("duplicate content paths = %q and %q", p1, p2)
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
	for _, tag := range []string{"", "abcd1234", strings.Repeat("g", 64), "../" + strings.Repeat("a", 61)} {
		if ValidIndexedImageContentTag(tag) {
			t.Fatalf("unsafe content tag accepted: %q", tag)
		}
	}
}

func TestImagesP15_IndexedFileName(t *testing.T) {
	if name := indexedImageFileName("Primary", 5, ".jpg"); name != "Primary_5.jpg" {
		t.Fatalf("expected Primary_5.jpg, got %q", name)
	}
	if name := indexedImageFileName("Logo", 0, ".png"); name != "Logo_0.png" {
		t.Fatalf("expected Logo_0.png, got %q", name)
	}
	tag := strings.Repeat("a", 64)
	if name := contentAddressedImageFileName("Primary", tag, ".jpg"); name != "Primary_"+tag+".jpg" {
		t.Fatalf("unexpected content filename %q", name)
	}
}
