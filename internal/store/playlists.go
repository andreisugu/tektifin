package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ErrForbidden is returned when a caller tries to mutate another user's playlist.
var ErrForbidden = errors.New("forbidden")

// ErrShareNotFound is returned when a playlist has no explicit share for a user.
var ErrShareNotFound = errors.New("user permissions not found")

// Chapter represents an MKV embedded chapter marker (ticks in 100ns units).
type Chapter struct {
	StartTicks int64  `json:"start_ticks"`
	EndTicks   int64  `json:"end_ticks,omitempty"`
	Name       string `json:"name"`
}

// MediaSegment represents a Jellyfin 10.10 skip segment (Intro, Outro, Recap, Preview).
type MediaSegment struct {
	Type       string `json:"type"` // Intro | Outro | Recap | Preview
	StartTicks int64  `json:"start_ticks"`
	EndTicks   int64  `json:"end_ticks"`
	Source     string `json:"source,omitempty"` // mkv | aniskip
}

// Person represents a cast member, voice actor, or director attached to a Series/Movie.
type Person struct {
	Name string `json:"name"`
	Role string `json:"role,omitempty"`
	Type string `json:"type"` // Actor | Director
}

// MediaVersion represents an additional file version of a grouped multi-version Movie.
type MediaVersion struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	RelPath      string        `json:"rel_path"`
	SizeBytes    int64         `json:"size_bytes"`
	MtimeUnix    int64         `json:"mtime_unix"`
	Container    string        `json:"container"`
	RuntimeTicks int64         `json:"runtime_ticks"`
	Streams      []MediaStream `json:"streams"`
}

// SeriesPref remembers a user's last selected audio/subtitle languages for a series.
type SeriesPref struct {
	UserID       string
	SeriesID     string
	AudioLang    string
	SubtitleLang string
	SubtitleOff  bool
}

// PlaylistShare is one explicit user permission on a playlist.
type PlaylistShare struct {
	UserID  string `json:"user_id"`
	CanEdit bool   `json:"can_edit"`
}

// Playlist represents a user-created Jellyfin playlist.
type Playlist struct {
	ID         string          `json:"id"`
	UserID     string          `json:"user_id"`
	Name       string          `json:"name"`
	Overview   string          `json:"overview"`
	OpenAccess bool            `json:"open_access"`
	MediaType  string          `json:"media_type"`
	Shares     []PlaylistShare `json:"shares,omitempty"`
	ItemCount  int             `json:"item_count"`
	CreatedAt  int64           `json:"created_at"`
	UpdatedAt  int64           `json:"updated_at"`
}

// VisibleTo reports whether the playlist is visible to userID: public access,
// ownership, or an explicit share.
func (p *Playlist) VisibleTo(userID string) bool {
	if p == nil {
		return false
	}
	userID = NormalizeID(userID)
	if p.OpenAccess || p.UserID == userID {
		return true
	}
	for _, share := range p.Shares {
		if share.UserID == userID {
			return true
		}
	}
	return false
}

// EditableBy reports whether userID may update/reorder a playlist (owner or
// a share with CanEdit). Administrators do not bypass share ACLs, matching
// Jellyfin's playlist controller.
func (p *Playlist) EditableBy(userID string) bool {
	if p == nil {
		return false
	}
	userID = NormalizeID(userID)
	if p.UserID == userID {
		return true
	}
	for _, share := range p.Shares {
		if share.UserID == userID && share.CanEdit {
			return true
		}
	}
	return false
}

// ShareFor returns the explicit share for userID.
func (p *Playlist) ShareFor(userID string) (PlaylistShare, bool) {
	if p == nil {
		return PlaylistShare{}, false
	}
	userID = NormalizeID(userID)
	for _, share := range p.Shares {
		if share.UserID == userID {
			return share, true
		}
	}
	return PlaylistShare{}, false
}

