package store

import (
	"crypto/rand"
	"crypto/sha1"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

// Namespace UUID for deterministic Jellyfin item IDs (UUIDv5).
//
// These 16 bytes must never change, even across project renames: item and library
// IDs are derived from them, so any edit would hand out new IDs to existing media
// and break clients' watch state, playlists and resume positions.
var tektifinNamespace = [16]byte{
	0x6b, 0xa7, 0xb8, 0x10, 0x9d, 0xad, 0x11, 0xd1,
	0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8,
}

// Store wraps a pure-Go SQLite database tuned for minimal RAM on low-RAM Linux hosts.
//
// db is the single-connection writer pool; rdb is a read-only pool so background
// scanner writes never block concurrent Jellyfin API reads. The two pointers are
// identical for :memory: databases, which no second pool can reopen.
type Store struct {
	db  *sql.DB
	rdb *sql.DB

	// Session activity bookkeeping. Two inline UPDATE commits on every 60s
	// /Sessions touch cost a ~75 ms tail spike, so stamps are handed to one
	// background writer instead.
	touchCh        chan sessionTouch
	touchWG        sync.WaitGroup
	touchMu        sync.RWMutex
	touchCloseOnce sync.Once

	// lastSessionPrune is the Unix time of the last opportunistic prune, so a
	// normal login pays one atomic load and no query.
	lastSessionPrune atomic.Int64
}

// sessionTouch is one deferred activity stamp: the session's last_seen_at and
// its owner's last_activity_at, both set to At.
type sessionTouch struct {
	Token  string
	UserID string
	At     int64
}

// touchQueueSize bounds queued stamps. A full queue drops stamps instead of
// slowing an HTTP request or growing memory.
const touchQueueSize = 64

// reader returns the pool used for read-only queries. Stores assembled by hand
// (tests that inject an instrumented driver) leave rdb nil and fall back to db.
func (s *Store) reader() *sql.DB {
	if s.rdb != nil {
		return s.rdb
	}
	return s.db
}

// readDSN builds the connection URI for the read-only pool. modernc.org/sqlite
// ignores URI parameters such as mode=ro unless the DSN is a file: URI, so the
// path is escaped and prefixed here.
//
// temp_store(MEMORY) keeps short ORDER BY / DISTINCT B-trees (40-row pages behind
// /Items?IncludeItemTypes=Series,Movie and /Suggestions) in RAM: on block-storage
// VMs the disk temp-file path costs ~80 ms per list request for a few KiB.
func readDSN(dbPath string) string {
	return "file:" + escapeURIPath(dbPath) +
		"?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(ON)&_pragma=cache_size(-1000)&_pragma=temp_store(MEMORY)"
}

// escapeURIPath percent-encodes the characters that SQLite's URI parser would
// otherwise treat as URI structure rather than as part of the filename.
func escapeURIPath(path string) string {
	return strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(path)
}

// Open initializes the SQLite database with WAL mode and low memory pragmas.
func Open(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0750); err != nil {
			return nil, fmt.Errorf("mkdir db dir: %w", err)
		}
	}

	dsn := dbPath
	if dbPath != ":memory:" {
		dsn = dbPath + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)&_pragma=cache_size(-2000)&_pragma=temp_store(MEMORY)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Single connection eliminates SQLITE_BUSY write contention and minimizes RSS.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	if dbPath == ":memory:" {
		for _, p := range []string{
			"PRAGMA foreign_keys = ON",
			"PRAGMA cache_size = -2000",
		} {
			if _, err := db.Exec(p); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("pragma %q: %w", p, err)
			}
		}
	}

	s := &Store{db: db, touchCh: make(chan sessionTouch, touchQueueSize)}
	// Migrate through the writer first so the WAL journal mode, every table and
	// every index exist on disk before a read-only handle touches the file.
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	// Sessions accumulate one row per login forever; drop the ones no client has
	// touched in staleSessionMaxAge at startup. API keys are never pruned here.
	_, _ = s.PruneStaleSessions(staleSessionMaxAge)

	if dbPath == ":memory:" {
		// A second pool would get its own empty in-memory database, so readers
		// share the writer handle instead.
		s.rdb = db
		s.startTouchWorker()
		return s, nil
	}

	rdb, err := sql.Open("sqlite", readDSN(dbPath))
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open sqlite reader: %w", err)
	}
	rdb.SetMaxOpenConns(readPoolSize)
	rdb.SetMaxIdleConns(2)
	rdb.SetConnMaxLifetime(0)
	if err := rdb.Ping(); err != nil {
		_ = rdb.Close()
		_ = db.Close()
		return nil, fmt.Errorf("open sqlite reader: %w", err)
	}
	s.rdb = rdb
	s.startTouchWorker()
	return s, nil
}

