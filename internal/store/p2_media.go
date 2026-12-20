package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// p2ItemByIDTx reads a complete item inside the caller's transaction. Keeping
// the read on tx is important: Store uses one writer connection, and trying to
// hydrate through s.reader while a write transaction is open can deadlock.
func p2ItemByIDTx(tx *sql.Tx, id string) (*Item, error) {
	it, err := scanItem(tx.QueryRow(selectItemCols+` FROM items i WHERE i.id = ?`, NormalizeID(id)))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return it, nil
}

// p2MediaStreamsTx is the transactional counterpart of GetMediaStreams.
func p2MediaStreamsTx(tx *sql.Tx, itemID string) ([]MediaStream, error) {
	rows, err := tx.Query(`
		SELECT item_id, stream_index, stream_type, codec, language, title, display_title,
		       width, height, bit_depth, frame_rate, video_range, video_range_type,
		       channels, channel_layout, sample_rate,
		       is_default, is_forced, hearing_impaired, is_external, external_rel_path
		FROM media_streams WHERE item_id = ? ORDER BY stream_index ASC`, NormalizeID(itemID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MediaStream, 0)
	for rows.Next() {
		var ms MediaStream
		var defaultInt, forcedInt, hearingInt, externalInt int
		if err := rows.Scan(
			&ms.ItemID, &ms.StreamIndex, &ms.StreamType, &ms.Codec, &ms.Language, &ms.Title, &ms.DisplayTitle,
			&ms.Width, &ms.Height, &ms.BitDepth, &ms.FrameRate, &ms.VideoRange, &ms.VideoRangeType,
			&ms.Channels, &ms.ChannelLayout, &ms.SampleRate,
			&defaultInt, &forcedInt, &hearingInt, &externalInt, &ms.ExternalRelPath,
		); err != nil {
			return nil, err
		}
		ms.IsDefault = defaultInt != 0
		ms.IsForced = forcedInt != 0
		ms.HearingImpaired = hearingInt != 0
		ms.IsExternal = externalInt != 0
		out = append(out, ms)
	}
	return out, rows.Err()
}

func p2VersionFromItem(it *Item, streams []MediaStream) MediaVersion {
	id := it.ID
	if id == "" {
		id = DeterministicID("version:" + it.RelPath)
	}
	return MediaVersion{
		ID:           id,
		Name:         it.Name,
		RelPath:      it.RelPath,
		SizeBytes:    it.SizeBytes,
		MtimeUnix:    it.MtimeUnix,
		Container:    it.Container,
		RuntimeTicks: it.RuntimeTicks,
		Streams:      streams,
	}
}

func p2VersionKeys(v MediaVersion, ids, paths map[string]struct{}) {
	if id := NormalizeID(v.ID); id != "" {
		ids[id] = struct{}{}
	}
	if path := strings.ToLower(strings.TrimSpace(v.RelPath)); path != "" {
		paths[path] = struct{}{}
	}
}

func p2VersionSeen(v MediaVersion, ids, paths map[string]struct{}) bool {
	if id := NormalizeID(v.ID); id != "" {
		if _, ok := ids[id]; ok {
			return true
		}
	}
	if path := strings.ToLower(strings.TrimSpace(v.RelPath)); path != "" {
		if _, ok := paths[path]; ok {
			return true
		}
	}
	return false
}

// MergeItemVersions merges the items after primaryID into primaryID's persisted
// Versions JSON. A secondary item with a media path becomes a MediaVersion; any
// nested versions are flattened as well. Existing primary versions are retained,
// and duplicate IDs or paths are ignored. The complete operation is one
// transaction, so a missing secondary item leaves the primary untouched.
func (s *Store) MergeItemVersions(primaryID string, secondaryIDs []string) error {
	primaryID = NormalizeID(primaryID)
	if primaryID == "" || len(secondaryIDs) == 0 {
		return fmt.Errorf("at least two item ids are required")
	}
	ids := make([]string, 0, len(secondaryIDs))
	seenIDs := map[string]struct{}{primaryID: {}}
	for _, raw := range secondaryIDs {
		id := NormalizeID(raw)
		if id == "" {
			return fmt.Errorf("empty item id")
		}
		if _, exists := seenIDs[id]; exists {
			return fmt.Errorf("duplicate item id %q", raw)
		}
		seenIDs[id] = struct{}{}
		ids = append(ids, id)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	primary, err := p2ItemByIDTx(tx, primaryID)
	if err != nil {
		return err
	}
	versions := append([]MediaVersion(nil), primary.Versions...)
	versionIDs := make(map[string]struct{})
	versionPaths := make(map[string]struct{})
	for _, v := range versions {
		p2VersionKeys(v, versionIDs, versionPaths)
	}
	for _, id := range ids {
		secondary, err := p2ItemByIDTx(tx, id)
		if err != nil {
			return err
		}
		streams, err := p2MediaStreamsTx(tx, id)
		if err != nil {
			return err
		}
		candidates := make([]MediaVersion, 0, 1+len(secondary.Versions))
		// A grouping row can have versions but no file of its own. In that case
		// only its nested versions are meaningful; a file row is also a version.
		if secondary.RelPath != "" {
			candidates = append(candidates, p2VersionFromItem(secondary, streams))
		}
		candidates = append(candidates, secondary.Versions...)
		for _, candidate := range candidates {
			if candidate.ID == "" && candidate.RelPath == "" {
				continue
			}
			if p2VersionSeen(candidate, versionIDs, versionPaths) {
				continue
			}
			if candidate.ID == "" {
				candidate.ID = DeterministicID("version:" + candidate.RelPath)
			}
			if candidate.Streams == nil {
				candidate.Streams = []MediaStream{}
			}
			versions = append(versions, candidate)
			p2VersionKeys(candidate, versionIDs, versionPaths)
		}
	}
	encoded, err := json.Marshal(nonNilVersions(versions))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE items SET versions_json = ?, updated_at = ? WHERE id = ?`, string(encoded), nowUnix(), primaryID); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteAlternateSources clears all merged alternate versions on one item.
func (s *Store) DeleteAlternateSources(itemID string) error {
	itemID = NormalizeID(itemID)
	if itemID == "" {
		return ErrNotFound
	}
	res, err := s.db.Exec(`UPDATE items SET versions_json = '[]', updated_at = ? WHERE id = ?`, nowUnix(), itemID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateItemSubtitles replaces only external subtitle rows. Embedded subtitles,
// video, and audio rows are preserved. Existing external indexes are retained
// when possible; new or colliding rows receive an index above the previous
// maximum rather than reusing an index that a client may already have cached.
func (s *Store) UpdateItemSubtitles(itemID string, subtitles []MediaStream) error {
	itemID = NormalizeID(itemID)
	if itemID == "" {
		return ErrNotFound
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRow(`SELECT 1 FROM items WHERE id = ?`, itemID).Scan(&exists); err == sql.ErrNoRows {
		return ErrNotFound
	} else if err != nil {
		return err
	}

	rows, err := tx.Query(`SELECT stream_index, stream_type, is_external FROM media_streams WHERE item_id = ?`, itemID)
	if err != nil {
		return err
	}
	used := make(map[int]struct{})
	maxIndex := -1
	for rows.Next() {
		var index int
		var streamType string
		var external int
		if err := rows.Scan(&index, &streamType, &external); err != nil {
			_ = rows.Close()
			return err
		}
		if index > maxIndex {
			maxIndex = index
		}
		// External subtitle rows are about to be replaced and therefore do not
		// reserve their indexes. Every other row does.
		if !strings.EqualFold(streamType, "Subtitle") || external == 0 {
			used[index] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM media_streams WHERE item_id = ? AND LOWER(stream_type) = 'subtitle' AND is_external = 1`, itemID); err != nil {
		return err
	}

	stmt, err := tx.Prepare(`
		INSERT INTO media_streams(
			item_id, stream_index, stream_type, codec, language, title, display_title,
			width, height, bit_depth, frame_rate, video_range, video_range_type,
			channels, channel_layout, sample_rate,
			is_default, is_forced, hearing_impaired, is_external, external_rel_path
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	nextIndex := maxIndex + 1
	for _, ms := range subtitles {
		if ms.StreamType != "" && !strings.EqualFold(ms.StreamType, "Subtitle") {
			return fmt.Errorf("not a subtitle stream")
		}
		if strings.TrimSpace(ms.ExternalRelPath) == "" {
			return fmt.Errorf("external subtitle path is required")
		}
		ms.ItemID = itemID
		ms.StreamType = "Subtitle"
		ms.IsExternal = true
		index := ms.StreamIndex
		if index < 0 {
			index = nextIndex
		}
		var collision bool
		if _, collision = used[index]; collision {
			index = nextIndex
			for {
				if _, collision = used[index]; !collision {
					break
				}
				index++
			}
		}
		for {
			if _, collision = used[index]; !collision {
				break
			}
			index = nextIndex
			nextIndex++
		}
		used[index] = struct{}{}
		if index > maxIndex {
			maxIndex = index
		}
		if index >= nextIndex {
			nextIndex = index + 1
		}
		ms.StreamIndex = index
		if _, err := stmt.Exec(
			itemID, ms.StreamIndex, ms.StreamType, ms.Codec, ms.Language, ms.Title, ms.DisplayTitle,
			ms.Width, ms.Height, ms.BitDepth, ms.FrameRate, ms.VideoRange, ms.VideoRangeType,
			ms.Channels, ms.ChannelLayout, ms.SampleRate,
			boolInt(ms.IsDefault), boolInt(ms.IsForced), boolInt(ms.HearingImpaired), boolInt(ms.IsExternal), ms.ExternalRelPath,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetThemeVideosForItem returns database-backed ThemeVideo children in stable
// display order. Sidecar-only videos are discovered by the Jellyfin handler and
// merged with this result there.
func (s *Store) GetThemeVideosForItem(itemID string) ([]*Item, error) {
	rows, err := s.reader().Query(selectItemCols+`
		FROM items i WHERE i.parent_id = ? AND i.kind = 'ThemeVideo'
		ORDER BY i.sort_name COLLATE NOCASE, i.id`, NormalizeID(itemID))
	if err != nil {
		return nil, err
	}
	out := make([]*Item, 0)
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		ids := make([]string, 0, len(out))
		for _, it := range out {
			ids = append(ids, it.ID)
		}
		streams := s.batchMediaStreams(ids)
		for _, it := range out {
			it.Streams = streams[it.ID]
		}
	}
	return out, nil
}

// ResolveEntityImageItem finds a representative item for a genre, person, or
// studio facet. The facet table and column are selected from a fixed allowlist;
// names are always bound parameters, never interpolated SQL.
func (s *Store) ResolveEntityImageItem(kind, name string) (*Item, error) {
	var table, column string
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "genre", "genres":
		table, column = "item_genres", "genre_lower"
	case "person", "persons", "people", "actor", "actors":
		table, column = "item_people", "name_lower"
	case "studio", "studios":
		table, column = "item_studios", "studio_lower"
	default:
		return nil, ErrNotFound
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, ErrNotFound
	}
	lowerName := strings.ToLower(name)
	where := "f." + column + " = ?"
	args := []any{lowerName}
	if table == "item_people" {
		where += " OR f.person_id = ?"
		args = append(args, NormalizeID(name))
	}
	query := selectItemCols + `
		FROM items i JOIN ` + table + ` f ON f.item_id = i.id
		WHERE ` + where + `
		ORDER BY CASE WHEN i.primary_image_tag <> '' OR i.backdrop_image_tag <> '' THEN 0 ELSE 1 END,
		         i.sort_name COLLATE NOCASE, i.id LIMIT 1`
	rows, err := s.reader().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, ErrNotFound
	}
	it, err := scanItem(rows)
	if err != nil {
		return nil, err
	}
	return it, nil
}
