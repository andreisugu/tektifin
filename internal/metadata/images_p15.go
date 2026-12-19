package metadata

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/andreisugu/tektifin/internal/blurhash"
)

// maxIndexedImageIndex caps the imageIndex path segment to keep filenames bounded.
const maxIndexedImageIndex = 999

// indexedImageFileName builds the on-disk filename for an indexed image variant.
// The existing non-indexed cache uses <kind>.jpg / <kind>.png; indexed variants
// use <kind>_<index>.jpg / <kind>_<index>.png so they coexist without collision.
func indexedImageFileName(kind string, index int, ext string) string {
	return kind + "_" + strconv.Itoa(index) + ext
}

// isSafeIndexedImageKind reports whether kind is one of the four artwork slots.
// Same allowlist as isSafeImageKind; kept local so this file is self-contained.
func isSafeIndexedImageKind(kind string) bool {
	switch kind {
	case "Primary", "Backdrop", "Logo", "Thumb":
		return true
	}
	return false
}

// IndexedImageFilePath returns the cached file path for an indexed image variant
// if it exists on disk. Returns "" when the index is out of range, the kind is
// unsafe, or no file exists at either extension.
func (f *Fetcher) IndexedImageFilePath(itemID, kind string, index int) string {
	if f.imagesDir == "" || !isSafeCacheID(itemID) || !isSafeIndexedImageKind(kind) {
		return ""
	}
	if index < 0 || index > maxIndexedImageIndex {
		return ""
	}
	dir := filepath.Join(f.imagesDir, itemID)
	if kind == "Logo" {
		if p := filepath.Join(dir, indexedImageFileName(kind, index, ".png")); fileExists(p) {
			return p
		}
	}
	if p := filepath.Join(dir, indexedImageFileName(kind, index, ".jpg")); fileExists(p) {
		return p
	}
	if p := filepath.Join(dir, indexedImageFileName(kind, index, ".png")); fileExists(p) {
		return p
	}
	return ""
}

// CacheIndexedImageBytes saves raw JPEG/PNG artwork bytes to disk for an indexed
// variant and returns (tag, blurhash, ext, err). The data must already be bounded
// by the caller (the HTTP layer enforces the 4 MiB cap before decoding base64).
func (f *Fetcher) CacheIndexedImageBytes(itemID, kind string, index int, data []byte) (string, string, string, error) {
	if !isSafeCacheID(itemID) {
		return "", "", "", fmt.Errorf("unsafe image cache id %q", itemID)
	}
	if !isSafeIndexedImageKind(kind) {
		return "", "", "", fmt.Errorf("unsafe image kind %q", kind)
	}
	if index < 0 || index > maxIndexedImageIndex {
		return "", "", "", fmt.Errorf("image index %d out of range", index)
	}
	if f.imagesDir == "" || len(data) < 32 {
		return "", "", "", fmt.Errorf("empty image data")
	}
	dir := filepath.Join(f.imagesDir, itemID)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return "", "", "", err
	}
	ext := ".jpg"
	if kind == "Logo" {
		ext = ".png"
	}
	dst := filepath.Join(dir, indexedImageFileName(kind, index, ext))
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0640); err != nil {
		return "", "", "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", "", "", err
	}
	sum := sha256.Sum256(data)
	tag := hex.EncodeToString(sum[:4])
	bh := ""
	if kind != "Logo" {
		bh = blurhash.EncodeBytes(data)
	}
	return tag, bh, ext, nil
}

// DeleteIndexedImage removes one indexed image variant from disk (both extensions).
func (f *Fetcher) DeleteIndexedImage(itemID, kind string, index int) {
	if f.imagesDir == "" || !isSafeCacheID(itemID) || !isSafeIndexedImageKind(kind) {
		return
	}
	if index < 0 || index > maxIndexedImageIndex {
		return
	}
	dir := filepath.Join(f.imagesDir, itemID)
	_ = os.Remove(filepath.Join(dir, indexedImageFileName(kind, index, ".jpg")))
	_ = os.Remove(filepath.Join(dir, indexedImageFileName(kind, index, ".png")))
}

// DeleteAllIndexedImages removes every indexed variant of a given kind for an item.
// Used when the non-indexed (index-0) image is deleted so stale index-N files
// do not linger. The caller decides which indexes to sweep; this removes all
// <kind>_<n>.* files for n >= 1.
func (f *Fetcher) DeleteAllIndexedImages(itemID, kind string) {
	if f.imagesDir == "" || !isSafeCacheID(itemID) || !isSafeIndexedImageKind(kind) {
		return
	}
	dir := filepath.Join(f.imagesDir, itemID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	prefix := kind + "_"
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		rest := name[len(prefix):]
		// rest is "<index>.jpg" or "<index>.png"
		dot := strings.LastIndex(rest, ".")
		if dot <= 0 {
			continue
		}
		idxStr := rest[:dot]
		idx, err := strconv.Atoi(idxStr)
		if err != nil || idx < 1 || idx > maxIndexedImageIndex {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}
