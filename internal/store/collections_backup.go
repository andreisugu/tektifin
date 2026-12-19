package store

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Collection represents a Jellyfin BoxSet (e.g. "Harry Potter Collection").
type Collection struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	SortName        string `json:"sort_name"`
	Overview        string `json:"overview"`
	PrimaryImageTag string `json:"primary_image_tag"`
	PrimaryBlurHash string `json:"primary_blurhash"`
	IsLocked        bool   `json:"is_locked"`
	ItemCount       int    `json:"item_count"`
	CreatedAt       int64  `json:"created_at"`
	UpdatedAt       int64  `json:"updated_at"`
}

// UpcomingEpisode holds a future scheduled episode from TVMaze metadata.
type UpcomingEpisode struct {
	SeriesID   string `json:"series_id"`
	SeriesName string `json:"series_name"`
	SeasonNum  int    `json:"season_num"`
	EpisodeNum int    `json:"episode_num"`
	Name       string `json:"name"`
	Overview   string `json:"overview"`
	AirDate    string `json:"air_date"` // YYYY-MM-DD
}

// WatchStateExport is a portable JSON dump of one user's watch progress, favorites, and playlists.
type WatchStateExport struct {
	Version    int                   `json:"version"`
	ExportedAt string                `json:"exported_at"`
	Username   string                `json:"username"`
	Items      []WatchStateItemEntry `json:"items"`
	Playlists  []WatchStatePlaylist  `json:"playlists"`
}

type WatchStateItemEntry struct {
	ItemID        string `json:"item_id"`
	RelPath       string `json:"rel_path,omitempty"`
	Kind          string `json:"kind"`
	Name          string `json:"name"`
	PositionTicks int64  `json:"position_ticks"`
	Played        bool   `json:"played"`
	PlayCount     int    `json:"play_count"`
	IsFavorite    bool   `json:"is_favorite"`
	LastPlayedAt  int64  `json:"last_played_at"`
}

type WatchStatePlaylist struct {
	Name    string   `json:"name"`
	ItemIDs []string `json:"item_ids"`
}

// --- Collections (BoxSet) ---

func (s *Store) CreateCollection(name, overview string, itemIDs []string) (*Collection, error) {
	return s.CreateCollectionWithOptions(name, overview, itemIDs, false)
}