// readPoolSize is the number of concurrent read-only connections Jellyfin API
// requests may hold. WAL readers never block the single writer.
const readPoolSize = 4

// Close drains the activity writer, then closes both pools, tolerating the
// :memory: alias where rdb == db.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	// Stop the writer before the pools go away: queued stamps would otherwise be
	// written against a closed handle.
	s.touchCloseOnce.Do(func() {
		s.touchMu.Lock()
		if s.touchCh != nil {
			close(s.touchCh)
			s.touchCh = nil
		}
		s.touchMu.Unlock()
		s.touchWG.Wait()
	})
	var err error
	if s.rdb != nil && s.rdb != s.db {
		err = s.rdb.Close()
	}
	if s.db != nil {
		if dbErr := s.db.Close(); err == nil {
			err = dbErr
		}
	}
	return err
}

// startTouchWorker launches the single background writer that commits session
// activity stamps off the request path.
func (s *Store) startTouchWorker() {
	ch := s.touchCh
	if ch == nil {
		return
	}
	// The worker holds its own channel reference: Close clears the field so new
	// senders stop enqueuing, and the worker still sees the close to exit.
	s.touchWG.Add(1)
	go s.runTouchWorker(ch)
}

// runTouchWorker commits queued stamps until ch is closed, coalescing whatever is
// already queued into the same transaction.
func (s *Store) runTouchWorker(ch chan sessionTouch) {
	defer s.touchWG.Done()
	for first := range ch {
		batch := []sessionTouch{first}
		open := true
		for open && len(batch) < touchQueueSize {
			select {
			case t, ok := <-ch:
				if !ok {
					open = false
					break
				}
				batch = append(batch, t)
			default:
				open = false
			}
		}
		s.applyTouches(batch)
	}
}

// applyTouches writes one batch of stamps inside a single short transaction, so
// N tens-of-seconds-apart requests cost one WAL commit instead of 2N. Activity
// bookkeeping is best effort: a failure is dropped rather than retried.
func (s *Store) applyTouches(batch []sessionTouch) {
	if len(batch) == 0 || s.db == nil {
		return
	}
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()
	sessStmt, err := tx.Prepare(`UPDATE sessions SET last_seen_at = ? WHERE token = ?`)
	if err != nil {
		return
	}
	userStmt, err := tx.Prepare(`UPDATE users SET last_activity_at = ? WHERE id = ?`)
	if err != nil {
		_ = sessStmt.Close()
		return
	}
	for _, t := range batch {
		if _, err := sessStmt.Exec(t.At, t.Token); err != nil {
			break
		}
		if _, err := userStmt.Exec(t.At, t.UserID); err != nil {
			break
		}
	}
	_ = userStmt.Close()
	_ = sessStmt.Close()
	_ = tx.Commit()
}

// touchSession records session activity without blocking the caller. When the
// queue is full or the store is closing the stamp is dropped: losing one 60s
// refresh is far cheaper than an HTTP request waiting on SQLite.
func (s *Store) touchSession(token, userID string, at int64) {
	if s == nil || token == "" {
		return
	}
	s.touchMu.RLock()
	defer s.touchMu.RUnlock()
	if s.touchCh == nil {
		// Stores assembled by hand (unit tests) have no worker; keep the old
		// synchronous behaviour instead of silently dropping the stamp.
		s.applyTouches([]sessionTouch{{Token: token, UserID: userID, At: at}})
		return
	}
	select {
	case s.touchCh <- sessionTouch{Token: token, UserID: userID, At: at}:
	default:
	}
}

