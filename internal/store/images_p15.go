package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrIndexedImageIndexOutOfRange reports a reorder target that would create a
// gap or extend the existing image sequence.
var ErrIndexedImageIndexOutOfRange = errors.New("indexed image target out of range")

const maxReorderImageIndex = 999

// IndexedImage represents one indexed image variant of an item (P1-5).
// The existing items table stores only the index-0 slot per image type
// (primary_image_tag, backdrop_image_tag, ...). Additional indexes for the
// same image type are tracked here so the integrator can wire the
// /Items/{itemId}/Images/{imageType}/{imageIndex} routes.
type IndexedImage struct {
	ItemID     string `json:"item_id"`
	ImageType  string `json:"image_type"` // Primary | Backdrop | Logo | Thumb
	ImageIndex int    `json:"image_index"`
	ImageTag   string `json:"image_tag"`
	BlurHash   string `json:"blur_hash"`
	FileExt    string `json:"file_ext"` // .jpg | .png
	SizeBytes  int64  `json:"size_bytes"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
}

// imagesP15Schema is the idempotent DDL for the indexed-image table. It is
// executed by MigrateImagesP15, which the integrator calls from the main
// migration chain (or directly in tests).
const imagesP15Schema = `
CREATE TABLE IF NOT EXISTS item_images_indexed (
	item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	image_type TEXT NOT NULL,
	image_index INTEGER NOT NULL,
	image_tag TEXT NOT NULL,
	blur_hash TEXT NOT NULL DEFAULT '',
	file_ext TEXT NOT NULL DEFAULT '.jpg',
	size_bytes INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (item_id, image_type, image_index)
);
CREATE INDEX IF NOT EXISTS idx_item_images_indexed_type
	ON item_images_indexed(item_id, image_type, image_index);
CREATE INDEX IF NOT EXISTS idx_item_images_indexed_tag
	ON item_images_indexed(item_id, image_type, image_tag);
`

// MigrateImagesP15 creates the indexed-image table if it does not exist.
// Idempotent: safe to call on every startup. The integrator wires this into
// the main migrate() chain; tests may call it directly.
func (s *Store) MigrateImagesP15() error {
	_, err := s.db.Exec(imagesP15Schema)
	return err
}

// validImageType reports whether t is one of the four Jellyfin image slots.
func validImageType(t string) bool {
	switch t {
	case "Primary", "Backdrop", "Logo", "Thumb":
		return true
	}
	return false
}

// GetIndexedImage returns the indexed image record for (itemID, imageType, imageIndex).
// Returns sql.ErrNoRows when the index is not present.
func (s *Store) GetIndexedImage(itemID, imageType string, imageIndex int) (*IndexedImage, error) {
	itemID = NormalizeID(itemID)
	if !validImageType(imageType) || imageIndex < 0 {
		return nil, sql.ErrNoRows
	}
	row := s.reader().QueryRow(
		`SELECT item_id, image_type, image_index, image_tag, blur_hash, file_ext, size_bytes, created_at, updated_at
		 FROM item_images_indexed
		 WHERE item_id = ? AND image_type = ? AND image_index = ?`,
		itemID, imageType, imageIndex)
	img := &IndexedImage{}
	if err := row.Scan(&img.ItemID, &img.ImageType, &img.ImageIndex, &img.ImageTag,
		&img.BlurHash, &img.FileExt, &img.SizeBytes, &img.CreatedAt, &img.UpdatedAt); err != nil {
		return nil, err
	}
	return img, nil
}

// ListIndexedImages returns all indexed images for an item, ordered by type then index.
func (s *Store) ListIndexedImages(itemID string) ([]*IndexedImage, error) {
	itemID = NormalizeID(itemID)
	rows, err := s.reader().Query(
		`SELECT item_id, image_type, image_index, image_tag, blur_hash, file_ext, size_bytes, created_at, updated_at
		 FROM item_images_indexed
		 WHERE item_id = ?
		 ORDER BY image_type, image_index`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*IndexedImage, 0, 8)
	for rows.Next() {
		img := &IndexedImage{}
		if err := rows.Scan(&img.ItemID, &img.ImageType, &img.ImageIndex, &img.ImageTag,
			&img.BlurHash, &img.FileExt, &img.SizeBytes, &img.CreatedAt, &img.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, img)
	}
	return out, rows.Err()
}

// UpsertIndexedImage inserts or replaces one indexed image record.
func (s *Store) UpsertIndexedImage(img *IndexedImage) error {
	img.ItemID = NormalizeID(img.ItemID)
	if !validImageType(img.ImageType) || img.ImageIndex < 0 {
		return fmt.Errorf("invalid indexed image: type=%q index=%d", img.ImageType, img.ImageIndex)
	}
	now := time.Now().Unix()
	if img.CreatedAt == 0 {
		img.CreatedAt = now
	}
	img.UpdatedAt = now
	_, err := s.db.Exec(
		`INSERT INTO item_images_indexed
			(item_id, image_type, image_index, image_tag, blur_hash, file_ext, size_bytes, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(item_id, image_type, image_index) DO UPDATE SET
			image_tag = excluded.image_tag,
			blur_hash = excluded.blur_hash,
			file_ext = excluded.file_ext,
			size_bytes = excluded.size_bytes,
			updated_at = excluded.updated_at`,
		img.ItemID, img.ImageType, img.ImageIndex, img.ImageTag, img.BlurHash,
		img.FileExt, img.SizeBytes, img.CreatedAt, img.UpdatedAt)
	return err
}

// DeleteIndexedImage removes one indexed image record.
func (s *Store) DeleteIndexedImage(itemID, imageType string, imageIndex int) error {
	itemID = NormalizeID(itemID)
	if !validImageType(imageType) || imageIndex < 0 {
		return nil
	}
	_, err := s.db.Exec(
		`DELETE FROM item_images_indexed WHERE item_id = ? AND image_type = ? AND image_index = ?`,
		itemID, imageType, imageIndex)
	return err
}

// DeleteIndexedImageAndShift removes one nonzero indexed image and shifts
// later indexes down by one in the same transaction. Official Backdrop delete
// behavior compacts the sequence; content-addressed files do not need renames.
func (s *Store) DeleteIndexedImageAndShift(itemID, imageType string, imageIndex int) error {
	itemID = NormalizeID(itemID)
	if !validImageType(imageType) || imageIndex <= 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(
		`DELETE FROM item_images_indexed WHERE item_id = ? AND image_type = ? AND image_index = ?`,
		itemID, imageType, imageIndex)
	if err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return nil
	}
	var maxIndex sql.NullInt64
	if err := tx.QueryRow(
		`SELECT MAX(image_index) FROM item_images_indexed WHERE item_id = ? AND image_type = ?`,
		itemID, imageType).Scan(&maxIndex); err != nil {
		return err
	}
	if maxIndex.Valid {
		now := time.Now().Unix()
		for index := imageIndex + 1; index <= int(maxIndex.Int64); index++ {
			if _, err := tx.Exec(
				`UPDATE item_images_indexed SET image_index = ?, updated_at = ?
				 WHERE item_id = ? AND image_type = ? AND image_index = ?`,
				index-1, now, itemID, imageType, index); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// DeleteAllIndexedImages removes every indexed image record for an item and type.
func (s *Store) DeleteAllIndexedImages(itemID, imageType string) error {
	itemID = NormalizeID(itemID)
	if !validImageType(imageType) {
		return nil
	}
	_, err := s.db.Exec(
		`DELETE FROM item_images_indexed WHERE item_id = ? AND image_type = ?`,
		itemID, imageType)
	return err
}

// ReorderIndexedImage moves the image at (itemID, imageType, fromIndex) to toIndex.
// Images between fromIndex and toIndex are shifted by one to avoid collisions.
// Returns the number of rows affected (0 if the source index did not exist).
// A target must already exist in the sequence; moving beyond its maximum or
// into a gap is rejected instead of creating a new hole in the sequence.
//
// The reorder is done in a single transaction so concurrent requests cannot
// observe a partially-shifted sequence. The source row is temporarily moved to
// index -1 before the shift so the PRIMARY KEY never collides mid-transaction.
func (s *Store) ReorderIndexedImage(itemID, imageType string, fromIndex, toIndex int) (int, error) {
	itemID = NormalizeID(itemID)
	if !validImageType(imageType) || fromIndex < 0 || toIndex < 0 || fromIndex == toIndex {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	// Verify the source exists before validating the target. Preserve the
	// handler's 404 behavior for a missing source even when newIndex is invalid.
	var count int
	err = tx.QueryRow(
		`SELECT COUNT(*) FROM item_images_indexed WHERE item_id = ? AND image_type = ? AND image_index = ?`,
		itemID, imageType, fromIndex).Scan(&count)
	if err != nil {
		return 0, err
	}
	if count == 0 {
		return 0, nil
	}
	if fromIndex > maxReorderImageIndex || toIndex > maxReorderImageIndex {
		return 0, ErrIndexedImageIndexOutOfRange
	}

	var maxIndex sql.NullInt64
	if err := tx.QueryRow(
		`SELECT MAX(image_index) FROM item_images_indexed WHERE item_id = ? AND image_type = ?`,
		itemID, imageType).Scan(&maxIndex); err != nil {
		return 0, err
	}
	if !maxIndex.Valid || toIndex > int(maxIndex.Int64) {
		return 0, ErrIndexedImageIndexOutOfRange
	}
	lo, hi := fromIndex, toIndex
	if lo > hi {
		lo, hi = hi, lo
	}
	var sequenceCount int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM item_images_indexed
		 WHERE item_id = ? AND image_type = ? AND image_index BETWEEN ? AND ?`,
		itemID, imageType, lo, hi).Scan(&sequenceCount); err != nil {
		return 0, err
	}
	if sequenceCount != hi-lo+1 {
		return 0, ErrIndexedImageIndexOutOfRange
	}

	now := time.Now().Unix()

	// Step 1: park the source at a temporary negative index to free fromIndex.
	if _, err := tx.Exec(
		`UPDATE item_images_indexed SET image_index = -1, updated_at = ?
		 WHERE item_id = ? AND image_type = ? AND image_index = ?`,
		now, itemID, imageType, fromIndex); err != nil {
		return 0, err
	}

	// Step 2: shift neighbors one row at a time in an order that never collides
	// with a still-occupied index. SQLite does not guarantee the processing
	// order of a multi-row UPDATE, so we issue individual statements.
	if fromIndex < toIndex {
		// Forward: (fromIndex, toIndex] shift down by one. Process ascending:
		// each target index was freed by the previous step (or by parking).
		for i := fromIndex + 1; i <= toIndex; i++ {
			if _, err := tx.Exec(
				`UPDATE item_images_indexed SET image_index = ?, updated_at = ?
				 WHERE item_id = ? AND image_type = ? AND image_index = ?`,
				i-1, now, itemID, imageType, i); err != nil {
				return 0, err
			}
		}
	} else {
		// Backward: [toIndex, fromIndex) shift up by one. Process descending:
		// each target index was freed by the previous step (or by parking).
		for i := fromIndex - 1; i >= toIndex; i-- {
			if _, err := tx.Exec(
				`UPDATE item_images_indexed SET image_index = ?, updated_at = ?
				 WHERE item_id = ? AND image_type = ? AND image_index = ?`,
				i+1, now, itemID, imageType, i); err != nil {
				return 0, err
			}
		}
	}

	// Step 3: move the parked source to its final index.
	res, err := tx.Exec(
		`UPDATE item_images_indexed SET image_index = ?, updated_at = ?
		 WHERE item_id = ? AND image_type = ? AND image_index = -1`,
		toIndex, now, itemID, imageType)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	affected, _ := res.RowsAffected()
	return int(affected), nil
}

