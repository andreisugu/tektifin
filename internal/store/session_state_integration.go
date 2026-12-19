package store

// cleanupOrphanedSessionStateP14a removes per-session state left by direct
// session deletes. Store.Open creates these tables before any public delete or
// prune path can call this helper.
func (s *Store) cleanupOrphanedSessionStateP14a() error {
	_, err := s.db.Exec(`
DELETE FROM session_capabilities_p14a
 WHERE NOT EXISTS (SELECT 1 FROM sessions s WHERE s.token = session_capabilities_p14a.session_token);
DELETE FROM session_viewing_p14a
 WHERE NOT EXISTS (SELECT 1 FROM sessions s WHERE s.token = session_viewing_p14a.session_token);
`)
	return err
}
