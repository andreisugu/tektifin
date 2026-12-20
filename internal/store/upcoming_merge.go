package store

import "database/sql"

// MergeUpcomingForSeries replaces the local-derived rows for one series in a
// single transaction. A nil remote slice preserves the stored remote schedule;
// a non-nil slice replaces it. Remote rows win season/episode collisions so a
// local refresh cannot erase remote metadata.
func (s *Store) MergeUpcomingForSeries(seriesID, seriesName string, remote, local []UpcomingEpisode) error {
	return s.updateUpcomingForSeries(seriesID, seriesName, remote, local, remote != nil, true)
}

func (s *Store) updateUpcomingForSeries(seriesID, seriesName string, remote, local []UpcomingEpisode, replaceRemote, replaceLocal bool) error {
	seriesID = NormalizeID(seriesID)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if replaceRemote {
		if _, err := tx.Exec(`DELETE FROM upcoming_episodes WHERE series_id = ? AND source = 'remote'`, seriesID); err != nil {
			return err
		}
	}
	if replaceLocal {
		if _, err := tx.Exec(`DELETE FROM upcoming_episodes WHERE series_id = ? AND source = 'local'`, seriesID); err != nil {
			return err
		}
	}
	if replaceRemote {
		if err := execUpcomingRows(tx, `
			INSERT OR REPLACE INTO upcoming_episodes(series_id, series_name, season_num, episode_num, name, overview, air_date, source)
			VALUES(?,?,?,?,?,?,?,'remote')`, seriesID, seriesName, remote); err != nil {
			return err
		}
	}
	if replaceLocal {
		if err := execUpcomingRows(tx, `
			INSERT INTO upcoming_episodes(series_id, series_name, season_num, episode_num, name, overview, air_date, source)
			VALUES(?,?,?,?,?,?,?,'local')
			ON CONFLICT(series_id, season_num, episode_num) DO NOTHING`, seriesID, seriesName, local); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func execUpcomingRows(tx *sql.Tx, query, seriesID, seriesName string, eps []UpcomingEpisode) error {
	stmt, err := tx.Prepare(query)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, episode := range eps {
		if episode.AirDate == "" {
			continue
		}
		if _, err := stmt.Exec(seriesID, seriesName, episode.SeasonNum, episode.EpisodeNum, episode.Name, episode.Overview, episode.AirDate); err != nil {
			return err
		}
	}
	return nil
}