// MaxIndexedImageIndex returns the highest imageIndex for (itemID, imageType),
// or -1 when no indexed images exist for that type.
func (s *Store) MaxIndexedImageIndex(itemID, imageType string) (int, error) {
	itemID = NormalizeID(itemID)
	if !validImageType(imageType) {
		return -1, nil
	}
	var maxIdx sql.NullInt64
	err := s.reader().QueryRow(
		`SELECT MAX(image_index) FROM item_images_indexed WHERE item_id = ? AND image_type = ?`,
		itemID, imageType).Scan(&maxIdx)
	if err != nil {
		return -1, err
	}
	if !maxIdx.Valid {
		return -1, nil
	}
	return int(maxIdx.Int64), nil
}

// CountIndexedImages returns the number of indexed images for (itemID, imageType).
func (s *Store) CountIndexedImages(itemID, imageType string) (int, error) {
	itemID = NormalizeID(itemID)
	if !validImageType(imageType) {
		return 0, nil
	}
	var count int
	err := s.reader().QueryRow(
		`SELECT COUNT(*) FROM item_images_indexed WHERE item_id = ? AND image_type = ?`,
		itemID, imageType).Scan(&count)
	return count, err
}

// CountIndexedImageTagRefs returns how many rows reference one content tag.
// Content-addressed files are removed only when this count reaches zero, so
// duplicate uploads at different indexes cannot delete each other's bytes.
func (s *Store) CountIndexedImageTagRefs(itemID, imageType, imageTag string) (int, error) {
	itemID = NormalizeID(itemID)
	if !validImageType(imageType) || imageTag == "" {
		return 0, nil
	}
	var count int
	err := s.reader().QueryRow(
		`SELECT COUNT(*) FROM item_images_indexed
		 WHERE item_id = ? AND image_type = ? AND image_tag = ?`,
		itemID, imageType, imageTag).Scan(&count)
	return count, err
}

// CanonicalImageType maps a client-supplied imageType string to the canonical
// Jellyfin slot name. Returns "" for unknown types.
func CanonicalImageType(t string) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "primary":
		return "Primary"
	case "backdrop", "art", "banner":
		return "Backdrop"
	case "thumb":
		return "Thumb"
	case "logo":
		return "Logo"
	}
	return ""
}
