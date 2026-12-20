package store

import "strings"

// MaxClientPageP17 is the local client-page safety bound. Official behavior
// above 100 is unproven; handlers and store APIs both enforce this cap so a
// client cannot turn one request into an unbounded result set.
const MaxClientPageP17 = 100

func clientOffsetP17(startIndex int) int {
	if startIndex < 0 {
		return 0
	}
	return startIndex
}

func clientLimitP17(limit int) int {
	if limit > MaxClientPageP17 {
		return MaxClientPageP17
	}
	return limit
}

// ResumeItemsPagedP17 returns one SQL page of resumable Movies/Episodes. When
// includeTotal is true, TotalRecordCount is an independent COUNT and survives
// empty/deep pages and non-positive limits. Otherwise the count query is
// skipped and the returned total is the page length.
func (s *Store) ResumeItemsPagedP17(userID, parentID string, allowedLibs []string, maxRating, startIndex, limit int, includeTotal bool) ([]*Item, int, error) {
	userID = NormalizeID(userID)
	limit = clientLimitP17(limit)
	if limit < 0 {
		limit = 0
	}
	offset := clientOffsetP17(startIndex)
	where := `ud.user_id = ? AND ud.position_ticks > 0 AND ud.played = 0 AND ud.hide_from_resume = 0 AND i.kind IN ('Episode', 'Movie')`
	args := []any{userID}
	if len(allowedLibs) > 0 {
		ph := make([]string, len(allowedLibs))
		for i, libraryID := range allowedLibs {
			ph[i] = "?"
			args = append(args, NormalizeID(libraryID))
		}
		where += " AND i.library_id IN (" + strings.Join(ph, ",") + ")"
	}
	if parentID != "" {
		where += " AND i.library_id = ?"
		args = append(args, NormalizeID(parentID))
	}
	if maxRating > 0 {
		where += " AND i.parental_level <= ?"
		args = append(args, maxRating)
	}

	total := 0
	if includeTotal {
		if err := s.reader().QueryRow(`SELECT COUNT(*) FROM user_data ud JOIN items i ON i.id = ud.item_id WHERE `+where, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	if limit == 0 {
		return []*Item{}, total, nil
	}
	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.reader().Query(selectItemCols+` FROM user_data ud JOIN items i ON i.id = ud.item_id WHERE `+where+` ORDER BY ud.last_played_at DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	items := make([]*Item, 0)
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		items = append(items, it)
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return nil, 0, rowsErr
	}
	s.hydrateItems(items, ItemFilter{UserID: userID, IncludeSeriesInfo: true})
	if !includeTotal {
		total = len(items)
	}
	return items, total, nil
}