// WatchHistoryEntry records a completed or significant watch event for /admin analytics.
type WatchHistoryEntry struct {
	ID             int64  `json:"id"`
	UserID         string `json:"user_id"`
	Username       string `json:"username"`
	ItemID         string `json:"item_id"`
	ItemName       string `json:"item_name"`
	SeriesName     string `json:"series_name"`
	WatchedSeconds int64  `json:"watched_seconds"`
	Completed      bool   `json:"completed"`
	WatchedAt      int64  `json:"watched_at"`
}

// UserWatchStats aggregates per-user watch time & completion counts.
type UserWatchStats struct {
	UserID            string `json:"user_id"`
	Username          string `json:"username"`
	CompletedCount    int    `json:"completed_count"`
	TotalWatchSeconds int64  `json:"total_watch_seconds"`
}

// --- Series Track Memory ---

func (s *Store) GetSeriesPref(userID, seriesID string) (*SeriesPref, error) {
	var sp SeriesPref
	var subOff int
	err := s.reader().QueryRow(
		`SELECT user_id, series_id, audio_lang, subtitle_lang, subtitle_off FROM series_prefs WHERE user_id = ? AND series_id = ?`,
		NormalizeID(userID), NormalizeID(seriesID),
	).Scan(&sp.UserID, &sp.SeriesID, &sp.AudioLang, &sp.SubtitleLang, &subOff)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sp.SubtitleOff = subOff != 0
	return &sp, nil
}

func (s *Store) SetSeriesPref(userID, seriesID, audioLang, subtitleLang string, subtitleOff bool) error {
	if seriesID == "" {
		return nil
	}
	_, err := s.db.Exec(`
		INSERT INTO series_prefs(user_id, series_id, audio_lang, subtitle_lang, subtitle_off, updated_at)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, series_id) DO UPDATE SET
			audio_lang = CASE WHEN excluded.audio_lang != '' THEN excluded.audio_lang ELSE series_prefs.audio_lang END,
			subtitle_lang = excluded.subtitle_lang,
			subtitle_off = excluded.subtitle_off,
			updated_at = excluded.updated_at`,
		NormalizeID(userID), NormalizeID(seriesID),
		strings.ToLower(strings.TrimSpace(audioLang)),
		strings.ToLower(strings.TrimSpace(subtitleLang)),
		boolInt(subtitleOff), nowUnix(),
	)
	return err
}

// --- Native Playlists ---

// PlaylistCreationOptions carries the full Jellyfin CreatePlaylistDto surface.
type PlaylistCreationOptions struct {
	UserID     string
	Name       string
	ItemIDs    []string
	MediaType  string
	OpenAccess bool
	Shares     []PlaylistShare
}

func normalizePlaylistShares(shares []PlaylistShare) []PlaylistShare {
	out := make([]PlaylistShare, 0, len(shares))
	index := make(map[string]int, len(shares))
	for _, share := range shares {
		id := NormalizeID(share.UserID)
		if id == "" {
			continue
		}
		share.UserID = id
		if pos, exists := index[id]; exists {
			out[pos] = share
			continue
		}
		index[id] = len(out)
		out = append(out, share)
	}
	return out
}

