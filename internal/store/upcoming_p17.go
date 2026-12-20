package store

import (
	"database/sql"
	"strings"
	"time"
)

// ListUpcomingEpisodesPagedP17 returns one SQL page of future episodes. The
// handler derives TotalRecordCount from the returned page length, matching the
// official endpoint's enabled and disabled count behavior. Negative limits use
// the default of 30; positive limits share the local 100-item safety bound.
func (s *Store) ListUpcomingEpisodesPagedP17(allowedLibs []string, maxRating, startIndex, limit int) ([]UpcomingEpisode, error) {
	if limit < 0 {
		limit = 30
	}
	limit = clientLimitP17(limit)
	if limit == 0 {
		return []UpcomingEpisode{}, nil
	}
	offset := clientOffsetP17(startIndex)
	today := time.Now().UTC().Format("2006-01-02")
	where := []string{"u.air_date >= ?"}
	args := []any{today}
	if len(allowedLibs) > 0 {
		ph := make([]string, len(allowedLibs))
		for i, libraryID := range allowedLibs {
			ph[i] = "?"
			args = append(args, NormalizeID(libraryID))
		}
		where = append(where, "i.library_id IN ("+strings.Join(ph, ",")+")")
	}
	if maxRating > 0 {
		where = append(where, "i.parental_level <= ?")
		args = append(args, maxRating)
	}
	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.reader().Query(`
		SELECT u.series_id, u.series_name, u.season_num, u.episode_num, u.name, u.overview, u.air_date,
			(SELECT e.id FROM items e WHERE e.series_id = u.series_id AND e.kind = 'Episode'
				AND e.season_num = u.season_num AND e.episode_num = u.episode_num ORDER BY e.id LIMIT 1) AS item_id
		FROM upcoming_episodes u
		JOIN items i ON i.id = u.series_id
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY u.air_date ASC, u.season_num ASC, u.episode_num ASC
		LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UpcomingEpisode, 0)
	for rows.Next() {
		var episode UpcomingEpisode
		var itemID sql.NullString
		if err := rows.Scan(&episode.SeriesID, &episode.SeriesName, &episode.SeasonNum, &episode.EpisodeNum, &episode.Name, &episode.Overview, &episode.AirDate, &itemID); err != nil {
			return nil, err
		}
		episode.ItemID = itemID.String
		out = append(out, episode)
	}
	return out, rows.Err()
}
