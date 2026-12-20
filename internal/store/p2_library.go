package store

import (
	"database/sql"
	"sort"
	"strconv"
	"strings"
)

const (
	p2LibraryDefaultLimit = 100
	p2LibraryMaxLimit     = 500
	p2LibraryDeleteChunk  = 100
)

// P2LibraryQuery describes the common access and paging scope for the P2-2
// library read models. AllowedLibraryIDs uses the same convention as
// ItemFilter: an empty list means all libraries, while EffectiveLibraryIDs'
// deny-all sentinel restricts the query to no rows.
type P2LibraryQuery struct {
	UserID            string
	AllowedLibraryIDs []string
	MaxParentalRating int
	DenyAll           bool
	ParentID          string
	Recursive         bool
	IncludeKinds      []string
	ExcludeKinds      []string
	SortBy            string
	SortOrder         string
	StartIndex        int
	Limit             int
	SkipTotalCount    bool
	IncludeStreams    bool
}

// P2LibraryScope is an alias retained for callers that think of the query as
// an access scope rather than a complete page request.
type P2LibraryScope = P2LibraryQuery

func p2LibraryIDs(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		id := NormalizeID(value)
		if id == "" || id == DenyAllLibrariesID {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// p2LibraryScopeSQL returns a SQL predicate and its arguments. It deliberately
// fails closed when a non-empty allowlist contains no usable library IDs.
func p2LibraryScopeSQL(q P2LibraryQuery, alias string) (string, []any) {
	if q.DenyAll {
		return "0", nil
	}
	clauses := []string{"1=1"}
	args := make([]any, 0)
	if len(q.AllowedLibraryIDs) > 0 {
		ids := p2LibraryIDs(q.AllowedLibraryIDs)
		if len(ids) == 0 {
			clauses = append(clauses, "0")
		} else {
			clauses = append(clauses, alias+".library_id IN ("+sqlPlaceholders(len(ids))+")")
			for _, id := range ids {
				args = append(args, id)
			}
		}
	}
	if q.MaxParentalRating > 0 {
		clauses = append(clauses, alias+".parental_level <= ?")
		args = append(args, q.MaxParentalRating)
	}
	return strings.Join(clauses, " AND "), args
}

func p2LibraryParentSQL(q P2LibraryQuery, alias string) (string, []any) {
	if strings.TrimSpace(q.ParentID) == "" {
		return "", nil
	}
	parentID := NormalizeID(q.ParentID)
	if parentID == "" {
		return "0", nil
	}
	if q.Recursive {
		return "(" + alias + ".library_id = ? OR " + alias + ".parent_id = ? OR " +
			alias + ".series_id = ? OR " + alias + ".season_id = ?)", []any{parentID, parentID, parentID, parentID}
	}
	// A library ID selects its direct children; an item ID selects its direct
	// children without widening the query to the whole library.
	return "(" + alias + ".library_id = ? OR " + alias + ".parent_id = ?)", []any{parentID, parentID}
}

func p2LibraryKinds(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		switch strings.ToLower(value) {
		case "movie":
			value = "Movie"
		case "series":
			value = "Series"
		case "season":
			value = "Season"
		case "episode":
			value = "Episode"
		case "trailer":
			value = "Trailer"
		case "extra":
			value = "Extra"
		case "boxset":
			value = "BoxSet"
		case "playlist":
			value = "Playlist"
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, value)
	}
	return out
}

func p2LibraryKindSQL(q P2LibraryQuery, alias string) (string, []any) {
	var clauses []string
	var args []any
	if kinds := p2LibraryKinds(q.IncludeKinds); len(kinds) > 0 {
		clauses = append(clauses, alias+".kind IN ("+sqlPlaceholders(len(kinds))+")")
		for _, kind := range kinds {
			args = append(args, kind)
		}
	}
	if kinds := p2LibraryKinds(q.ExcludeKinds); len(kinds) > 0 {
		clauses = append(clauses, alias+".kind NOT IN ("+sqlPlaceholders(len(kinds))+")")
		for _, kind := range kinds {
			args = append(args, kind)
		}
	}
	return strings.Join(clauses, " AND "), args
}

func p2LibraryPage(q P2LibraryQuery) (int, int) {
	limit := q.Limit
	if limit <= 0 {
		limit = p2LibraryDefaultLimit
	} else if limit > p2LibraryMaxLimit {
		limit = p2LibraryMaxLimit
	}
	start := q.StartIndex
	if start < 0 {
		start = 0
	}
	return start, limit
}

func p2LibraryOrder(q P2LibraryQuery) string {
	direction := "ASC"
	if strings.EqualFold(q.SortOrder, "Descending") || strings.EqualFold(q.SortOrder, "DESC") {
		direction = "DESC"
	}
	sortBy := strings.ToLower(strings.TrimSpace(strings.Split(q.SortBy, ",")[0]))
	switch sortBy {
	case "datecreated":
		return "i.created_at " + direction + ", i.sort_name ASC, i.id ASC"
	case "datelastcontentadded":
		return "i.updated_at " + direction + ", i.sort_name ASC, i.id ASC"
	case "officialrating":
		return "i.official_rating " + direction + ", i.sort_name ASC, i.id ASC"
	case "criticrating", "communityrating":
		return "i.rating " + direction + ", i.sort_name ASC, i.id ASC"
	case "premieredate", "productionyear":
		return "i.year " + direction + ", i.premiere_date " + direction + ", i.sort_name ASC, i.id ASC"
	case "runtime":
		return "i.runtime_ticks " + direction + ", i.sort_name ASC, i.id ASC"
	case "random":
		return "RANDOM()"
	default:
		return "i.sort_name " + direction + ", i.id ASC"
	}
}

func p2LibraryTrailerCondition(alias string) string {
	return "(" + alias + ".kind = 'Trailer' OR EXISTS (SELECT 1 FROM items p2trailer WHERE " +
		"(p2trailer.parent_id = " + alias + ".id OR p2trailer.series_id = " + alias + ".id) AND p2trailer.kind = 'Trailer'))"
}

func (s *Store) p2LibraryScanItems(rows *sql.Rows) ([]*Item, error) {
	defer rows.Close()
	items := make([]*Item, 0)
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) p2LibraryHydrate(items []*Item, q P2LibraryQuery) {
	if len(items) == 0 {
		return
	}
	s.hydrateItems(items, ItemFilter{
		UserID:            q.UserID,
		IncludeStreams:    q.IncludeStreams,
		IncludeSeriesInfo: true,
	})
}

// ListYears returns distinct production years visible to q, newest first by
// default, together with the unpaginated total.
func (s *Store) ListYears(q P2LibraryQuery) ([]int, int, error) {
	scope, scopeArgs := p2LibraryScopeSQL(q, "i")
	clauses := []string{scope, "i.year > 0"}
	args := append([]any{}, scopeArgs...)
	if parent, parentArgs := p2LibraryParentSQL(q, "i"); parent != "" {
		clauses = append(clauses, parent)
		args = append(args, parentArgs...)
	}
	if kinds, kindArgs := p2LibraryKindSQL(q, "i"); kinds != "" {
		clauses = append(clauses, kinds)
		args = append(args, kindArgs...)
	}
	where := " WHERE " + strings.Join(clauses, " AND ")

	var total int
	if err := s.reader().QueryRow(`SELECT COUNT(DISTINCT i.year) FROM items i`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	direction := "DESC"
	if strings.EqualFold(q.SortOrder, "Ascending") || strings.EqualFold(q.SortOrder, "ASC") {
		direction = "ASC"
	}
	start, limit := p2LibraryPage(q)
	queryArgs := append([]any{}, args...)
	queryArgs = append(queryArgs, limit, start)
	rows, err := s.reader().Query(`SELECT i.year FROM items i`+where+
		` GROUP BY i.year ORDER BY i.year `+direction+` LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	years := make([]int, 0)
	for rows.Next() {
		var year int
		if err := rows.Scan(&year); err != nil {
			return nil, 0, err
		}
		years = append(years, year)
	}
	return years, total, rows.Err()
}

// GetYearItem returns a synthetic Year item only when at least one item in the
// requested year is visible to q. The synthetic ID is stable across requests.
func (s *Store) GetYearItem(year int, q P2LibraryQuery) (*Item, error) {
	if year <= 0 {
		return nil, ErrNotFound
	}
	scope, scopeArgs := p2LibraryScopeSQL(q, "i")
	clauses := []string{scope, "i.year = ?"}
	args := append([]any{}, scopeArgs...)
	args = append(args, year)
	if parent, parentArgs := p2LibraryParentSQL(q, "i"); parent != "" {
		clauses = append(clauses, parent)
		args = append(args, parentArgs...)
	}
	var one int
	err := s.reader().QueryRow(`SELECT 1 FROM items i WHERE `+strings.Join(clauses, " AND ")+` LIMIT 1`, args...).Scan(&one)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	name := strconv.Itoa(year)
	return &Item{
		ID:       DeterministicID("year:" + name),
		Kind:     "Year",
		Name:     name,
		SortName: name,
		Year:     year,
	}, nil
}

// ListTrailerItems returns trailer rows and parent items that have trailer
// children, with library, parental, parent-folder and paging scope applied in
// SQLite before rows are hydrated.
func (s *Store) ListTrailerItems(q P2LibraryQuery) ([]*Item, int, error) {
	scope, scopeArgs := p2LibraryScopeSQL(q, "i")
	clauses := []string{scope, p2LibraryTrailerCondition("i")}
	args := append([]any{}, scopeArgs...)
	if parent, parentArgs := p2LibraryParentSQL(q, "i"); parent != "" {
		clauses = append(clauses, parent)
		args = append(args, parentArgs...)
	}
	if kinds, kindArgs := p2LibraryKindSQL(q, "i"); kinds != "" {
		clauses = append(clauses, kinds)
		args = append(args, kindArgs...)
	}
	where := " WHERE " + strings.Join(clauses, " AND ")

	total := 0
	if !q.SkipTotalCount {
		if err := s.reader().QueryRow(`SELECT COUNT(*) FROM items i`+where, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	start, limit := p2LibraryPage(q)
	queryArgs := append([]any{}, args...)
	queryArgs = append(queryArgs, limit, start)
	rows, err := s.reader().Query(selectItemCols+` FROM items i`+where+
		` ORDER BY `+p2LibraryOrder(q)+` LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	items, err := s.p2LibraryScanItems(rows)
	if err != nil {
		return nil, 0, err
	}
	if q.SkipTotalCount {
		total = len(items)
	}
	s.p2LibraryHydrate(items, q)
	return items, total, nil
}

func (s *Store) p2LibraryBaseVisible(base *Item, q P2LibraryQuery) (bool, error) {
	if base == nil || NormalizeID(base.ID) == "" {
		return false, ErrNotFound
	}
	scope, args := p2LibraryScopeSQL(q, "i")
	args = append([]any{NormalizeID(base.ID)}, args...)
	var one int
	err := s.reader().QueryRow(`SELECT 1 FROM items i WHERE i.id = ? AND `+scope+` LIMIT 1`, args...).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// SimilarTrailers ranks accessible movies and trailers using the same genre,
// studio, library and decade signals as SimilarItems. The base item itself must
// be visible to q; restricted bases cannot be used as a scoring reference.
func (s *Store) SimilarTrailers(base *Item, q P2LibraryQuery) ([]*Item, error) {
	visible, err := s.p2LibraryBaseVisible(base, q)
	if err != nil {
		return nil, err
	}
	if !visible {
		return nil, ErrNotFound
	}
	limit := q.Limit
	if limit <= 0 || limit > 30 {
		limit = 12
	}

	score := `(CASE WHEN c.library_id = ? THEN 2 ELSE 0 END)`
	scoreArgs := []any{base.LibraryID}
	score += ` + (CASE WHEN ? > 0 AND c.year > 0 AND ABS(c.year - ?) <= 5 THEN 1 ELSE 0 END)`
	scoreArgs = append(scoreArgs, base.Year, base.Year)
	joins := make([]string, 0, 2)
	if keys := facetKeys(base.Genres); len(keys) > 0 {
		score += ` + 3 * COALESCE(g.n, 0)`
		joins = append(joins, `LEFT JOIN (
			SELECT gg.item_id, COUNT(*) AS n FROM item_genres gg
			WHERE gg.genre_lower IN (`+sqlPlaceholders(len(keys))+`) GROUP BY gg.item_id) g ON g.item_id = c.id`)
		for _, key := range keys {
			scoreArgs = append(scoreArgs, key)
		}
	}
	if keys := facetKeys(base.Studios); len(keys) > 0 {
		score += ` + 4 * COALESCE(st.n, 0)`
		joins = append(joins, `LEFT JOIN (
			SELECT ss.item_id, COUNT(*) AS n FROM item_studios ss
			WHERE ss.studio_lower IN (`+sqlPlaceholders(len(keys))+`) GROUP BY ss.item_id) st ON st.item_id = c.id`)
		for _, key := range keys {
			scoreArgs = append(scoreArgs, key)
		}
	}

	scope, scopeArgs := p2LibraryScopeSQL(q, "c")
	where := `c.kind IN ('Trailer','Movie') AND c.id != ? AND ` + scope
	whereArgs := []any{NormalizeID(base.ID)}
	whereArgs = append(whereArgs, scopeArgs...)
	inner := `SELECT c.id AS cand_id, ` + score + ` AS score FROM items c ` +
		strings.Join(joins, " ") + ` WHERE ` + where
	queryArgs := append([]any{}, scoreArgs...)
	queryArgs = append(queryArgs, whereArgs...)
	queryArgs = append(queryArgs, similarMinScore, limit)
	rows, err := s.reader().Query(selectItemCols+`
		FROM (`+inner+`) s JOIN items i ON i.id = s.cand_id
		WHERE s.score >= ? ORDER BY s.score DESC, i.rating DESC, i.sort_name ASC LIMIT ?`, queryArgs...)
	if err != nil {
		return nil, err
	}
	items, err := s.p2LibraryScanItems(rows)
	if err != nil {
		return nil, err
	}
	s.p2LibraryHydrate(items, q)
	return items, nil
}

func p2LibraryDeleteIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := NormalizeID(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// DeleteItemsByIDs removes item rows and all dependent records in one
// transaction. The existing DeleteItems method remains the scanner's simple
// deletion API; this wrapper additionally expands descendants so deleting a
// series or season cannot leave orphaned children or watch history.
func (s *Store) DeleteItemsByIDs(ids []string) error {
	_, err := s.DeleteItemsByIDsWithRemoved(ids)
	return err
}

// DeleteItemsByIDsWithRemoved is DeleteItemsByIDs with the complete sorted set
// of removed IDs, including descendants, for LibraryChanged broadcasts.
func (s *Store) DeleteItemsByIDsWithRemoved(ids []string) ([]string, error) {
	normalized := p2LibraryDeleteIDs(ids)
	if len(normalized) == 0 {
		return []string{}, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	placeholders := sqlPlaceholders(len(normalized))
	args := make([]any, len(normalized))
	for i, id := range normalized {
		args[i] = id
	}
	rows, err := tx.Query(`WITH RECURSIVE target(id) AS (
		SELECT id FROM items WHERE id IN (`+placeholders+`)
		UNION
		SELECT i.id FROM items i JOIN target t
		ON i.parent_id = t.id OR i.series_id = t.id OR i.season_id = t.id
	) SELECT id FROM target`, args...)
	if err != nil {
		return nil, err
	}
	removed := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		removed = append(removed, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(removed) == 0 {
		return []string{}, nil
	}
	sort.Strings(removed)

	for start := 0; start < len(removed); start += p2LibraryDeleteChunk {
		end := start + p2LibraryDeleteChunk
		if end > len(removed) {
			end = len(removed)
		}
		chunk := removed[start:end]
		chunkPlaceholders := sqlPlaceholders(len(chunk))
		chunkArgs := make([]any, len(chunk))
		for i, id := range chunk {
			chunkArgs[i] = id
		}
		for _, table := range []string{
			"media_streams", "user_data", "playlist_items",
			"collection_items", "item_genres", "item_studios", "item_tags",
			"item_people", "watch_history",
		} {
			if _, err := tx.Exec(`DELETE FROM `+table+` WHERE item_id IN (`+chunkPlaceholders+`)`, chunkArgs...); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(`DELETE FROM series_prefs WHERE series_id IN (`+chunkPlaceholders+`)`, chunkArgs...); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM upcoming_episodes WHERE series_id IN (`+chunkPlaceholders+`)`, chunkArgs...); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`DELETE FROM items WHERE id IN (`+chunkPlaceholders+`)`, chunkArgs...); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return removed, nil
}