func (s *Store) insertPlaylistShares(playlistID string, shares []PlaylistShare) error {
	for _, share := range normalizePlaylistShares(shares) {
		if _, err := s.db.Exec(
			`INSERT OR REPLACE INTO playlist_shares(playlist_id, user_id, can_edit) VALUES(?, ?, ?)`,
			playlistID, share.UserID, boolInt(share.CanEdit),
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) loadPlaylistShares(playlistID string) ([]PlaylistShare, error) {
	rows, err := s.reader().Query(
		`SELECT user_id, can_edit FROM playlist_shares WHERE playlist_id = ? ORDER BY rowid ASC`,
		NormalizeID(playlistID),
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlaylistShare{}
	for rows.Next() {
		var share PlaylistShare
		var canEdit int
		if err := rows.Scan(&share.UserID, &canEdit); err != nil {
			return nil, err
		}
		share.CanEdit = canEdit != 0
		out = append(out, share)
	}
	return out, rows.Err()
}

// CreatePlaylist keeps the original owner-only helper signature used by admin
// export/import and store tests. Query-only Jellyfin creates are private.
func (s *Store) CreatePlaylist(userID, name string, itemIDs []string) (*Playlist, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("playlist name cannot be empty")
	}
	return s.CreatePlaylistWithOptions(PlaylistCreationOptions{
		UserID:    userID,
		Name:      name,
		ItemIDs:   itemIDs,
		MediaType: "Video",
	})
}

// CreatePlaylistWithOptions persists the full Jellyfin playlist fields,
// including sharing permissions and OpenAccess state.
func (s *Store) CreatePlaylistWithOptions(opts PlaylistCreationOptions) (*Playlist, error) {
	mediaType := strings.TrimSpace(opts.MediaType)
	if mediaType == "" {
		mediaType = "Video"
	}
	now := nowUnix()
	pl := &Playlist{
		ID:         NewRandomID(),
		UserID:     NormalizeID(opts.UserID),
		Name:       strings.TrimSpace(opts.Name),
		OpenAccess: opts.OpenAccess,
		MediaType:  mediaType,
		Shares:     normalizePlaylistShares(opts.Shares),
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if _, err := s.db.Exec(
		`INSERT INTO playlists(id, user_id, name, overview, open_access, media_type, created_at, updated_at)
		 VALUES(?, ?, ?, '', ?, ?, ?, ?)`,
		pl.ID, pl.UserID, pl.Name, boolInt(pl.OpenAccess), pl.MediaType, pl.CreatedAt, pl.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if err := s.insertPlaylistShares(pl.ID, pl.Shares); err != nil {
		return nil, err
	}
	if len(opts.ItemIDs) > 0 {
		_ = s.AddPlaylistItems(pl.ID, opts.ItemIDs)
	}
	return s.GetPlaylist(pl.ID)
}

func (s *Store) ListPlaylists(userID string) ([]Playlist, error) {
	rows, err := s.reader().Query(`
		SELECT p.id, p.user_id, p.name, p.overview, p.open_access, p.media_type, p.created_at, p.updated_at,
		       (SELECT COUNT(*) FROM playlist_items pi WHERE pi.playlist_id = p.id) AS cnt
		FROM playlists p
		WHERE p.user_id = ?
		ORDER BY p.updated_at DESC, p.name ASC`, NormalizeID(userID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Playlist
	for rows.Next() {
		var pl Playlist
		var openAccess int
		if err := rows.Scan(&pl.ID, &pl.UserID, &pl.Name, &pl.Overview, &openAccess, &pl.MediaType, &pl.CreatedAt, &pl.UpdatedAt, &pl.ItemCount); err != nil {
			return nil, err
		}
		pl.OpenAccess = openAccess != 0
		pl.Shares = []PlaylistShare{}
		out = append(out, pl)
	}
	return out, rows.Err()
}

func (s *Store) GetPlaylist(playlistID string) (*Playlist, error) {
	var pl Playlist
	var openAccess int
	err := s.reader().QueryRow(`
		SELECT p.id, p.user_id, p.name, p.overview, p.open_access, p.media_type, p.created_at, p.updated_at,
		       (SELECT COUNT(*) FROM playlist_items pi WHERE pi.playlist_id = p.id) AS cnt
		FROM playlists p WHERE p.id = ?`, NormalizeID(playlistID),
	).Scan(&pl.ID, &pl.UserID, &pl.Name, &pl.Overview, &openAccess, &pl.MediaType, &pl.CreatedAt, &pl.UpdatedAt, &pl.ItemCount)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	pl.OpenAccess = openAccess != 0
	shares, err := s.loadPlaylistShares(pl.ID)
	if err != nil {
		return nil, err
	}
	pl.Shares = shares
	return &pl, nil
}

// GetPlaylistItemIDs returns the ordered media item IDs in a playlist.
func (s *Store) GetPlaylistItemIDs(playlistID string) ([]string, error) {
	rows, err := s.reader().Query(`
		SELECT pi.item_id
		FROM playlist_items pi
		JOIN items i ON i.id = pi.item_id
		WHERE pi.playlist_id = ?
		ORDER BY pi.position ASC, pi.item_id ASC`, NormalizeID(playlistID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Store) AddPlaylistItems(playlistID string, itemIDs []string) error {
	playlistID = NormalizeID(playlistID)
	var maxPos int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(position), 0) FROM playlist_items WHERE playlist_id = ?`, playlistID).Scan(&maxPos)
	for _, id := range itemIDs {
		id = NormalizeID(id)
		if id == "" {
			continue
		}
		maxPos++
		_, _ = s.db.Exec(
			`INSERT OR IGNORE INTO playlist_items(playlist_id, item_id, position) VALUES(?, ?, ?)`,
			playlistID, id, maxPos,
		)
	}
	_, _ = s.db.Exec(`UPDATE playlists SET updated_at = ? WHERE id = ?`, nowUnix(), playlistID)
	return nil
}

func (s *Store) RemovePlaylistItems(playlistID string, itemIDs []string) error {
	playlistID = NormalizeID(playlistID)
	for _, id := range itemIDs {
		_, _ = s.db.Exec(`DELETE FROM playlist_items WHERE playlist_id = ? AND item_id = ?`, playlistID, NormalizeID(id))
	}
	_, _ = s.db.Exec(`UPDATE playlists SET updated_at = ? WHERE id = ?`, nowUnix(), playlistID)
	return nil
}

func (s *Store) DeletePlaylist(userID, playlistID string) error {
	res, err := s.db.Exec(`DELETE FROM playlists WHERE id = ? AND user_id = ?`, NormalizeID(playlistID), NormalizeID(userID))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdatePlaylist renames or re-describes a playlist. Only the owner (or an
// admin) may edit it, and an empty name leaves the current name in place.
func (s *Store) UpdatePlaylist(userID, playlistID, name, overview string, isAdmin bool) error {
	pl, err := s.GetPlaylist(playlistID)
	if err != nil {
		return err
	}
	if pl.UserID != NormalizeID(userID) && !isAdmin {
		return ErrForbidden
	}
	sets := []string{"updated_at = ?"}
	args := []any{nowUnix()}
	if name = strings.TrimSpace(name); name != "" {
		sets = append(sets, "name = ?")
		args = append(args, name)
	}
	sets = append(sets, "overview = ?")
	args = append(args, strings.TrimSpace(overview))
	args = append(args, pl.ID)
	_, err = s.db.Exec(`UPDATE playlists SET `+strings.Join(sets, ", ")+` WHERE id = ?`, args...)
	return err
}

// PlaylistUpdateOptions carries the full Jellyfin UpdatePlaylistDto surface;
// nil pointers leave fields unchanged.
type PlaylistUpdateOptions struct {
	Name       *string
	ItemIDs    *[]string
	Shares     *[]PlaylistShare
	OpenAccess *bool
}

// UpdatePlaylistForUser applies the official visibility/edit permission rules
// (owner or CanEdit share; no administrator bypass) and atomically persists
// the supplied nullable fields.
func (s *Store) UpdatePlaylistForUser(callerID, playlistID string, opts PlaylistUpdateOptions) error {
	pl, err := s.GetPlaylist(playlistID)
	if err != nil {
		return err
	}
	callerID = NormalizeID(callerID)
	if !pl.VisibleTo(callerID) {
		return ErrNotFound
	}
	if !pl.EditableBy(callerID) {
		return ErrForbidden
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if opts.ItemIDs != nil {
		if _, err := tx.Exec(`DELETE FROM playlist_items WHERE playlist_id = ?`, pl.ID); err != nil {
			return err
		}
		pos := 0
		for _, rawID := range *opts.ItemIDs {
			id := NormalizeID(rawID)
			if id == "" {
				continue
			}
			res, err := tx.Exec(
				`INSERT OR IGNORE INTO playlist_items(playlist_id, item_id, position)
				 SELECT ?, id, ? FROM items WHERE id = ?`,
				pl.ID, pos+1, id,
			)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				pos++
			}
		}
	}
	if opts.Shares != nil {
		if _, err := tx.Exec(`DELETE FROM playlist_shares WHERE playlist_id = ?`, pl.ID); err != nil {
			return err
		}
		for _, share := range normalizePlaylistShares(*opts.Shares) {
			if _, err := tx.Exec(
				`INSERT OR REPLACE INTO playlist_shares(playlist_id, user_id, can_edit) VALUES(?, ?, ?)`,
				pl.ID, share.UserID, boolInt(share.CanEdit),
			); err != nil {
				return err
			}
		}
	}
	if opts.Name != nil {
		if _, err := tx.Exec(`UPDATE playlists SET name = ? WHERE id = ?`, strings.TrimSpace(*opts.Name), pl.ID); err != nil {
			return err
		}
	}
	if opts.OpenAccess != nil {
		if _, err := tx.Exec(`UPDATE playlists SET open_access = ? WHERE id = ?`, boolInt(*opts.OpenAccess), pl.ID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE playlists SET updated_at = ? WHERE id = ?`, nowUnix(), pl.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// AddPlaylistShare adds or replaces one explicit share. Only the owner may
// manage shares; target user existence is not required (matching Jellyfin).
func (s *Store) AddPlaylistShare(callerID, playlistID, targetUserID string, canEdit bool) error {
	pl, err := s.GetPlaylist(playlistID)
	if err != nil {
		return err
	}
	callerID = NormalizeID(callerID)
	if !pl.VisibleTo(callerID) {
		return ErrNotFound
	}
	if pl.UserID != callerID {
		return ErrForbidden
	}
	targetUserID = NormalizeID(targetUserID)
	if targetUserID == "" {
		return fmt.Errorf("playlist share user id cannot be empty")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM playlist_shares WHERE playlist_id = ? AND user_id = ?`, pl.ID, targetUserID); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO playlist_shares(playlist_id, user_id, can_edit) VALUES(?, ?, ?)`, pl.ID, targetUserID, boolInt(canEdit)); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE playlists SET updated_at = ? WHERE id = ?`, nowUnix(), pl.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// RemovePlaylistShare removes one explicit share when the caller is the owner
// or has an edit share, matching the controller ACL.
func (s *Store) RemovePlaylistShare(callerID, playlistID, targetUserID string) error {
	pl, err := s.GetPlaylist(playlistID)
	if err != nil {
		return err
	}
	callerID = NormalizeID(callerID)
	if !pl.VisibleTo(callerID) {
		return ErrNotFound
	}
	if !pl.EditableBy(callerID) {
		return ErrForbidden
	}
	targetUserID = NormalizeID(targetUserID)
	if _, ok := pl.ShareFor(targetUserID); !ok {
		return ErrShareNotFound
	}
	if _, err := s.db.Exec(`DELETE FROM playlist_shares WHERE playlist_id = ? AND user_id = ?`, pl.ID, targetUserID); err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE playlists SET updated_at = ? WHERE id = ?`, nowUnix(), pl.ID)
	return err
}

// MovePlaylistItem reorders one entry to newIndex (clamped to the entry range),
// rewriting sequential 1..N positions in a single transaction.
func (s *Store) MovePlaylistItem(userID, playlistID, itemID string, newIndex int, isAdmin bool) error {
	pl, err := s.GetPlaylist(playlistID)
	if err != nil {
		return err
	}
	if pl.UserID != NormalizeID(userID) && !isAdmin {
		return ErrForbidden
	}
	rows, err := s.db.Query(`SELECT item_id FROM playlist_items WHERE playlist_id = ? ORDER BY position ASC, item_id ASC`, pl.ID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rowsErr := rows.Err()
	rows.Close() // MaxOpenConns(1): release before the rewrite transaction.
	if rowsErr != nil {
		return rowsErr
	}

	target := NormalizeID(itemID)
	from := -1
	for i, id := range ids {
		if id == target {
			from = i
			break
		}
	}
	if from < 0 {
		return ErrNotFound
	}
	if newIndex < 0 {
		newIndex = 0
	}
	if newIndex > len(ids)-1 {
		newIndex = len(ids) - 1
	}
	moved := ids[from]
	rest := make([]string, 0, len(ids)-1)
	rest = append(rest, ids[:from]...)
	rest = append(rest, ids[from+1:]...)
	reordered := make([]string, 0, len(ids))
	reordered = append(reordered, rest[:newIndex]...)
	reordered = append(reordered, moved)
	reordered = append(reordered, rest[newIndex:]...)

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`UPDATE playlist_items SET position = ? WHERE playlist_id = ? AND item_id = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, id := range reordered {
		if _, err := stmt.Exec(i+1, pl.ID, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE playlists SET updated_at = ? WHERE id = ?`, nowUnix(), pl.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) GetPlaylistItems(playlistID, userID string) ([]*Item, error) {
	rows, err := s.reader().Query(selectItemCols+`
		FROM playlist_items pi
		JOIN items i ON i.id = pi.item_id
		WHERE pi.playlist_id = ?
		ORDER BY pi.position ASC`, NormalizeID(playlistID))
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

// --- Watch History & Per-User Stats ---

func (s *Store) RecordWatchHistory(userID, itemID, itemName, seriesName string, watchedSeconds int64, completed bool) error {
	if watchedSeconds < 15 && !completed {
		return nil
	}
	_, err := s.db.Exec(
		`INSERT INTO watch_history(user_id, item_id, item_name, series_name, watched_seconds, completed, watched_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?)`,
		NormalizeID(userID), NormalizeID(itemID), itemName, seriesName, watchedSeconds, boolInt(completed), nowUnix(),
	)
	return err
}

func (s *Store) ListWatchHistory(limit int) ([]WatchHistoryEntry, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	rows, err := s.reader().Query(`
		SELECT h.id, h.user_id, COALESCE(u.username, 'unknown'), h.item_id, h.item_name, h.series_name, h.watched_seconds, h.completed, h.watched_at
		FROM watch_history h
		LEFT JOIN users u ON u.id = h.user_id
		ORDER BY h.watched_at DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WatchHistoryEntry
	for rows.Next() {
		var e WatchHistoryEntry
		var comp int
		if err := rows.Scan(&e.ID, &e.UserID, &e.Username, &e.ItemID, &e.ItemName, &e.SeriesName, &e.WatchedSeconds, &comp, &e.WatchedAt); err != nil {
			return nil, err
		}
		e.Completed = comp != 0
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) GetUserWatchStats() ([]UserWatchStats, error) {
	rows, err := s.reader().Query(`
		SELECT u.id, u.username,
		       COALESCE((SELECT COUNT(*) FROM user_data ud WHERE ud.user_id = u.id AND ud.played = 1), 0) AS comp_cnt,
		       COALESCE((SELECT SUM(h.watched_seconds) FROM watch_history h WHERE h.user_id = u.id), 0) AS total_sec
		FROM users u
		ORDER BY total_sec DESC, u.username COLLATE NOCASE ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UserWatchStats
	for rows.Next() {
		var st UserWatchStats
		if err := rows.Scan(&st.UserID, &st.Username, &st.CompletedCount, &st.TotalWatchSeconds); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}
