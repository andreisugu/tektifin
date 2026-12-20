package store

import "strings"

func nextUpP17ApplyScopeP17(where string, args []any, allowedLibs []string, parentID string, maxRating int) (string, []any) {
	if len(allowedLibs) > 0 {
		placeholders := make([]string, len(allowedLibs))
		for i, libraryID := range allowedLibs {
			placeholders[i] = "?"
			args = append(args, NormalizeID(libraryID))
		}
		where += " AND i.library_id IN (" + strings.Join(placeholders, ",") + ")"
	}
	if parentID != "" {
		where += " AND i.library_id = ?"
		args = append(args, parentID)
	}
	if maxRating > 0 {
		where += " AND i.parental_level <= ?"
		args = append(args, maxRating)
	}
	return where, args
}

// NextUpItemsPagedP17 selects one next episode per eligible series with a
// set-based CTE, then applies real SQL paging. The independent total counts
// eligible next episodes rather than watched series or the returned page.
// Official behavior for a watched series with no remaining episode is not
// captured. Disabling the count returns zero, matching the official endpoint.
func (s *Store) NextUpItemsPagedP17(userID, parentID, seriesID string, allowedLibs []string, maxRating, startIndex, limit int, enableResumable, includeTotal bool) ([]*Item, int, error) {
	userID = NormalizeID(userID)
	parentID = NormalizeID(parentID)
	seriesID = NormalizeID(seriesID)
	offset := clientOffsetP17(startIndex)

	args := make([]any, 0, 8+len(allowedLibs))
	var seriesScope string
	if seriesID != "" {
		seriesScope = `series_scope AS (SELECT ? AS series_id, 0 AS last_played)`
		args = append(args, seriesID)
	} else {
		where := `ud.user_id = ? AND i.kind = 'Episode' AND i.series_id != '' AND (ud.played = 1 OR ud.position_ticks > 0)`
		scopeArgs := []any{userID}
		where, scopeArgs = nextUpP17ApplyScopeP17(where, scopeArgs, allowedLibs, parentID, maxRating)
		seriesScope = `series_scope AS (
			SELECT i.series_id, MAX(ud.last_played_at) AS last_played
			FROM user_data ud JOIN items i ON i.id = ud.item_id
			WHERE ` + where + ` GROUP BY i.series_id)`
		args = append(args, scopeArgs...)
	}

	candidateWhere := `i.kind = 'Episode' AND i.season_num > 0 AND COALESCE(ud.played, 0) = 0`
	if seriesID == "" {
		// The legacy unpinned feed requires a played episode. A pinned series
		// deliberately starts at its first unplayed episode when none is played.
		candidateWhere += ` AND lp.series_id IS NOT NULL`
	}
	candidateWhere += ` AND (
		lp.series_id IS NULL OR i.season_num > lp.season_num OR
		(i.season_num = lp.season_num AND i.episode_num > lp.episode_num))`
	if !enableResumable {
		candidateWhere += ` AND COALESCE(ud.position_ticks, 0) = 0`
	}
	candidateArgs := make([]any, 0, 2+len(allowedLibs))
	candidateWhere, candidateArgs = nextUpP17ApplyScopeP17(candidateWhere, candidateArgs, allowedLibs, parentID, maxRating)

	// Argument order follows the CTE text: series scope, latest-played user,
	// candidate user_data user, then candidate ACL predicates.
	queryArgs := append(args, userID, userID)
	queryArgs = append(queryArgs, candidateArgs...)
	cte := `WITH ` + seriesScope + `,
	latest_played AS (
		SELECT series_id, season_num, episode_num FROM (
			SELECT i.series_id, i.season_num, i.episode_num,
				ROW_NUMBER() OVER (
					PARTITION BY i.series_id
					ORDER BY i.season_num DESC, i.episode_num DESC, i.id DESC
				) AS play_rank
			FROM series_scope ss
			JOIN items i ON i.series_id = ss.series_id
			JOIN user_data ud ON ud.item_id = i.id AND ud.user_id = ?
			WHERE i.kind = 'Episode' AND ud.played = 1 AND i.season_num > 0
		) ranked_played
		WHERE play_rank = 1
	),
	candidates AS (
		SELECT i.*, ss.last_played,
			ROW_NUMBER() OVER (
				PARTITION BY i.series_id
				ORDER BY i.season_num ASC, i.episode_num ASC, i.id ASC
			) AS candidate_rank
		FROM series_scope ss
		JOIN items i ON i.series_id = ss.series_id
		LEFT JOIN latest_played lp ON lp.series_id = ss.series_id
		LEFT JOIN user_data ud ON ud.item_id = i.id AND ud.user_id = ?
		WHERE ` + candidateWhere + `)`

	total := 0
	if includeTotal {
		if err := s.reader().QueryRow(cte+` SELECT COUNT(*) FROM candidates i WHERE i.candidate_rank = 1`, queryArgs...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}
	if limit <= 0 {
		return []*Item{}, total, nil
	}

	pageArgs := append(append([]any{}, queryArgs...), limit, offset)
	rows, err := s.reader().Query(cte+selectItemCols+` FROM candidates i
		JOIN items series ON series.id = i.series_id
		WHERE i.candidate_rank = 1
		ORDER BY i.last_played DESC, series.sort_name ASC, series.id ASC
		LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return nil, 0, err
	}
	items := make([]*Item, 0)
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		items = append(items, item)
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return nil, 0, rowsErr
	}
	s.hydrateItems(items, ItemFilter{UserID: userID, IncludeSeriesInfo: true})
	return items, total, nil
}