// CreateCollectionWithOptions persists the official query-driven collection
// fields (isLocked). Duplicate names resolve to the same deterministic BoxSet
// ID, matching Jellyfin's folder-based collection identity.
func (s *Store) CreateCollectionWithOptions(name, overview string, itemIDs []string, isLocked bool) (*Collection, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("collection name cannot be empty")
	}
	now := nowUnix()
	c := &Collection{
		ID:        DeterministicID("collection:" + strings.ToLower(name)),
		Name:      name,
		SortName:  SortName(name),
		Overview:  strings.TrimSpace(overview),
		IsLocked:  isLocked,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if _, err := s.db.Exec(`
		INSERT INTO collections(id, name, sort_name, overview, is_locked, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, sort_name = excluded.sort_name, overview = excluded.overview,
			is_locked = excluded.is_locked, updated_at = excluded.updated_at`,
		c.ID, c.Name, c.SortName, c.Overview, boolInt(c.IsLocked), c.CreatedAt, c.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if len(itemIDs) > 0 {
		_ = s.AddCollectionItems(c.ID, itemIDs)
	}
	return s.GetCollection(c.ID)
}

func (s *Store) ListCollections() ([]Collection, error) {
	rows, err := s.reader().Query(`
		SELECT c.id, c.name, c.sort_name, c.overview, c.primary_image_tag, c.primary_blurhash, c.is_locked, c.created_at, c.updated_at,
		       (SELECT COUNT(*) FROM collection_items ci WHERE ci.collection_id = c.id) AS cnt
		FROM collections c ORDER BY c.sort_name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Collection
	for rows.Next() {
		var c Collection
		var locked int
		if err := rows.Scan(&c.ID, &c.Name, &c.SortName, &c.Overview, &c.PrimaryImageTag, &c.PrimaryBlurHash, &locked, &c.CreatedAt, &c.UpdatedAt, &c.ItemCount); err != nil {
			return nil, err
		}
		c.IsLocked = locked != 0
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) GetCollection(id string) (*Collection, error) {
	var c Collection
	var locked int
	err := s.reader().QueryRow(`
		SELECT c.id, c.name, c.sort_name, c.overview, c.primary_image_tag, c.primary_blurhash, c.is_locked, c.created_at, c.updated_at,
		       (SELECT COUNT(*) FROM collection_items ci WHERE ci.collection_id = c.id) AS cnt
		FROM collections c WHERE c.id = ?`, NormalizeID(id),
	).Scan(&c.ID, &c.Name, &c.SortName, &c.Overview, &c.PrimaryImageTag, &c.PrimaryBlurHash, &locked, &c.CreatedAt, &c.UpdatedAt, &c.ItemCount)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.IsLocked = locked != 0
	return &c, nil
}

func (s *Store) AddCollectionItems(collectionID string, itemIDs []string) error {
	collectionID = NormalizeID(collectionID)
	var maxPos int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(position), 0) FROM collection_items WHERE collection_id = ?`, collectionID).Scan(&maxPos)
	for _, id := range itemIDs {
		id = NormalizeID(id)
		if id == "" {
			continue
		}
		maxPos++
		_, _ = s.db.Exec(`INSERT OR IGNORE INTO collection_items(collection_id, item_id, position) VALUES(?, ?, ?)`, collectionID, id, maxPos)
	}
	_, _ = s.db.Exec(`UPDATE collections SET updated_at = ? WHERE id = ?`, nowUnix(), collectionID)
	return nil
}

func (s *Store) RemoveCollectionItems(collectionID string, itemIDs []string) error {
	collectionID = NormalizeID(collectionID)
	for _, id := range itemIDs {
		_, _ = s.db.Exec(`DELETE FROM collection_items WHERE collection_id = ? AND item_id = ?`, collectionID, NormalizeID(id))
	}
	_, _ = s.db.Exec(`UPDATE collections SET updated_at = ? WHERE id = ?`, nowUnix(), collectionID)
	return nil
}

func (s *Store) DeleteCollection(collectionID string) error {
	res, err := s.db.Exec(`DELETE FROM collections WHERE id = ?`, NormalizeID(collectionID))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetCollectionItems(collectionID, userID string) ([]*Item, error) {
	rows, err := s.reader().Query(selectItemCols+`
		FROM collection_items ci
		JOIN items i ON i.id = ci.item_id
		WHERE ci.collection_id = ?
		ORDER BY ci.position ASC, i.year ASC, i.sort_name ASC`, NormalizeID(collectionID))
	if err != nil {
		return nil, err
	}
	var items []*Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, it)
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return nil, rowsErr
	}
	s.hydrateItems(items, ItemFilter{UserID: userID, IncludeSeriesInfo: true})
	return items, nil
}

// --- Upcoming Episodes Calendar (/Shows/Upcoming) ---

