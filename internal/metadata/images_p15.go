package metadata

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// maxIndexedImageIndex caps the imageIndex path segment to keep filenames bounded.
const maxIndexedImageIndex = 999

// indexedImageFileName builds the legacy suffix-based filename for an indexed
// image variant. New nonzero uploads use content-addressed names instead.
func indexedImageFileName(kind string, index int, ext string) string {
	return kind + "_" + strconv.Itoa(index) + ext
}

// contentAddressedImageFileName builds a stable filename that does not change
// when the database row moves to another image index.
func contentAddressedImageFileName(kind, tag, ext string) string {
	return kind + "_" + tag + ext
}

// cachedImageFileName maps index zero to the legacy <kind>.<ext> path and
// higher indexes to the legacy <kind>_<index>.<ext> path. It is used only for
// index zero and for reading records written before content-addressed names.
func cachedImageFileName(kind string, index int, ext string) string {
	if index == 0 {
		return kind + ext
	}
	return indexedImageFileName(kind, index, ext)
}

// ValidIndexedImageContentTag reports whether tag is a full lowercase-or-upper
// SHA-256 hex digest. Restricting the alphabet also makes it safe for filenames.
func ValidIndexedImageContentTag(tag string) bool {
	if len(tag) != sha256.Size*2 {
		return false
	}
	for _, r := range tag {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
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

// IndexedImageFilePath returns a legacy index-based cached file path if it
// exists. New nonzero records must use IndexedImageFilePathForRecord because
// their filenames intentionally do not contain the mutable image index.
func (f *Fetcher) IndexedImageFilePath(itemID, kind string, index int) string {
	return f.indexedImageFilePath(itemID, kind, index, "")
}

// IndexedImageFilePathForExt returns only the legacy path matching the
// extension recorded in the store.
func (f *Fetcher) IndexedImageFilePathForExt(itemID, kind string, index int, ext string) string {
	if ext != ".jpg" && ext != ".png" {
		return ""
	}
	return f.indexedImageFilePath(itemID, kind, index, ext)
}

// IndexedImageFilePathForRecord resolves the file belonging to one store record.
// Nonzero records with a full content hash use their stable content-addressed
// path. Index zero and legacy records use the old index-based path.
func (f *Fetcher) IndexedImageFilePathForRecord(itemID, kind string, index int, tag, ext string) string {
	if ext != ".jpg" && ext != ".png" {
		return ""
	}
	if index > 0 && ValidIndexedImageContentTag(tag) {
		if f.imagesDir == "" || !isSafeCacheID(itemID) || !isSafeIndexedImageKind(kind) || index > maxIndexedImageIndex {
			return ""
		}
		p := filepath.Join(f.imagesDir, itemID, contentAddressedImageFileName(kind, strings.ToLower(tag), ext))
		if fileExists(p) {
			return p
		}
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
// successful index-zero overwrite. It also removes files written by the old _0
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

// CacheIndexedImageBytes saves raw JPEG/PNG artwork bytes to disk and returns
// (tag, blurhash, ext, err). Nonzero tags are the full SHA-256 digest and name
// the content-addressed file, so reorders never rename files. Index zero keeps
// the legacy path and compact tag. Blurhash is intentionally empty: indexed
// uploads do not decode pixels, keeping their memory use bounded by the 4 MiB
// input cap. The caller must bound data before calling.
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
	sum := sha256.Sum256(data)
	contentTag := hex.EncodeToString(sum[:])
	tag := contentTag
	if index == 0 {
		tag = contentTag[:8]
	}
	dir := filepath.Join(f.imagesDir, itemID)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return "", "", "", err
	}
	name := contentAddressedImageFileName(kind, contentTag, ext)
	if index == 0 {
		name = cachedImageFileName(kind, index, ext)
	}
	dst := filepath.Join(dir, name)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0640); err != nil {
		return "", "", "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", "", "", err
	}
	if index == 0 {
		if err := removeIndexedImageAlternates(dir, kind, index, ext); err != nil {
			return "", "", "", err
		}
	}
	return tag, "", ext, nil
}

// DeleteIndexedImageFile removes the legacy index-based files and, when tag is
// a full content hash, the matching content-addressed file. Callers must ensure
// no other database record references a content-addressed file before deleting it.
func (f *Fetcher) DeleteIndexedImageFile(itemID, kind string, index int, tag, ext string) {
	if f.imagesDir == "" || !isSafeCacheID(itemID) || !isSafeIndexedImageKind(kind) {
		return
	}
	if index < 0 || index > maxIndexedImageIndex {
		return
	}
	dir := filepath.Join(f.imagesDir, itemID)
	for _, candidateExt := range []string{".jpg", ".png"} {
		_ = os.Remove(filepath.Join(dir, cachedImageFileName(kind, index, candidateExt)))
		if index > 0 && ValidIndexedImageContentTag(tag) && (ext == "" || ext == candidateExt) {
			name := contentAddressedImageFileName(kind, strings.ToLower(tag), candidateExt)
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	if index == 0 {
		for _, candidateExt := range []string{".jpg", ".png"} {
			_ = os.Remove(filepath.Join(dir, indexedImageFileName(kind, 0, candidateExt)))
		}
	}
}

// DeleteIndexedImage removes legacy index-based files. New content-addressed
// records should call DeleteIndexedImageFile with their recorded tag and extension.
func (f *Fetcher) DeleteIndexedImage(itemID, kind string, index int) {
	f.DeleteIndexedImageFile(itemID, kind, index, "", "")
}

// DeleteAllIndexedImages removes every nonzero indexed variant of a given kind
// for an item, including both legacy index-based and content-addressed files.
// The caller uses this only when deleting the whole image-type sequence.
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
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		ext := filepath.Ext(name)
		if ext != ".jpg" && ext != ".png" {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}
