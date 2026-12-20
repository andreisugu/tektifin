package store

import (
	"fmt"
	"strings"
)

const p2ItemContentTypePrefix = "p2:item_content_type:"

func p2ItemContentTypeKey(itemID string) string {
	return p2ItemContentTypePrefix + NormalizeID(itemID)
}

// SetItemContentType persists a per-item collection-type override without
// changing the items schema. An empty value removes the override. The item
// existence check and meta_kv write share one transaction so a deleted item
// cannot be left with an orphaned override.
func (s *Store) SetItemContentType(itemID, contentType string) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("store is not open")
	}
	itemID = NormalizeID(itemID)
	if itemID == "" {
		return fmt.Errorf("item id is required")
	}
	contentType = strings.TrimSpace(contentType)
	if len(contentType) > 128 || strings.IndexFunc(contentType, func(r rune) bool {
		return r < 0x20 || r == 0x7f
	}) >= 0 {
		return fmt.Errorf("invalid content type")
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE id = ?)`, itemID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return ErrNotFound
	}
	key := p2ItemContentTypeKey(itemID)
	if contentType == "" {
		_, err = tx.Exec(`DELETE FROM meta_kv WHERE key = ?`, key)
	} else {
		_, err = tx.Exec(
			`INSERT INTO meta_kv(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			key, contentType,
		)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// GetItemContentType returns the per-item override, or an empty string when no
// override has been stored. Library fallback is deliberately left to the API
// layer, which also knows the item kind.
func (s *Store) GetItemContentType(itemID string) (string, error) {
	if s == nil {
		return "", fmt.Errorf("store is not open")
	}
	return s.GetMeta(p2ItemContentTypeKey(itemID))
}
