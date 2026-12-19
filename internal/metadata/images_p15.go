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

// indexedImageFileName builds the suffix-based filename for an indexed image
// variant. Index zero is handled by cachedImageFileName because it shares the
// legacy non-indexed cache slot.
func indexedImageFileName(kind string, index int, ext string) string {
	return kind + "_" + strconv.Itoa(index) + ext
}

// cachedImageFileName maps index zero to the legacy <kind>.<ext> path and
// higher indexes to <kind>_<index>.<ext>. Keeping index zero on the legacy path
// makes the indexed and non-indexed handlers read and delete the same bytes.
func cachedImageFileName(kind string, index int, ext string) string {
	if index == 0 {
		return kind + ext
	}
	return indexedImageFileName(kind, index, ext)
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
// unsafe, or no file exists at either extension. Index zero uses the legacy path.
func (f *Fetcher) IndexedImageFilePath(itemID, kind string, index int) string {
	return f.indexedImageFilePath(itemID, kind, index, "")
}

// IndexedImageFilePathForExt returns only the path matching the extension
// recorded in the store. This prevents a stale alternate-extension file from
// being served when the database and disk disagree.
func (f *Fetcher) IndexedImageFilePathForExt(itemID, kind string, index int, ext string) string {
	if ext != ".jpg" && ext != ".png" {
		return ""
	}
	return f.indexedImageFilePath(itemID, kind, index, ext)
}

func (f *Fetcher) indexedImageFilePath(itemID, kind string, index int, ext string) string {
	if f.imagesDir == "" || !isSafeCacheID(itemID) || !isSafeIndexedImageKind(kind) {
		return ""
	}
	if index < 0 || index > maxIndexedImageIndex {
		return ""
	}
	extensions := []string{".jpg", ".png"}
	if ext != "" {
		extensions = []string{ext}
	} else if kind == "Logo" {
		// Match the legacy ImageFilePath preference for Logo artwork.
		extensions = []string{".png", ".jpg"}
	}
	dir := filepath.Join(f.imagesDir, itemID)
	for _, candidateExt := range extensions {
		if p := filepath.Join(dir, cachedImageFileName(kind, index, candidateExt)); fileExists(p) {
			return p
		}
	}
	return ""
}

// indexedImageExtension detects the supported container from the byte signature;
// the image kind is not a reliable indicator of the encoded format.
func indexedImageExtension(data []byte) (string, error) {
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return ".jpg", nil
	}
	if len(data) >= 4 && data[0] == 0x89 && data[1] == 'P' && data[2] == 'N' && data[3] == 'G' {
		return ".png", nil
	}
	return "", fmt.Errorf("unsupported image format")
}

// removeIndexedImageAlternates removes the other container extension after a
// successful overwrite. Index zero also removes files written by the old _0
// naming scheme so they cannot be served as a second image.
func removeIndexedImageAlternates(dir, kind string, index int, keepExt string) error {
	for _, ext := range []string{".jpg", ".png"} {
		if ext == keepExt {
			continue
		}
		p := filepath.Join(dir, cachedImageFileName(kind, index, ext))
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if index == 0 {
		for _, ext := range []string{".jpg", ".png"} {
			p := filepath.Join(dir, indexedImageFileName(kind, 0, ext))
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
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
	ext, err := indexedImageExtension(data)
	if err != nil {
		return "", "", "", err
	}
	dir := filepath.Join(f.imagesDir, itemID)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return "", "", "", err
	}
	dst := filepath.Join(dir, cachedImageFileName(kind, index, ext))
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0640); err != nil {
		return "", "", "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", "", "", err
	}
	if err := removeIndexedImageAlternates(dir, kind, index, ext); err != nil {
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
// Index zero removes the legacy <kind>.<ext> files as well as stale _0 files.
func (f *Fetcher) DeleteIndexedImage(itemID, kind string, index int) {
	if f.imagesDir == "" || !isSafeCacheID(itemID) || !isSafeIndexedImageKind(kind) {
		return
	}
	if index < 0 || index > maxIndexedImageIndex {
		return
	}
	dir := filepath.Join(f.imagesDir, itemID)
	for _, ext := range []string{".jpg", ".png"} {
		_ = os.Remove(filepath.Join(dir, cachedImageFileName(kind, index, ext)))
	}
	if index == 0 {
		for _, ext := range []string{".jpg", ".png"} {
			_ = os.Remove(filepath.Join(dir, indexedImageFileName(kind, 0, ext)))
		}
	}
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