func (s *Store) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS meta_kv (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
	id TEXT PRIMARY KEY,
	username TEXT NOT NULL UNIQUE COLLATE NOCASE,
	password_hash TEXT NOT NULL,
	is_admin INTEGER NOT NULL DEFAULT 0,
	stream_mode TEXT NOT NULL DEFAULT 'auto',
	created_at INTEGER NOT NULL,
	last_login_at INTEGER NOT NULL DEFAULT 0,
	last_activity_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS sessions (
	token TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	client TEXT NOT NULL DEFAULT '',
	device TEXT NOT NULL DEFAULT '',
	device_id TEXT NOT NULL DEFAULT '',
	version TEXT NOT NULL DEFAULT '',
	is_api_key INTEGER NOT NULL DEFAULT 0,
	label TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions(user_id);

CREATE TABLE IF NOT EXISTS libraries (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	collection_type TEXT NOT NULL,
	prefix TEXT NOT NULL UNIQUE,
	is_anime INTEGER NOT NULL DEFAULT 0,
	etag TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS items (
	id TEXT PRIMARY KEY,
	library_id TEXT NOT NULL REFERENCES libraries(id) ON DELETE CASCADE,
	parent_id TEXT NOT NULL DEFAULT '',
	series_id TEXT NOT NULL DEFAULT '',
	season_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	name TEXT NOT NULL,
	sort_name TEXT NOT NULL,
	original_title TEXT NOT NULL DEFAULT '',
	rel_path TEXT NOT NULL DEFAULT '',
	size_bytes INTEGER NOT NULL DEFAULT 0,
	mtime_unix INTEGER NOT NULL DEFAULT 0,
	year INTEGER NOT NULL DEFAULT 0,
	season_num INTEGER NOT NULL DEFAULT 0,
	episode_num INTEGER NOT NULL DEFAULT 0,
	episode_end_num INTEGER NOT NULL DEFAULT 0,
	overview TEXT NOT NULL DEFAULT '',
	tagline TEXT NOT NULL DEFAULT '',
	genres_json TEXT NOT NULL DEFAULT '[]',
	studios_json TEXT NOT NULL DEFAULT '[]',
	rating REAL NOT NULL DEFAULT 0,
	official_rating TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	premiere_date TEXT NOT NULL DEFAULT '',
	provider_ids_json TEXT NOT NULL DEFAULT '{}',
	runtime_ticks INTEGER NOT NULL DEFAULT 0,
	container TEXT NOT NULL DEFAULT '',
	probed INTEGER NOT NULL DEFAULT 0,
	metadata_fetched INTEGER NOT NULL DEFAULT 0,
	primary_image_tag TEXT NOT NULL DEFAULT '',
	backdrop_image_tag TEXT NOT NULL DEFAULT '',
	thumb_image_tag TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_items_parent ON items(parent_id, kind);
CREATE INDEX IF NOT EXISTS idx_items_series ON items(series_id, kind, season_num, episode_num);
CREATE INDEX IF NOT EXISTS idx_items_library_kind ON items(library_id, kind, sort_name);
CREATE INDEX IF NOT EXISTS idx_items_rel_path ON items(rel_path);
CREATE INDEX IF NOT EXISTS idx_items_created ON items(library_id, kind, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_items_kind_updated ON items(kind, updated_at DESC, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_items_season_kind ON items(season_id, kind);
CREATE INDEX IF NOT EXISTS idx_items_kind_sort ON items(kind, sort_name);

CREATE TABLE IF NOT EXISTS media_streams (
	item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	stream_index INTEGER NOT NULL,
	stream_type TEXT NOT NULL,
	codec TEXT NOT NULL DEFAULT '',
	language TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	display_title TEXT NOT NULL DEFAULT '',
	width INTEGER NOT NULL DEFAULT 0,
	height INTEGER NOT NULL DEFAULT 0,
	bit_depth INTEGER NOT NULL DEFAULT 0,
	channels INTEGER NOT NULL DEFAULT 0,
	sample_rate INTEGER NOT NULL DEFAULT 0,
	is_default INTEGER NOT NULL DEFAULT 0,
	is_forced INTEGER NOT NULL DEFAULT 0,
	is_external INTEGER NOT NULL DEFAULT 0,
	external_rel_path TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (item_id, stream_index)
);
CREATE INDEX IF NOT EXISTS idx_media_streams_type_item ON media_streams(stream_type, item_id);

CREATE TABLE IF NOT EXISTS user_data (
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	position_ticks INTEGER NOT NULL DEFAULT 0,
	played INTEGER NOT NULL DEFAULT 0,
	play_count INTEGER NOT NULL DEFAULT 0,
	is_favorite INTEGER NOT NULL DEFAULT 0,
	last_played_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, item_id)
);
CREATE INDEX IF NOT EXISTS idx_user_data_resume ON user_data(user_id, position_ticks, last_played_at DESC);
CREATE INDEX IF NOT EXISTS idx_user_data_played ON user_data(user_id, played, last_played_at DESC);
CREATE INDEX IF NOT EXISTS idx_user_data_fav ON user_data(user_id, is_favorite) WHERE is_favorite = 1;

CREATE TABLE IF NOT EXISTS display_prefs (
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	client TEXT NOT NULL,
	prefs_id TEXT NOT NULL,
	data_json TEXT NOT NULL,
	PRIMARY KEY (user_id, client, prefs_id)
);

CREATE TABLE IF NOT EXISTS series_prefs (
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	series_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	audio_lang TEXT NOT NULL DEFAULT '',
	subtitle_lang TEXT NOT NULL DEFAULT '',
	subtitle_off INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, series_id)
);

CREATE TABLE IF NOT EXISTS playlists (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	overview TEXT NOT NULL DEFAULT '',
	open_access INTEGER NOT NULL DEFAULT 0,
	media_type TEXT NOT NULL DEFAULT 'Video',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_playlists_user ON playlists(user_id);

CREATE TABLE IF NOT EXISTS playlist_shares (
	playlist_id TEXT NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
	user_id TEXT NOT NULL,
	can_edit INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (playlist_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_playlist_shares_user ON playlist_shares(user_id, playlist_id);

CREATE TABLE IF NOT EXISTS playlist_items (
	playlist_id TEXT NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
	item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	position INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (playlist_id, item_id)
);

CREATE TABLE IF NOT EXISTS watch_history (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	item_id TEXT NOT NULL,
	item_name TEXT NOT NULL,
	series_name TEXT NOT NULL DEFAULT '',
	watched_seconds INTEGER NOT NULL DEFAULT 0,
	completed INTEGER NOT NULL DEFAULT 0,
	watched_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_watch_history_time ON watch_history(watched_at DESC);
CREATE INDEX IF NOT EXISTS idx_watch_history_user ON watch_history(user_id, watched_at DESC);

CREATE TABLE IF NOT EXISTS collections (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	sort_name TEXT NOT NULL,
	overview TEXT NOT NULL DEFAULT '',
	primary_image_tag TEXT NOT NULL DEFAULT '',
	primary_blurhash TEXT NOT NULL DEFAULT '',
	is_locked INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS collection_items (
	collection_id TEXT NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
	item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	position INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (collection_id, item_id)
);

CREATE TABLE IF NOT EXISTS upcoming_episodes (
	series_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	series_name TEXT NOT NULL,
	season_num INTEGER NOT NULL,
	episode_num INTEGER NOT NULL,
	name TEXT NOT NULL,
	overview TEXT NOT NULL DEFAULT '',
	air_date TEXT NOT NULL,
	source TEXT NOT NULL DEFAULT 'remote',
	PRIMARY KEY (series_id, season_num, episode_num)
);
CREATE INDEX IF NOT EXISTS idx_upcoming_airdate ON upcoming_episodes(air_date ASC);

CREATE TABLE IF NOT EXISTS item_genres (
	item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	genre TEXT NOT NULL,
	genre_lower TEXT NOT NULL,
	PRIMARY KEY (item_id, genre_lower)
);
CREATE INDEX IF NOT EXISTS idx_item_genres_lookup ON item_genres(genre_lower, item_id);

CREATE TABLE IF NOT EXISTS item_studios (
	item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	studio TEXT NOT NULL,
	studio_lower TEXT NOT NULL,
	PRIMARY KEY (item_id, studio_lower)
);
CREATE INDEX IF NOT EXISTS idx_item_studios_lookup ON item_studios(studio_lower, item_id);

CREATE TABLE IF NOT EXISTS item_tags (
	item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	tag TEXT NOT NULL,
	tag_lower TEXT NOT NULL,
	PRIMARY KEY (item_id, tag_lower)
);
CREATE INDEX IF NOT EXISTS idx_item_tags_lookup ON item_tags(tag_lower, item_id);

CREATE TABLE IF NOT EXISTS item_people (
	item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
	person_id TEXT NOT NULL,
	name TEXT NOT NULL,
	name_lower TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT '',
	person_type TEXT NOT NULL DEFAULT 'Actor',
	PRIMARY KEY (item_id, person_id, person_type)
);
CREATE INDEX IF NOT EXISTS idx_item_people_pid ON item_people(person_id, item_id);
CREATE INDEX IF NOT EXISTS idx_item_people_name ON item_people(name_lower, item_id);
`
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}

	// Idempotent v2 + v3 column upgrades on existing databases
	alters := []struct {
		table, col, def string
	}{
		{"items", "chapters_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"items", "segments_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"items", "segments_fetched", "INTEGER NOT NULL DEFAULT 0"},
		{"items", "thumb_url", "TEXT NOT NULL DEFAULT ''"},
		{"items", "people_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"items", "versions_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"items", "primary_blurhash", "TEXT NOT NULL DEFAULT ''"},
		{"items", "backdrop_blurhash", "TEXT NOT NULL DEFAULT ''"},
		{"items", "primary_image_width", "INTEGER NOT NULL DEFAULT 0"},
		{"items", "primary_image_height", "INTEGER NOT NULL DEFAULT 0"},
		{"items", "backdrop_image_width", "INTEGER NOT NULL DEFAULT 0"},
		{"items", "backdrop_image_height", "INTEGER NOT NULL DEFAULT 0"},
		{"items", "tags_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"items", "logo_image_tag", "TEXT NOT NULL DEFAULT ''"},
		{"items", "parental_level", "INTEGER NOT NULL DEFAULT 0"},
		{"media_streams", "frame_rate", "REAL NOT NULL DEFAULT 0"},
		{"media_streams", "video_range", "TEXT NOT NULL DEFAULT ''"},
		{"media_streams", "video_range_type", "TEXT NOT NULL DEFAULT ''"},
		{"media_streams", "channel_layout", "TEXT NOT NULL DEFAULT ''"},
		{"media_streams", "hearing_impaired", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "audio_lang", "TEXT NOT NULL DEFAULT ''"},
		{"users", "subtitle_lang", "TEXT NOT NULL DEFAULT 'eng'"},
		{"users", "subtitle_mode", "TEXT NOT NULL DEFAULT 'Default'"},
		{"users", "lan_redirect", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "anilist_token", "TEXT NOT NULL DEFAULT ''"},
		{"users", "enabled_libraries_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"users", "max_parental_rating", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "avatar_tag", "TEXT NOT NULL DEFAULT ''"},
		{"users", "ordered_views_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"users", "my_media_excludes_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"users", "hide_played_in_latest", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "enable_remote_access", "INTEGER NOT NULL DEFAULT 1"},
		{"users", "access_schedules_json", "TEXT NOT NULL DEFAULT '[]'"},
		{"users", "is_hidden", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "is_disabled", "INTEGER NOT NULL DEFAULT 0"},
		{"users", "config_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"users", "policy_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"playlists", "open_access", "INTEGER NOT NULL DEFAULT 0"},
		{"playlists", "media_type", "TEXT NOT NULL DEFAULT 'Video'"},
		{"collections", "is_locked", "INTEGER NOT NULL DEFAULT 0"},
		{"user_data", "hide_from_resume", "INTEGER NOT NULL DEFAULT 0"},
		{"upcoming_episodes", "source", "TEXT NOT NULL DEFAULT 'remote'"},
	}
	// Image dimensions (primary_image_width/height, backdrop_image_width/height)
	// deliberately get NO backfill gate, unlike hearing_impaired below. The
	// dimensions are captured free at cache time from the same DecodeConfig the
	// BlurHash already reads, so only NEW caches learn them; a force-recache of
	// every existing image would re-download/re-read the whole library's artwork
	// (frugality violation) for a cosmetic DTO field. Legacy rows keep 0, and the
	// DTO omits Height/Width while the stored value is 0 (truthful unknown) until
	// the image is re-cached by a metadata refresh or a new upload.
	// hiColumnAdded records whether this startup added the hearing_impaired
	// column (existing database) as opposed to the column already being
	// present (fresh database created with it, or a previous migration).
	hiColumnAdded := false
	for _, a := range alters {
		added, err := s.addColumnIfMissing(a.table, a.col, a.def)
		if err != nil {
			return err
		}
		if a.table == "media_streams" && a.col == "hearing_impaired" {
			hiColumnAdded = added
		}
	}
	if err := s.EnsureTOTPSchema(); err != nil {
		return err
	}
	// One-time hearing-impaired backfill gate. A database that just gained the
	// column over EXISTING stream rows was probed by a build that never
	// captured the HI flag, so the flag stays unset and the next full scan
	// runs a single force-reprobe (see HearingImpairedReprobePending), marking
	// it done only after that pass completes. A fresh database has no rows yet
	// — its first scan probes every item anyway — so the flag is set
	// immediately and no force-reprobe is ever scheduled.
	if hiColumnAdded {
		var hasRows bool
		if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM media_streams)`).Scan(&hasRows); err != nil {
			return err
		}
		if !hasRows {
			if err := s.SetMeta(hearingImpairedReprobeKey, "1"); err != nil {
				return err
			}
		}
	}
	// idx_items_parental must be created after the column exists on upgraded databases.
	if _, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_items_parental ON items(parental_level)`); err != nil {
		return err
	}
	if err := s.backfillParentalLevels(); err != nil {
		return err
	}
	if err := s.backfillInheritedParentalLevels(); err != nil {
		return err
	}
	if err := s.EnsurePlaystateRatingSchema(); err != nil {
		return err
	}
	if err := s.MigrateSessionsP14a(); err != nil {
		return err
	}
	if err := s.MigrateTaskTriggersP14b(); err != nil {
		return err
	}
	if err := s.MigrateImagesP15(); err != nil {
		return err
	}
	return s.backfillFacets()
}

// backfillInheritedParentalLevels raises the parental_level of unrated Season
// and Episode rows to their Series row's level. One statement, idempotent, and
// it never touches updated_at so "latest" ordering is unaffected.
//
// Official 10.10.7 (digest-pinned probe Q1): OfficialRating is a DIRECT-only
// property — child DTOs omit the key entirely unless the item has its own
// rating, and inheritance exists only via the computed
// InheritedParentalRatingValue (BaseItem.cs:669, :1568). official_rating is
// therefore never copied here; only the numeric level is inherited. Rows that
// already carry an own official_rating keep their own level (own-wins, probe
// Q2). Databases upgraded from builds that propagated official_rating onto
// children keep those stale strings: they are indistinguishable from direct
// ratings, so they are deliberately NOT heuristic-cleared — a metadata refresh
// re-parses each item's own NFO and rewrites official_rating from it (episode
// mpaa is parsed since the P17 rating work), restoring true direct values.
func (s *Store) backfillInheritedParentalLevels() error {
	_, err := s.db.Exec(`
		UPDATE items
		SET parental_level = (SELECT p.parental_level FROM items p WHERE p.id = items.series_id)
		WHERE parental_level = 0
		  AND official_rating = ''
		  AND series_id != ''
		  AND kind IN ('Season', 'Episode')
		  AND EXISTS (SELECT 1 FROM items p WHERE p.id = items.series_id AND p.parental_level > 0)`)
	return err
}

// facetBackfillKey marks the one-time projection of the JSON facet columns into
// the normalized facet tables.
const facetBackfillKey = "facets_backfilled_v1"

// hearingImpairedReprobeKey marks the one-time force-reprobe that backfills
// the persisted subtitle hearing-impaired flag on databases migrated from
// builds whose prober never captured it (MKV FlagHearingImpaired 0x55AB and
// the .sdh./.hi. sidecar filename tokens). The key is absent on a migrated
// database until a full scan completes a force-reprobe pass; fresh databases
// get it set during migrate() because their first scan probes everything.
const hearingImpairedReprobeKey = "hearing_impaired_reprobe_v1"

// HearingImpairedReprobePending reports whether the one-time hearing-impaired
// backfill force-reprobe still has to run (the meta_kv flag is absent).
func (s *Store) HearingImpairedReprobePending() (bool, error) {
	v, err := s.GetMeta(hearingImpairedReprobeKey)
	if err != nil {
		return false, err
	}
	return v == "", nil
}

// MarkHearingImpairedReprobeDone records that the one-time hearing-impaired
// backfill force-reprobe completed. Idempotent: re-runs are no-ops.
func (s *Store) MarkHearingImpairedReprobeDone() error {
	return s.SetMeta(hearingImpairedReprobeKey, "1")
}

// backfillFacets fills the normalized facet tables from the JSON columns for
// databases written before those tables existed. It runs at most once per
// database and deliberately never touches items.updated_at, so "latest" ordering
// is unaffected by the upgrade.
func (s *Store) backfillFacets() error {
	var done string
	err := s.db.QueryRow(`SELECT value FROM meta_kv WHERE key = ?`, facetBackfillKey).Scan(&done)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if done != "" {
		return nil
	}

	type legacyFacets struct {
		id                            string
		genres, studios, tags, people string
	}
	var pending []legacyFacets
	rows, err := s.db.Query(`
		SELECT id, genres_json, studios_json, tags_json, people_json
		FROM items
		WHERE genres_json != '[]' OR studios_json != '[]' OR tags_json != '[]' OR people_json != '[]'`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var lf legacyFacets
		if err := rows.Scan(&lf.id, &lf.genres, &lf.studios, &lf.tags, &lf.people); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, lf)
	}
	rowsErr := rows.Err()
	rows.Close() // MaxOpenConns(1): release before the transaction below.
	if rowsErr != nil {
		return rowsErr
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, lf := range pending {
		var genres, studios, tags []string
		var people []Person
		_ = json.Unmarshal([]byte(lf.genres), &genres)
		_ = json.Unmarshal([]byte(lf.studios), &studios)
		_ = json.Unmarshal([]byte(lf.tags), &tags)
		_ = json.Unmarshal([]byte(lf.people), &people)
		if err := insertItemFacets(tx, lf.id, genres, studios, tags, people); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(
		`INSERT INTO meta_kv(key, value) VALUES(?, '1') ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		facetBackfillKey,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// execer is implemented by *sql.DB and *sql.Tx so facet rows can be written from
// both the upsert transaction and the migration backfill.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// syncItemFacetsTx replaces every facet row of one item inside the caller's
// transaction. Deleting by item_id is a primary-key range delete, so an item
// whose genres or people were cleared cannot keep stale facets.
func syncItemFacetsTx(tx *sql.Tx, it *Item) error {
	if _, err := tx.Exec(`DELETE FROM item_genres WHERE item_id = ?`, it.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM item_studios WHERE item_id = ?`, it.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM item_tags WHERE item_id = ?`, it.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM item_people WHERE item_id = ?`, it.ID); err != nil {
		return err
	}
	return insertItemFacets(tx, it.ID, it.Genres, it.Studios, it.Tags, it.People)
}

// insertItemFacets writes trimmed, de-duplicated facet rows. INSERT OR IGNORE
// keeps a re-run of the migration backfill idempotent.
func insertItemFacets(e execer, itemID string, genres, studios, tags []string, people []Person) error {
	for _, g := range facetPairs(genres) {
		if _, err := e.Exec(
			`INSERT OR IGNORE INTO item_genres(item_id, genre, genre_lower) VALUES(?, ?, ?)`,
			itemID, g.value, g.lower,
		); err != nil {
			return err
		}
	}
	for _, st := range facetPairs(studios) {
		if _, err := e.Exec(
			`INSERT OR IGNORE INTO item_studios(item_id, studio, studio_lower) VALUES(?, ?, ?)`,
			itemID, st.value, st.lower,
		); err != nil {
			return err
		}
	}
	for _, tg := range facetPairs(tags) {
		if _, err := e.Exec(
			`INSERT OR IGNORE INTO item_tags(item_id, tag, tag_lower) VALUES(?, ?, ?)`,
			itemID, tg.value, tg.lower,
		); err != nil {
			return err
		}
	}
	for _, p := range facetPeople(people) {
		if _, err := e.Exec(
			`INSERT OR IGNORE INTO item_people(item_id, person_id, name, name_lower, role, person_type) VALUES(?, ?, ?, ?, ?, ?)`,
			itemID, p.id, p.name, p.lower, p.role, p.typ,
		); err != nil {
			return err
		}
	}
	return nil
}

// facetPair keeps the canonical spelling of a facet value next to its lowercase
// lookup key.
type facetPair struct {
	value string
	lower string
}

// facetPairs trims, drops empties and de-duplicates on the lowercase key while
// keeping the first spelling seen.
func facetPairs(values []string) []facetPair {
	out := make([]facetPair, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		lower := strings.ToLower(v)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		out = append(out, facetPair{value: v, lower: lower})
	}
	return out
}

// facetPerson is one de-duplicated cast row ready for item_people.
type facetPerson struct {
	id, name, lower, role, typ string
}

// facetPeople de-duplicates people on the (person, type) primary key, deriving
// the same deterministic person ID the /Persons endpoints resolve.
func facetPeople(people []Person) []facetPerson {
	out := make([]facetPerson, 0, len(people))
	seen := make(map[string]bool, len(people))
	for _, p := range people {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			continue
		}
		lower := strings.ToLower(name)
		id := DeterministicID("person:" + lower)
		typ := strings.TrimSpace(p.Type)
		key := id + "\x00" + typ
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, facetPerson{
			id:    id,
			name:  name,
			lower: lower,
			role:  strings.TrimSpace(p.Role),
			typ:   typ,
		})
	}
	return out
}

// backfillParentalLevels fills items.parental_level for rows written before the
// column existed. updated_at is deliberately left alone so "latest" ordering
// never changes because of a migration.
func (s *Store) backfillParentalLevels() error {
	rows, err := s.db.Query(`SELECT id, official_rating FROM items WHERE official_rating != '' AND parental_level = 0`)
	if err != nil {
		return err
	}
	type pendingLevel struct {
		id  string
		lvl int
	}
	var pending []pendingLevel
	for rows.Next() {
		var id, rating string
		if err := rows.Scan(&id, &rating); err != nil {
			rows.Close()
			return err
		}
		if lvl := RatingLevel(rating); lvl > 0 {
			pending = append(pending, pendingLevel{id: id, lvl: lvl})
		}
	}
	rowsErr := rows.Err()
	rows.Close() // MUST close before the transaction below: MaxOpenConns(1).
	if rowsErr != nil {
		return rowsErr
	}
	if len(pending) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`UPDATE items SET parental_level = ? WHERE id = ? AND parental_level = 0`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, p := range pending {
		if _, err := stmt.Exec(p.lvl, p.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PropagateSeriesParentalRating raises the parental_level of a Series' unrated
// Season and Episode rows to the series' level, so the parental cap can gate
// them. official_rating is never written: per the official 10.10.7 probe (Q1)
// it is direct-only, and per Q2 the list ACL is own-wins — a child with its own
// rating keeps its own level even when it is lower than the series'. The raise
// is one-sided (parental_level < ?): probe Q3 proved a plain refresh never
// lowers or clears inherited values, so removal asymmetry matches official.
// updated_at is left alone: inheriting a level must not reorder "latest".
func (s *Store) PropagateSeriesParentalRating(seriesID, officialRating string) error {
	seriesID = NormalizeID(seriesID)
	officialRating = strings.TrimSpace(officialRating)
	if seriesID == "" || officialRating == "" {
		return nil
	}
	lvl := RatingLevel(officialRating)
	_, err := s.db.Exec(`
		UPDATE items
		SET parental_level = ?
		WHERE series_id = ?
		  AND kind IN ('Season', 'Episode')
		  AND official_rating = ''
		  AND parental_level < ?`,
		lvl, seriesID, lvl)
	return err
}

// PruneStaleSessions deletes login sessions untouched for maxAgeSec seconds and
// reports how many rows went. API keys are exempt: they are long-lived
// credentials, not logins, so a seldom-used key must not disappear.
func (s *Store) PruneStaleSessions(maxAgeSec int64) (int64, error) {
	if maxAgeSec <= 0 {
		return 0, nil
	}
	res, err := s.db.Exec(`DELETE FROM sessions WHERE is_api_key = 0 AND last_seen_at < ?`,
		nowUnix()-maxAgeSec)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if err := s.cleanupOrphanedSessionStateP14a(); err != nil {
		return 0, err
	}
	return n, nil
}

// addColumnIfMissing adds col to table when absent and reports whether the
// ALTER TABLE actually ran (false when the column already existed).
func (s *Store) addColumnIfMissing(table, col, colDef string) (bool, error) {
	rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			if strings.EqualFold(name, col) {
				return false, nil
			}
		}
	}
	_, err = s.db.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, col, colDef))
	return err == nil, err
}

// GetOrCreateServerID returns a stable 32-hex UUID identifying this Tektifin instance.
func (s *Store) GetOrCreateServerID() (string, error) {
	v, err := s.GetMeta("server_id")
	if err != nil {
		return "", err
	}
	if v != "" {
		return v, nil
	}
	id := NewRandomID()
	if err := s.SetMeta("server_id", id); err != nil {
		return "", err
	}
	return id, nil
}

// GetMeta retrieves a string value from meta_kv (empty string if absent).
func (s *Store) GetMeta(key string) (string, error) {
	var val string
	err := s.reader().QueryRow(`SELECT value FROM meta_kv WHERE key = ?`, key).Scan(&val)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return val, err
}

// SetMeta upserts a key/value pair into meta_kv.
func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO meta_kv(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value,
	)
	return err
}

// NormalizeID strips hyphens and lowercases a Jellyfin UUID string.
func NormalizeID(id string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(id), "-", ""))
}

// DeterministicID computes an RFC 4122 UUIDv5 formatted as 32 lowercase hex chars.
func DeterministicID(key string) string {
	h := sha1.New()
	h.Write(tektifinNamespace[:])
	h.Write([]byte(key))
	sum := h.Sum(nil)
	var u [16]byte
	copy(u[:], sum[:16])
	u[6] = (u[6] & 0x0f) | 0x50 // version 5
	u[8] = (u[8] & 0x3f) | 0x80 // RFC 4122 variant
	return hex.EncodeToString(u[:])
}

// NewRandomID returns a random UUIDv4 formatted as 32 lowercase hex chars.
func NewRandomID() string {
	var u [16]byte
	if _, err := rand.Read(u[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	u[6] = (u[6] & 0x0f) | 0x40
	u[8] = (u[8] & 0x3f) | 0x80
	return hex.EncodeToString(u[:])
}

// NewToken returns a cryptographically random 64-char hex bearer token.
func NewToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// SortName normalizes a title for alphabetical sorting (strips leading A/An/The).
func SortName(title string) string {
	t := strings.ToLower(strings.TrimSpace(title))
	for _, prefix := range []string{"the ", "an ", "a "} {
		if strings.HasPrefix(t, prefix) && len(t) > len(prefix) {
			t = strings.TrimSpace(t[len(prefix):])
			break
		}
	}
	return t
}

func nowUnix() int64 {
	return time.Now().UTC().Unix()
}