func (s *Store) ReplaceUpcomingForSeries(seriesID, seriesName string, eps []UpcomingEpisode) error {
	seriesID = NormalizeID(seriesID)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM upcoming_episodes WHERE series_id = ?`, seriesID); err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO upcoming_episodes(series_id, series_name, season_num, episode_num, name, overview, air_date) VALUES(?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, e := range eps {
		if e.AirDate == "" {
			continue
		}
		_, _ = stmt.Exec(seriesID, seriesName, e.SeasonNum, e.EpisodeNum, e.Name, e.Overview, e.AirDate)
	}
	return tx.Commit()
}

// ListUpcomingEpisodes returns upcoming airings for the user's libraries.
// maxRating > 0 caps the list at the user's parental level.
func (s *Store) ListUpcomingEpisodes(allowedLibs []string, limit, maxRating int) ([]UpcomingEpisode, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	today := time.Now().UTC().Format("2006-01-02")
	var where []string
	var args []any
	where = append(where, "u.air_date >= ?")
	args = append(args, today)
	if len(allowedLibs) > 0 {
		ph := make([]string, len(allowedLibs))
		for i, l := range allowedLibs {
			ph[i] = "?"
			args = append(args, NormalizeID(l))
		}
		where = append(where, "i.library_id IN ("+strings.Join(ph, ",")+")")
	}
	if maxRating > 0 {
		where = append(where, "i.parental_level <= ?")
		args = append(args, maxRating)
	}
	args = append(args, limit)
	rows, err := s.reader().Query(`
		SELECT u.series_id, u.series_name, u.season_num, u.episode_num, u.name, u.overview, u.air_date
		FROM upcoming_episodes u
		JOIN items i ON i.id = u.series_id
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY u.air_date ASC, u.season_num ASC, u.episode_num ASC
		LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UpcomingEpisode
	for rows.Next() {
		var u UpcomingEpisode
		if err := rows.Scan(&u.SeriesID, &u.SeriesName, &u.SeasonNum, &u.EpisodeNum, &u.Name, &u.Overview, &u.AirDate); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// --- Watch State Export / Import ---

func (s *Store) ExportUserWatchState(userID string) (*WatchStateExport, error) {
	u, err := s.GetUserByID(userID)
	if err != nil {
		return nil, err
	}
	exp := &WatchStateExport{
		Version:    1,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		Username:   u.Username,
		Items:      []WatchStateItemEntry{},
		Playlists:  []WatchStatePlaylist{},
	}
	rows, err := s.reader().Query(`
		SELECT ud.item_id, i.rel_path, i.kind, i.name, ud.position_ticks, ud.played, ud.play_count, ud.is_favorite, ud.last_played_at
		FROM user_data ud
		JOIN items i ON i.id = ud.item_id
		WHERE ud.user_id = ? AND (ud.played = 1 OR ud.position_ticks > 0 OR ud.is_favorite = 1)`, u.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var e WatchStateItemEntry
		var pInt, fInt int
		if err := rows.Scan(&e.ItemID, &e.RelPath, &e.Kind, &e.Name, &e.PositionTicks, &pInt, &e.PlayCount, &fInt, &e.LastPlayedAt); err != nil {
			rows.Close()
			return nil, err
		}
		e.Played = pInt != 0
		e.IsFavorite = fInt != 0
		exp.Items = append(exp.Items, e)
	}
	rows.Close() // Release connection before ListPlaylists!
	pls, _ := s.ListPlaylists(u.ID)
	for _, pl := range pls {
		its, _ := s.GetPlaylistItems(pl.ID, "")
		ids := make([]string, 0, len(its))
		for _, it := range its {
			ids = append(ids, it.ID)
		}
		exp.Playlists = append(exp.Playlists, WatchStatePlaylist{Name: pl.Name, ItemIDs: ids})
	}
	return exp, nil
}

func (s *Store) ImportUserWatchState(userID string, exp *WatchStateExport) (int, error) {
	userID = NormalizeID(userID)
	restored := 0
	for _, e := range exp.Items {
		targetID := NormalizeID(e.ItemID)
		// Verify item exists by ID or fallback to stable rel_path
		var exists int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM items WHERE id = ?`, targetID).Scan(&exists)
		if exists == 0 && e.RelPath != "" {
			_ = s.db.QueryRow(`SELECT id FROM items WHERE rel_path = ? LIMIT 1`, e.RelPath).Scan(&targetID)
			if targetID != "" {
				exists = 1
			}
		}
		if exists == 0 {
			continue
		}
		_, err := s.db.Exec(`
			INSERT INTO user_data(user_id, item_id, position_ticks, played, play_count, is_favorite, last_played_at, hide_from_resume)
			VALUES(?, ?, ?, ?, ?, ?, ?, 0)
			ON CONFLICT(user_id, item_id) DO UPDATE SET
				position_ticks = excluded.position_ticks,
				played = excluded.played,
				play_count = MAX(user_data.play_count, excluded.play_count),
				is_favorite = excluded.is_favorite,
				last_played_at = MAX(user_data.last_played_at, excluded.last_played_at)`,
			userID, targetID, e.PositionTicks, boolInt(e.Played), e.PlayCount, boolInt(e.IsFavorite), e.LastPlayedAt,
		)
		if err == nil {
			restored++
		}
	}
	for _, pl := range exp.Playlists {
		if pl.Name != "" && len(pl.ItemIDs) > 0 {
			_, _ = s.CreatePlaylist(userID, pl.Name, pl.ItemIDs)
		}
	}
	return restored, nil
}

// SnapshotGzipBytes produces a hot, transactionally consistent gzip-compressed SQLite backup using VACUUM INTO.
func (s *Store) SnapshotGzipBytes() ([]byte, error) {
	tmpPath := filepath.Join(os.TempDir(), "tektifin-snap-"+NewRandomID()[:8]+".db")
	defer os.Remove(tmpPath)

	escaped := strings.ReplaceAll(tmpPath, "'", "''")
	if _, err := s.db.Exec(`VACUUM INTO '` + escaped + `'`); err != nil {
		return nil, fmt.Errorf("vacuum into: %w", err)
	}
	f, err := os.Open(tmpPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(gz, f); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
