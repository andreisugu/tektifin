package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"
)

// ---------- fixture ----------

type perfFixture struct {
	st       *Store
	path     string
	user     *User
	libID    string
	series   []*Item
	seasons  []*Item
	episodes []*Item
	movies   []*Item
}

const perfSeriesCount = 30
const perfSeasonPerSeries = 2
const perfEpisodePerSeason = 3
const perfMovieCount = 250

func (fx *perfFixture) allItems() []*Item {
	out := make([]*Item, 0, len(fx.series)+len(fx.seasons)+len(fx.episodes)+len(fx.movies))
	out = append(out, fx.series...)
	out = append(out, fx.seasons...)
	out = append(out, fx.episodes...)
	out = append(out, fx.movies...)
	return out
}

func sampleStreams(prefix string, withSub bool) []MediaStream {
	out := []MediaStream{
		{StreamType: "Video", Codec: "h264", Width: 1920, Height: 1080, FrameRate: 23.976, VideoRange: "SDR", VideoRangeType: "SDR"},
		{StreamType: "Audio", Codec: "aac", Language: "eng", Channels: 2, ChannelLayout: "stereo", SampleRate: 48000, IsDefault: true},
	}
	if withSub {
		out = append(out, MediaStream{StreamType: "Subtitle", Codec: "srt", Language: "eng", ExternalRelPath: prefix + ".en.srt", IsExternal: true})
	}
	for i := range out {
		out[i].StreamIndex = i
		out[i].Title = fmt.Sprintf("%s stream %d", out[i].StreamType, i)
	}
	return out
}

func newPerfFixture(t *testing.T) *perfFixture {
	t.Helper()
	// A file-backed database lets a second (instrumented) connection observe the
	// exact same schema and data.
	dbPath := filepath.Join(t.TempDir(), "perf.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	fx := &perfFixture{st: st, path: dbPath, libID: DeterministicID("library:Perf")}
	if err := st.SyncLibraries([]Library{{ID: fx.libID, Name: "Perf", CollectionType: "movies", Prefix: "Perf"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	u, err := st.CreateUser("perf-watcher", "perf-pass-1", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	fx.user = u

	ratings := []string{"R", "PG-13", "TV-14", "G", "TV-MA", "NC-17"}
	genresPool := [][]string{{"Action", "Drama"}, {"Comedy"}, {"Drama", "Comedy"}, {"Action"}}
	studiosPool := [][]string{{"Studio A"}, {"Studio B", "Studio C"}}
	tagsPool := [][]string{{"favourite"}, {"rewatch", "classic"}, {}}

	for i := 0; i < perfSeriesCount; i++ {
		serID := DeterministicID(fmt.Sprintf("series:Perf/Series %02d", i))
		ser := &Item{
			ID: serID, LibraryID: fx.libID, ParentID: fx.libID, Kind: "Series",
			Name:           fmt.Sprintf("Series %02d", i),
			OfficialRating: ratings[i%len(ratings)],
			Genres:         genresPool[i%len(genresPool)],
			Studios:        studiosPool[i%len(studiosPool)],
			Tags:           tagsPool[i%len(tagsPool)],
			Year:           2000 + i,
		}
		fx.series = append(fx.series, ser)
		if err := st.UpsertItem(ser); err != nil {
			t.Fatalf("upsert series: %v", err)
		}

		for seasonNum := 1; seasonNum <= perfSeasonPerSeries; seasonNum++ {
			seaID := DeterministicID(fmt.Sprintf("season:Perf/Series %02d:S%d", i, seasonNum))
			sea := &Item{
				ID: seaID, LibraryID: fx.libID, ParentID: serID, SeriesID: serID, Kind: "Season",
				Name:      fmt.Sprintf("Season %d", seasonNum),
				SeasonNum: seasonNum,
				Genres:    genresPool[i%len(genresPool)],
			}
			fx.seasons = append(fx.seasons, sea)
			if err := st.UpsertItem(sea); err != nil {
				t.Fatalf("upsert season: %v", err)
			}

			for epNum := 1; epNum <= perfEpisodePerSeason; epNum++ {
				epID := DeterministicID(fmt.Sprintf("episode:Perf/Series %02d/S%02dE%02d", i, seasonNum, epNum))
				ep := &Item{
					ID: epID, LibraryID: fx.libID, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode",
					Name:           fmt.Sprintf("Series %02d S%dE%d", i, seasonNum, epNum),
					SeasonNum:      seasonNum,
					EpisodeNum:     epNum,
					RuntimeTicks:   2400 * 10_000_000,
					OfficialRating: ratings[i%len(ratings)],
					Genres:         genresPool[i%len(genresPool)],
				}
				fx.episodes = append(fx.episodes, ep)
				if err := st.UpsertItem(ep); err != nil {
					t.Fatalf("upsert episode: %v", err)
				}
				// Only a slice carries streams so the nil-stream path is exercised too.
				if i < 6 {
					if err := st.ReplaceMediaStreams(epID, sampleStreams(epID, seasonNum == 1)); err != nil {
						t.Fatalf("streams: %v", err)
					}
				}
			}
		}
	}

	movieRatings := []string{"R", "PG", "G", "PG-13", ""}
	for i := 0; i < perfMovieCount; i++ {
		mvID := DeterministicID(fmt.Sprintf("movie:Perf/Movie %03d", i))
		mv := &Item{
			ID: mvID, LibraryID: fx.libID, ParentID: fx.libID, Kind: "Movie",
			Name:           fmt.Sprintf("Movie %03d", i),
			OfficialRating: movieRatings[i%len(movieRatings)],
			Genres:         genresPool[i%len(genresPool)],
			Studios:        studiosPool[i%len(studiosPool)],
			Tags:           tagsPool[i%len(tagsPool)],
			Year:           1990 + i%30,
			RuntimeTicks:   6000 * 10_000_000,
			Rating:         float64(i%10) / 2,
		}
		fx.movies = append(fx.movies, mv)
		if err := st.UpsertItem(mv); err != nil {
			t.Fatalf("upsert movie: %v", err)
		}
		if i < 10 {
			streams := sampleStreams(mvID, i%2 == 0)
			if i%3 == 0 {
				streams[0].Width, streams[0].Height = 3840, 2160
			}
			if err := st.ReplaceMediaStreams(mvID, streams); err != nil {
				t.Fatalf("movie streams: %v", err)
			}
		}
	}

	// Watch state: 2 played + 1 resumable episode per series, favourites sprinkled in.
	played := 0
	for _, ep := range fx.episodes {
		switch {
		case ep.SeasonNum == 1 && ep.EpisodeNum <= 2:
			if _, err := st.UpdateProgress(fx.user.ID, ep.ID, ep.RuntimeTicks, true); err != nil {
				t.Fatalf("update progress: %v", err)
			}
			played++
		case ep.SeasonNum == 1 && ep.EpisodeNum == 3:
			if _, err := st.UpdateProgress(fx.user.ID, ep.ID, ep.RuntimeTicks/2, false); err != nil {
				t.Fatalf("update progress: %v", err)
			}
		}
	}
	if played != perfSeriesCount*2 {
		t.Fatalf("expected %d played episodes, got %d", perfSeriesCount*2, played)
	}
	for i, ser := range fx.series {
		if i%3 == 0 {
			if _, err := st.SetFavorite(fx.user.ID, ser.ID, true); err != nil {
				t.Fatalf("favorite series: %v", err)
			}
		}
	}
	for i, mv := range fx.movies {
		if i%4 == 0 {
			if _, err := st.SetFavorite(fx.user.ID, mv.ID, true); err != nil {
				t.Fatalf("favorite movie: %v", err)
			}
		}
		if i%5 == 0 {
			if _, err := st.SetPlayed(fx.user.ID, mv.ID, true); err != nil {
				t.Fatalf("played movie: %v", err)
			}
		} else if i%7 == 0 {
			if _, err := st.UpdateProgress(fx.user.ID, mv.ID, mv.RuntimeTicks/3, false); err != nil {
				t.Fatalf("resume movie: %v", err)
			}
		}
	}
	return fx
}

// ---------- hydration parity ----------

func assertHydrationParity(t *testing.T, label string, st *Store, userID string, items []*Item, wantStreams bool) {
	t.Helper()
	if len(items) == 0 {
		t.Fatalf("%s: no items to compare", label)
	}
	for _, it := range items {
		want, err := st.GetItem(it.ID, userID, wantStreams)
		if err != nil {
			t.Fatalf("%s: GetItem(%s): %v", label, it.ID, err)
		}
		if !reflect.DeepEqual(want.Streams, it.Streams) {
			t.Errorf("%s: %s streams mismatch: got %+v want %+v", label, it.Name, it.Streams, want.Streams)
		}
		if it.SeriesName != want.SeriesName {
			t.Errorf("%s: %s SeriesName = %q, want %q", label, it.Name, it.SeriesName, want.SeriesName)
		}
		if it.SeriesPrimaryTag != want.SeriesPrimaryTag {
			t.Errorf("%s: %s SeriesPrimaryTag = %q, want %q", label, it.Name, it.SeriesPrimaryTag, want.SeriesPrimaryTag)
		}
		if it.SeasonName != want.SeasonName {
			t.Errorf("%s: %s SeasonName = %q, want %q", label, it.Name, it.SeasonName, want.SeasonName)
		}
		if it.ChildCount != want.ChildCount {
			t.Errorf("%s: %s ChildCount = %d, want %d", label, it.Name, it.ChildCount, want.ChildCount)
		}
		if (it.UserData == nil) != (want.UserData == nil) {
			t.Fatalf("%s: %s UserData presence mismatch: got %+v want %+v", label, it.Name, it.UserData, want.UserData)
		}
		if it.UserData == nil {
			continue
		}
		got, exp := it.UserData, want.UserData
		if got.UnplayedItemCount != exp.UnplayedItemCount {
			t.Errorf("%s: %s UnplayedItemCount = %d, want %d", label, it.Name, got.UnplayedItemCount, exp.UnplayedItemCount)
		}
		if got.Played != exp.Played {
			t.Errorf("%s: %s Played = %v, want %v", label, it.Name, got.Played, exp.Played)
		}
		if got.PlayedPercentage != exp.PlayedPercentage {
			t.Errorf("%s: %s PlayedPercentage = %v, want %v", label, it.Name, got.PlayedPercentage, exp.PlayedPercentage)
		}
		if got.IsFavorite != exp.IsFavorite {
			t.Errorf("%s: %s IsFavorite = %v, want %v", label, it.Name, got.IsFavorite, exp.IsFavorite)
		}
		if got.PositionTicks != exp.PositionTicks {
			t.Errorf("%s: %s PositionTicks = %d, want %d", label, it.Name, got.PositionTicks, exp.PositionTicks)
		}
		if got.PlayCount != exp.PlayCount {
			t.Errorf("%s: %s PlayCount = %d, want %d", label, it.Name, got.PlayCount, exp.PlayCount)
		}
		if got.HideFromResume != exp.HideFromResume {
			t.Errorf("%s: %s HideFromResume = %v, want %v", label, it.Name, got.HideFromResume, exp.HideFromResume)
		}
		if got.LastPlayedAt != exp.LastPlayedAt {
			t.Errorf("%s: %s LastPlayedAt = %d, want %d", label, it.Name, got.LastPlayedAt, exp.LastPlayedAt)
		}
	}
}

func TestBatchedHydrationParity(t *testing.T) {
	fx := newPerfFixture(t)
	st, uid := fx.st, fx.user.ID

	cases := []struct {
		label    string
		filter   ItemFilter
		expected int
	}{
		{"query-episodes", ItemFilter{UserID: uid, IncludeKinds: []string{"Episode"}, IncludeStreams: true, IncludeSeriesInfo: true, Limit: 500}, perfSeriesCount * perfSeasonPerSeries * perfEpisodePerSeason},
		{"query-seasons", ItemFilter{UserID: uid, IncludeKinds: []string{"Season"}, IncludeSeriesInfo: true, Limit: 500}, perfSeriesCount * perfSeasonPerSeries},
		{"query-series", ItemFilter{UserID: uid, IncludeKinds: []string{"Series"}, Limit: 500}, perfSeriesCount},
		{"query-movies", ItemFilter{UserID: uid, IncludeKinds: []string{"Movie"}, IncludeStreams: true, Limit: 500}, perfMovieCount},
	}
	for _, c := range cases {
		items, total, err := st.QueryItems(c.filter)
		if err != nil {
			t.Fatalf("%s: %v", c.label, err)
		}
		if len(items) != c.expected || total != c.expected {
			t.Fatalf("%s: got %d items (total %d), want %d", c.label, len(items), total, c.expected)
		}
		assertHydrationParity(t, c.label, st, uid, items, c.filter.IncludeStreams)
	}

	// Streams must actually have been batched in, not silently dropped.
	eps, _, err := st.QueryItems(ItemFilter{UserID: uid, IncludeKinds: []string{"Episode"}, IncludeStreams: true, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	withStreams := 0
	for _, it := range eps {
		if len(it.Streams) > 0 {
			withStreams++
		}
	}
	if withStreams != 6*perfSeasonPerSeries*perfEpisodePerSeason {
		t.Fatalf("expected streams on %d episodes, got %d", 6*perfSeasonPerSeries*perfEpisodePerSeason, withStreams)
	}

	latest, err := st.LatestItems(uid, "", nil, nil, 0, false, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(latest) != 100 {
		t.Fatalf("LatestItems returned %d, want 100", len(latest))
	}
	assertHydrationParity(t, "latest", st, uid, latest, false)

	resume, total, err := st.ResumeItems(uid, "", nil, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(resume) != perfSeriesCount+len(fx.movies)/7 && total != len(resume) {
		t.Fatalf("ResumeItems len=%d total=%d", len(resume), total)
	}
	assertHydrationParity(t, "resume", st, uid, resume, false)

	nextUp, nextTotal, err := st.NextUpItems(uid, "", "", nil, 100, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(nextUp) != perfSeriesCount || nextTotal != len(nextUp) {
		t.Fatalf("NextUpItems len=%d total=%d, want %d", len(nextUp), nextTotal, perfSeriesCount)
	}
	assertHydrationParity(t, "nextup", st, uid, nextUp, false)

	// Collection + playlist cover the >400 item chunking path.
	allIDs := make([]string, 0, len(fx.allItems()))
	for _, it := range fx.allItems() {
		allIDs = append(allIDs, it.ID)
	}
	col, err := st.CreateCollection("Perf Everything", "all items", allIDs)
	if err != nil {
		t.Fatal(err)
	}
	colItems, err := st.GetCollectionItems(col.ID, uid)
	if err != nil {
		t.Fatal(err)
	}
	if len(colItems) != len(allIDs) {
		t.Fatalf("collection hydration returned %d items, want %d", len(colItems), len(allIDs))
	}
	assertHydrationParity(t, "collection", st, uid, colItems, false)

	mediaIDs := make([]string, 0, len(fx.episodes)+len(fx.movies))
	for _, it := range fx.episodes {
		mediaIDs = append(mediaIDs, it.ID)
	}
	for _, it := range fx.movies {
		mediaIDs = append(mediaIDs, it.ID)
	}
	pl, err := st.CreatePlaylist(uid, "Perf Playlist", mediaIDs)
	if err != nil {
		t.Fatal(err)
	}
	plItems, err := st.GetPlaylistItems(pl.ID, uid)
	if err != nil {
		t.Fatal(err)
	}
	if len(plItems) != len(mediaIDs) {
		t.Fatalf("playlist hydration returned %d items, want %d", len(plItems), len(mediaIDs))
	}
	assertHydrationParity(t, "playlist", st, uid, plItems, false)
}

// countingConnector instruments query/exec counts without touching production code.
type countingConnector struct {
	dsn string
	n   *int64
}

func (c countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := (&sqlite.Driver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, n: c.n}, nil
}

func (c countingConnector) Driver() driver.Driver { return &sqlite.Driver{} }

type countingConn struct {
	driver.Conn
	n *int64
}

func (c *countingConn) Prepare(query string) (driver.Stmt, error) {
	atomic.AddInt64(c.n, 1)
	return c.Conn.Prepare(query)
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	atomic.AddInt64(c.n, 1)
	if pc, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return pc.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	atomic.AddInt64(c.n, 1)
	if qc, ok := c.Conn.(driver.QueryerContext); ok {
		return qc.QueryContext(ctx, query, args)
	}
	stmt, err := c.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	return stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	atomic.AddInt64(c.n, 1)
	if ec, ok := c.Conn.(driver.ExecerContext); ok {
		return ec.ExecContext(ctx, query, args)
	}
	return nil, driver.ErrSkip
}

func TestHydrationQueryCountIsConstant(t *testing.T) {
	fx := newPerfFixture(t)

	var count int64
	instrumented := sql.OpenDB(countingConnector{dsn: fx.path, n: &count})
	instrumented.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = instrumented.Close() })
	st := &Store{db: instrumented}

	filter := ItemFilter{UserID: fx.user.ID, IncludeStreams: true, IncludeSeriesInfo: true}

	// One item: streams + parents + userdata + series & season rollups.
	atomic.StoreInt64(&count, 0)
	st.hydrateItems([]*Item{mustGetItem(t, fx.st, fx.episodes[0].ID)}, filter)
	single := atomic.LoadInt64(&count)

	// 400 items: same query count, because every step is batched and chunked.
	page := make([]*Item, 0, 400)
	for _, it := range fx.episodes {
		page = append(page, mustGetItem(t, fx.st, it.ID))
	}
	for _, it := range fx.movies {
		if len(page) >= 400 {
			break
		}
		page = append(page, mustGetItem(t, fx.st, it.ID))
	}
	if len(page) < 400 {
		t.Fatalf("page only has %d items", len(page))
	}
	atomic.StoreInt64(&count, 0)
	st.hydrateItems(page, filter)
	many := atomic.LoadInt64(&count)

	if single == 0 {
		t.Fatal("instrumented connection observed no queries")
	}
	if many != single {
		t.Fatalf("hydration queries grew with page size: 1 item = %d queries, %d items = %d queries", single, len(page), many)
	}
	if single > 8 {
		t.Fatalf("hydration issued %d queries for one page, expected a small constant", single)
	}
}

func mustGetItem(t *testing.T, st *Store, id string) *Item {
	t.Helper()
	it, err := st.GetItem(id, "", false)
	if err != nil {
		t.Fatalf("GetItem(%s): %v", id, err)
	}
	return it
}

// ---------- query plans ----------

func explainPlan(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("explain: %v\nquery: %s", err, query)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		if err := rows.Scan(&id, &parent, &notUsed, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		out = append(out, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("plan rows: %v", err)
	}
	return out
}

func planContains(plan []string, want string) bool {
	return strings.Contains(strings.Join(plan, " | "), want)
}

func TestQueryPlansUseCompositeIndexes(t *testing.T) {
	fx := newPerfFixture(t)
	db := fx.st.db

	// LatestItems issues one of these per kind; it must walk idx_items_kind_updated
	// in order and never sort the whole kind set through a temp B-tree.
	latestQuery := selectItemCols + ` FROM items i WHERE i.library_id = ? AND i.kind = ? AND (i.parental_level <= ?) ORDER BY i.updated_at DESC, i.created_at DESC LIMIT ?`
	plan := explainPlan(t, db, latestQuery, fx.libID, "Series", 9, 16)
	if !planContains(plan, "idx_items_kind_updated") {
		t.Errorf("latest ordering does not use idx_items_kind_updated: %v", plan)
	}
	if planContains(plan, "TEMP B-TREE") {
		t.Errorf("latest ordering still needs a temp B-tree: %v", plan)
	}

	hidePlayed := selectItemCols + ` FROM items i WHERE i.kind = ? AND NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id AND ud.played = 1) ORDER BY i.updated_at DESC, i.created_at DESC LIMIT ?`
	plan = explainPlan(t, db, hidePlayed, "Series", fx.user.ID, 16)
	if !planContains(plan, "idx_items_kind_updated") || planContains(plan, "TEMP B-TREE") {
		t.Errorf("latest+hideplayed plan regressed: %v", plan)
	}

	seriesRollup := `SELECT e.series_id, COUNT(*), COALESCE(SUM(CASE WHEN COALESCE(ud.played, 0) = 1 THEN 1 ELSE 0 END), 0)
		FROM items e LEFT JOIN user_data ud ON ud.item_id = e.id AND ud.user_id = ?
		WHERE e.kind = 'Episode' AND e.series_id IN (?, ?) GROUP BY e.series_id`
	plan = explainPlan(t, db, seriesRollup, fx.user.ID, fx.series[0].ID, fx.series[1].ID)
	if !planContains(plan, "idx_items_series") || planContains(plan, "SCAN items") {
		t.Errorf("series rollup plan regressed: %v", plan)
	}

	seasonRollup := `SELECT e.season_id, COUNT(*), COALESCE(SUM(CASE WHEN COALESCE(ud.played, 0) = 1 THEN 1 ELSE 0 END), 0)
		FROM items e LEFT JOIN user_data ud ON ud.item_id = e.id AND ud.user_id = ?
		WHERE e.kind = 'Episode' AND e.season_id IN (?, ?) GROUP BY e.season_id`
	plan = explainPlan(t, db, seasonRollup, fx.user.ID, fx.seasons[0].ID, fx.seasons[1].ID)
	if !planContains(plan, "idx_items_season_kind") {
		t.Errorf("season rollup does not use idx_items_season_kind: %v", plan)
	}

	// The favourite filter inside QueryItems is a correlated EXISTS, where SQLite
	// rightly prefers the (user_id, item_id) primary key. idx_user_data_fav serves
	// the favourites-first lookup, so guard that shape plus "never scan user_data".
	favoritesFirst := `SELECT item_id FROM user_data WHERE user_id = ? AND is_favorite = 1`
	plan = explainPlan(t, db, favoritesFirst, fx.user.ID)
	if !planContains(plan, "idx_user_data_fav") {
		t.Errorf("favourites-first lookup does not use idx_user_data_fav: %v", plan)
	}
	favoritesCorrelated := `SELECT 1 FROM items i WHERE EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id AND ud.is_favorite = 1) AND i.kind = ? ORDER BY i.sort_name ASC LIMIT ?`
	plan = explainPlan(t, db, favoritesCorrelated, fx.user.ID, "Movie", 10)
	if planContains(plan, "SCAN user_data") {
		t.Errorf("favourite filter scans user_data: %v", plan)
	}

	// The parental ceiling is a SQL predicate; whatever index the planner picks,
	// it must never fall back to a full table scan (the old Go-side filter ran the
	// whole catalog through RAM before paginating).
	parentalOnly := `SELECT id FROM items i WHERE i.parental_level <= ? ORDER BY i.sort_name ASC LIMIT ? OFFSET ?`
	plan = explainPlan(t, db, parentalOnly, 7, 10, 0)
	if !planContains(plan, "idx_items_parental") {
		t.Errorf("parental predicate does not use idx_items_parental: %v", plan)
	}
	parental := `SELECT id FROM items i WHERE i.parental_level <= ? AND i.kind = ? ORDER BY i.sort_name ASC LIMIT ? OFFSET ?`
	plan = explainPlan(t, db, parental, 7, "Movie", 10, 0)
	if planContains(plan, "SCAN items") {
		t.Errorf("parental filter still scans the table: %v", plan)
	}
}

// ---------- parental level backfill ----------

func TestParentalLevelBackfillAndFilter(t *testing.T) {
	fx := newPerfFixture(t)
	st := fx.st

	legacyID := DeterministicID("movie:Perf/Legacy Rated")
	if err := st.UpsertItem(&Item{
		ID: legacyID, LibraryID: fx.libID, ParentID: fx.libID, Kind: "Movie",
		Name: "Legacy Rated", OfficialRating: "",
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate a row written before parental_level existed.
	if _, err := st.db.Exec(`UPDATE items SET official_rating = 'R', parental_level = 0 WHERE id = ?`, legacyID); err != nil {
		t.Fatal(err)
	}
	if lvl := queryParentalLevel(t, st, legacyID); lvl != 0 {
		t.Fatalf("precondition failed: parental_level = %d, want 0", lvl)
	}
	if err := st.migrate(); err != nil {
		t.Fatalf("re-migrate: %v", err)
	}
	if lvl := queryParentalLevel(t, st, legacyID); lvl != RatingLevel("R") {
		t.Fatalf("backfill left parental_level = %d, want %d", lvl, RatingLevel("R"))
	}

	// The guarded movie must be invisible under a PG-13 ceiling, but the count and
	// the page must both come from SQL.
	wantTotal := 0
	for _, it := range fx.movies {
		lvl := RatingLevel(it.OfficialRating)
		if lvl == 0 || lvl <= 7 {
			wantTotal++
		}
	}
	if lvl := RatingLevel("R"); lvl <= 7 {
		t.Fatalf("test assumption broken: R is not above PG-13")
	}

	all, total, err := st.QueryItems(ItemFilter{IncludeKinds: []string{"Movie"}, MaxParentalRating: 7, Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	if total != wantTotal || len(all) != wantTotal {
		t.Fatalf("parental total = %d (len %d), want %d", total, len(all), wantTotal)
	}
	for _, it := range all {
		if lvl := RatingLevel(it.OfficialRating); lvl > 7 {
			t.Fatalf("%s leaked through a PG-13 ceiling (level %d)", it.Name, lvl)
		}
	}
	for _, it := range all {
		if it.ID == legacyID {
			t.Fatalf("R-rated legacy row leaked through a PG-13 ceiling")
		}
	}

	page, pageTotal, err := st.QueryItems(ItemFilter{IncludeKinds: []string{"Movie"}, MaxParentalRating: 7, Limit: 5, StartIndex: 5})
	if err != nil {
		t.Fatal(err)
	}
	if pageTotal != total {
		t.Fatalf("paginated total = %d, want %d", pageTotal, total)
	}
	if len(page) != 5 {
		t.Fatalf("page length = %d, want 5", len(page))
	}
	for i, it := range page {
		if it.ID != all[i+5].ID {
			t.Fatalf("page[%d] = %s, want %s", i, it.ID, all[i+5].ID)
		}
	}
}

func queryParentalLevel(t *testing.T, st *Store, id string) int {
	t.Helper()
	var lvl int
	if err := st.db.QueryRow(`SELECT parental_level FROM items WHERE id = ?`, id).Scan(&lvl); err != nil {
		t.Fatalf("read parental_level: %v", err)
	}
	return lvl
}

// ---------- filter / sort parity ----------

func queryIDs(t *testing.T, st *Store, f ItemFilter) ([]string, int) {
	t.Helper()
	items, total, err := st.QueryItems(f)
	if err != nil {
		t.Fatalf("QueryItems: %v", err)
	}
	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids, total
}

func TestFilterParityAdditions(t *testing.T) {
	fx := newPerfFixture(t)
	st := fx.st

	// ExcludeKinds
	ids, total := queryIDs(t, st, ItemFilter{ExcludeKinds: []string{"Episode", "Season"}, Limit: 500})
	if total != perfSeriesCount+perfMovieCount || len(ids) != total {
		t.Fatalf("ExcludeKinds total = %d (len %d), want %d", total, len(ids), perfSeriesCount+perfMovieCount)
	}
	episodeIDs := make(map[string]bool, len(fx.episodes))
	for _, ep := range fx.episodes {
		episodeIDs[ep.ID] = true
	}
	seasonIDs := make(map[string]bool, len(fx.seasons))
	for _, sea := range fx.seasons {
		seasonIDs[sea.ID] = true
	}
	for _, id := range ids {
		if episodeIDs[id] || seasonIDs[id] {
			t.Fatalf("ExcludeKinds leaked episode/season %s", id)
		}
	}

	// ExcludeIDs
	excluded := []string{fx.movies[0].ID, fx.movies[1].ID}
	_, baseTotal := queryIDs(t, st, ItemFilter{IncludeKinds: []string{"Movie"}, Limit: 500})
	_, excludedTotal := queryIDs(t, st, ItemFilter{IncludeKinds: []string{"Movie"}, ExcludeIDs: excluded, Limit: 500})
	if excludedTotal != baseTotal-2 {
		t.Fatalf("ExcludeIDs total = %d, want %d", excludedTotal, baseTotal-2)
	}

	// Multi-genre (ANY of) is combined with the legacy single value.
	wantDramaOrComedy := 0
	for _, it := range fx.allItems() {
		for _, g := range it.Genres {
			if strings.EqualFold(g, "Drama") || strings.EqualFold(g, "Comedy") {
				wantDramaOrComedy++
				break
			}
		}
	}
	_, gotGenres := queryIDs(t, st, ItemFilter{Genres: []string{"Drama", "Comedy"}, Limit: 500})
	if gotGenres != wantDramaOrComedy {
		t.Fatalf("multi-genre total = %d, want %d", gotGenres, wantDramaOrComedy)
	}
	_, legacyGenre := queryIDs(t, st, ItemFilter{Genre: "Drama", Limit: 500})
	_, bothGenre := queryIDs(t, st, ItemFilter{Genre: "Drama", Genres: []string{"Drama", "Comedy"}, Limit: 500})
	if bothGenre != gotGenres || legacyGenre > bothGenre {
		t.Fatalf("legacy+multi genre combine mismatch: legacy=%d multi=%d both=%d", legacyGenre, gotGenres, bothGenre)
	}

	// Multi-studio, multi-tag.
	_, studios := queryIDs(t, st, ItemFilter{Studios: []string{"Studio A", "Studio C"}, Limit: 500})
	wantStudios := 0
	for _, it := range fx.allItems() {
		for _, s := range it.Studios {
			if s == "Studio A" || s == "Studio C" {
				wantStudios++
				break
			}
		}
	}
	if studios != wantStudios {
		t.Fatalf("multi-studio total = %d, want %d", studios, wantStudios)
	}
	_, tags := queryIDs(t, st, ItemFilter{Tags: []string{"rewatch", "classic"}, Limit: 500})
	wantTags := 0
	for _, it := range fx.allItems() {
		for _, tg := range it.Tags {
			if tg == "rewatch" || tg == "classic" {
				wantTags++
				break
			}
		}
	}
	if tags != wantTags {
		t.Fatalf("multi-tag total = %d, want %d", tags, wantTags)
	}

	// Multi official rating is upper-cased on both sides.
	_, ratings := queryIDs(t, st, ItemFilter{OfficialRatings: []string{"r", "pg-13"}, Limit: 500})
	wantRatings := 0
	for _, it := range fx.allItems() {
		switch strings.ToUpper(it.OfficialRating) {
		case "R", "PG-13":
			wantRatings++
		}
	}
	if ratings != wantRatings {
		t.Fatalf("multi-officialrating total = %d, want %d", ratings, wantRatings)
	}

	// SkipTotalCount reports len(items) and skips the COUNT(*) scan.
	_, skipped := queryIDs(t, st, ItemFilter{Limit: 10, SkipTotalCount: true})
	if skipped != 10 {
		t.Fatalf("SkipTotalCount total = %d, want 10", skipped)
	}
}

func TestSortByParityAdditions(t *testing.T) {
	fx := newPerfFixture(t)
	st := fx.st

	ordered := []*Item{fx.movies[0], fx.movies[1], fx.movies[2]}
	stamps := []int64{1000, 3000, 2000}
	for i, it := range ordered {
		if _, err := st.db.Exec(`UPDATE items SET updated_at = ? WHERE id = ?`, stamps[i], it.ID); err != nil {
			t.Fatal(err)
		}
	}
	others := allExcept(t, fx.movies, ordered)
	sortThree := func(order string) []string {
		ids, _ := queryIDs(t, st, ItemFilter{
			IncludeKinds: []string{"Movie"},
			ExcludeIDs:   others,
			SortBy:       "DateLastContentAdded",
			SortOrder:    order,
			Limit:        10,
		})
		return ids
	}
	if got := sortThree("Descending"); !reflect.DeepEqual(got, []string{ordered[1].ID, ordered[2].ID, ordered[0].ID}) {
		t.Fatalf("DateLastContentAdded DESC = %v", got)
	}
	if got := sortThree("Ascending"); !reflect.DeepEqual(got, []string{ordered[0].ID, ordered[2].ID, ordered[1].ID}) {
		t.Fatalf("DateLastContentAdded ASC = %v", got)
	}

	// OfficialRating sorts on the stored string, ascending.
	ratingIDs, _ := queryIDs(t, st, ItemFilter{IncludeKinds: []string{"Movie"}, SortBy: "OfficialRating", SortOrder: "Ascending", Limit: 500})
	if len(ratingIDs) != perfMovieCount {
		t.Fatalf("OfficialRating sort returned %d movies, want %d", len(ratingIDs), perfMovieCount)
	}
	prev := ""
	for _, id := range ratingIDs {
		it, err := st.GetItem(id, "", false)
		if err != nil {
			t.Fatal(err)
		}
		if it.OfficialRating < prev {
			t.Fatalf("OfficialRating ASC out of order at %q after %q", it.OfficialRating, prev)
		}
		prev = it.OfficialRating
	}

	// CriticRating sorts on the numeric rating column.
	criticIDs, _ := queryIDs(t, st, ItemFilter{IncludeKinds: []string{"Movie"}, SortBy: "CriticRating", SortOrder: "Descending", Limit: 500})
	prevRating := 1e9
	for _, id := range criticIDs {
		it, err := st.GetItem(id, "", false)
		if err != nil {
			t.Fatal(err)
		}
		if it.Rating > prevRating {
			t.Fatalf("CriticRating DESC out of order at %v after %v", it.Rating, prevRating)
		}
		prevRating = it.Rating
	}
}

// allExcept returns the IDs of pool that are not in keep.
func allExcept(t *testing.T, pool, keep []*Item) []string {
	t.Helper()
	keepSet := map[string]bool{}
	for _, it := range keep {
		keepSet[it.ID] = true
	}
	out := make([]string, 0, len(pool))
	for _, it := range pool {
		if !keepSet[it.ID] {
			out = append(out, it.ID)
		}
	}
	return out
}

// ---------- additive helpers ----------

func TestFindGenreByID(t *testing.T) {
	fx := newPerfFixture(t)
	st := fx.st

	genres, err := st.ListGenres("")
	if err != nil || len(genres) == 0 {
		t.Fatalf("ListGenres: %v %v", genres, err)
	}
	for _, g := range genres {
		want := DeterministicID("genre:" + strings.ToLower(g))
		if got := st.FindGenreByID(want); got != g {
			t.Fatalf("FindGenreByID(%s) = %q, want %q", want, got, g)
		}
		if got := st.FindGenreByID(strings.ToUpper(want)); got != g {
			t.Fatalf("FindGenreByID is not case-insensitive: %q", got)
		}
	}
	if got := st.FindGenreByID(DeterministicID("genre:does-not-exist")); got != "" {
		t.Fatalf("FindGenreByID(unknown) = %q, want empty", got)
	}
	if got := st.FindGenreByID(""); got != "" {
		t.Fatalf("FindGenreByID(\"\") = %q, want empty", got)
	}
}

func TestGetCountsIncludesBoxSets(t *testing.T) {
	fx := newPerfFixture(t)
	st := fx.st

	counts, err := st.GetCounts()
	if err != nil {
		t.Fatal(err)
	}
	if counts.MovieCount != perfMovieCount || counts.SeriesCount != perfSeriesCount ||
		counts.SeasonCount != perfSeriesCount*perfSeasonPerSeries ||
		counts.EpisodeCount != perfSeriesCount*perfSeasonPerSeries*perfEpisodePerSeason {
		t.Fatalf("unexpected counts: %+v", counts)
	}
	if counts.BoxSetCount != 0 {
		t.Fatalf("BoxSetCount = %d, want 0", counts.BoxSetCount)
	}
	if _, err := st.CreateCollection("First Set", "", []string{fx.movies[0].ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCollection("Second Set", "", []string{fx.movies[1].ID}); err != nil {
		t.Fatal(err)
	}
	counts, err = st.GetCounts()
	if err != nil {
		t.Fatal(err)
	}
	if counts.BoxSetCount != 2 {
		t.Fatalf("BoxSetCount = %d, want 2", counts.BoxSetCount)
	}
}

func TestUpdateUserData(t *testing.T) {
	fx := newPerfFixture(t)
	st, uid := fx.st, fx.user.ID
	movie := fx.movies[2]

	if _, err := st.UpdateUserData(uid, DeterministicID("movie:missing"), nil, nil, nil, nil, nil); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for missing item, got %v", err)
	}

	pos, played, fav, pc, last := int64(1234), false, true, 2, int64(99)
	ud, err := st.UpdateUserData(uid, movie.ID, &pos, &played, &fav, &pc, &last)
	if err != nil {
		t.Fatal(err)
	}
	if ud.PositionTicks != pos || ud.IsFavorite != true || ud.PlayCount != 2 || ud.LastPlayedAt != 99 || ud.Played {
		t.Fatalf("unexpected merged user data: %+v", ud)
	}

	// Partial update keeps the other fields.
	unfav := false
	ud, err = st.UpdateUserData(uid, movie.ID, nil, nil, &unfav, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ud.IsFavorite || ud.PositionTicks != pos || ud.PlayCount != 2 || ud.LastPlayedAt != 99 {
		t.Fatalf("partial update clobbered fields: %+v", ud)
	}

	// hide_from_resume survives an update.
	if err := st.SetHideFromResume(uid, movie.ID, true); err != nil {
		t.Fatal(err)
	}
	newPos := int64(4321)
	ud, err = st.UpdateUserData(uid, movie.ID, &newPos, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ud.HideFromResume {
		t.Fatalf("hide_from_resume was lost: %+v", ud)
	}
	if ud.PositionTicks != newPos {
		t.Fatalf("position not updated: %+v", ud)
	}
}

// ---------- playlists ----------

func newSmallPlaylist(t *testing.T, st *Store, uid string, inOrder []string) *Playlist {
	t.Helper()
	pl, err := st.CreatePlaylist(uid, "Reorder Me", inOrder)
	if err != nil {
		t.Fatal(err)
	}
	return pl
}

// fx5IDs is a stable set of deterministic IDs reused by playlist tests.
var fx5IDs = []string{
	DeterministicID("movie:Playlist/A"),
	DeterministicID("movie:Playlist/B"),
	DeterministicID("movie:Playlist/C"),
	DeterministicID("movie:Playlist/D"),
	DeterministicID("movie:Playlist/E"),
}

func seedPlaylistItems(t *testing.T, fx *perfFixture) []string {
	t.Helper()
	libID := fx.libID
	for i, id := range fx5IDs {
		if err := fx.st.UpsertItem(&Item{
			ID: id, LibraryID: libID, ParentID: libID, Kind: "Movie",
			Name: fmt.Sprintf("Playlist Movie %c", 'A'+i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	return fx5IDs
}

func playlistOrder(t *testing.T, st *Store, plID string) []string {
	t.Helper()
	items, err := st.GetPlaylistItems(plID, "")
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func TestUpdatePlaylist(t *testing.T) {
	fx := newPerfFixture(t)
	st := fx.st
	ids := seedPlaylistItems(t, fx)

	pl, err := st.CreatePlaylist(fx.user.ID, "Original", ids[:2])
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateUser("perf-other", "perf-pass-2", false, "auto")
	if err != nil {
		t.Fatal(err)
	}
	admin, err := st.CreateUser("perf-admin", "perf-pass-3", true, "auto")
	if err != nil {
		t.Fatal(err)
	}

	if err := st.UpdatePlaylist(other.ID, pl.ID, "Hijacked", "", false); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden for a foreign playlist, got %v", err)
	}
	if err := st.UpdatePlaylist(fx.user.ID, pl.ID, "  Renamed  ", "  New overview  ", false); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetPlaylist(pl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Renamed" || got.Overview != "New overview" {
		t.Fatalf("update did not apply: %+v", got)
	}

	// An empty name leaves the current name in place but still updates the overview.
	if err := st.UpdatePlaylist(fx.user.ID, pl.ID, "   ", "Only overview", false); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetPlaylist(pl.ID)
	if got.Name != "Renamed" || got.Overview != "Only overview" {
		t.Fatalf("empty-name update misbehaved: %+v", got)
	}

	// Admins may edit any playlist.
	if err := st.UpdatePlaylist(admin.ID, pl.ID, "Admin Edit", "", true); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetPlaylist(pl.ID)
	if got.Name != "Admin Edit" {
		t.Fatalf("admin update did not apply: %+v", got)
	}

	if err := st.UpdatePlaylist(fx.user.ID, DeterministicID("playlist:missing"), "x", "", false); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for a missing playlist, got %v", err)
	}
}

func TestMovePlaylistItem(t *testing.T) {
	fx := newPerfFixture(t)
	st := fx.st
	seedPlaylistItems(t, fx)
	// Stored order is deliberately reversed: E, D, C, B, A.
	ids := []string{fx5IDs[4], fx5IDs[3], fx5IDs[2], fx5IDs[1], fx5IDs[0]}
	pl := newSmallPlaylist(t, st, fx.user.ID, ids)

	other, err := st.CreateUser("perf-mover", "perf-pass-4", false, "auto")
	if err != nil {
		t.Fatal(err)
	}

	if initial := playlistOrder(t, st, pl.ID); !reflect.DeepEqual(initial, ids) {
		t.Fatalf("initial order = %v, want %v", initial, ids)
	}

	if err := st.MovePlaylistItem(other.ID, pl.ID, fx5IDs[0], 0, false); err != ErrForbidden {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
	if err := st.MovePlaylistItem(fx.user.ID, pl.ID, DeterministicID("movie:Playlist/missing"), 0, false); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for an absent entry, got %v", err)
	}

	// Forward: A (last) to index 1.
	if err := st.MovePlaylistItem(fx.user.ID, pl.ID, fx5IDs[0], 1, false); err != nil {
		t.Fatal(err)
	}
	want := []string{fx5IDs[4], fx5IDs[0], fx5IDs[3], fx5IDs[2], fx5IDs[1]}
	if got := playlistOrder(t, st, pl.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("forward move = %v, want %v", got, want)
	}

	// Backward: A back to the front.
	if err := st.MovePlaylistItem(fx.user.ID, pl.ID, fx5IDs[0], 0, false); err != nil {
		t.Fatal(err)
	}
	want = []string{fx5IDs[0], fx5IDs[4], fx5IDs[3], fx5IDs[2], fx5IDs[1]}
	if got := playlistOrder(t, st, pl.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("backward move = %v, want %v", got, want)
	}

	// Clamp high.
	if err := st.MovePlaylistItem(fx.user.ID, pl.ID, fx5IDs[0], 99, false); err != nil {
		t.Fatal(err)
	}
	want = []string{fx5IDs[4], fx5IDs[3], fx5IDs[2], fx5IDs[1], fx5IDs[0]}
	if got := playlistOrder(t, st, pl.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("clamped high move = %v, want %v", got, want)
	}

	// Clamp low (admin path).
	admin, err := st.CreateUser("perf-move-admin", "perf-pass-5", true, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MovePlaylistItem(admin.ID, pl.ID, fx5IDs[0], -5, true); err != nil {
		t.Fatal(err)
	}
	want = []string{fx5IDs[0], fx5IDs[4], fx5IDs[3], fx5IDs[2], fx5IDs[1]}
	if got := playlistOrder(t, st, pl.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("clamped low move = %v, want %v", got, want)
	}

	// Positions are rewritten as a dense 1..N sequence.
	rows, err := st.db.Query(`SELECT position FROM playlist_items WHERE playlist_id = ? ORDER BY position ASC`, pl.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	pos := 0
	for rows.Next() {
		var p int
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		pos++
		if p != pos {
			t.Fatalf("position %d is %d, want %d", pos, p, pos)
		}
	}
}

// ---------- snapshot ----------

func TestSnapshotGzipBytes(t *testing.T) {
	fx := newPerfFixture(t)

	raw, err := fx.st.SnapshotGzipBytes()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer zr.Close()
	header := make([]byte, 16)
	if _, err := io.ReadFull(zr, header); err != nil {
		t.Fatalf("read header: %v", err)
	}
	if string(header) != "SQLite format 3\x00" {
		t.Fatalf("snapshot header = %q", string(header))
	}
	rest, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("read rest: %v", err)
	}
	if len(rest) < 4096 {
		t.Fatalf("snapshot body is only %d bytes", len(rest))
	}
}

// ---------- migration on an existing database ----------

// TestLegacyDatabaseUpgrade proves an existing database gains the new column,
// indexes and parental_level backfill simply by opening it with this binary.
func TestLegacyDatabaseUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	libID := DeterministicID("library:Legacy")
	_ = st.SyncLibraries([]Library{{ID: libID, Name: "Legacy", CollectionType: "movies", Prefix: "Legacy"}})
	legacy := &Item{ID: DeterministicID("movie:Legacy/Old"), LibraryID: libID, ParentID: libID, Kind: "Movie", Name: "Old", OfficialRating: "TV-MA"}
	if err := st.UpsertItem(legacy); err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		`DROP INDEX IF EXISTS idx_items_parental`,
		`DROP INDEX IF EXISTS idx_items_kind_updated`,
		`DROP INDEX IF EXISTS idx_items_season_kind`,
		`DROP INDEX IF EXISTS idx_items_kind_sort`,
		`DROP INDEX IF EXISTS idx_user_data_fav`,
		`DROP INDEX IF EXISTS idx_media_streams_type_item`,
		`ALTER TABLE items DROP COLUMN parental_level`,
	} {
		if _, err := st.db.Exec(ddl); err != nil {
			t.Fatalf("%s: %v", ddl, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen as if this were an older database being upgraded by the new binary.
	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen legacy db: %v", err)
	}
	defer st2.Close()
	var lvl int
	if err := st2.db.QueryRow(`SELECT parental_level FROM items WHERE id = ?`, legacy.ID).Scan(&lvl); err != nil {
		t.Fatalf("parental_level column missing after upgrade: %v", err)
	}
	if lvl != RatingLevel("TV-MA") {
		t.Fatalf("backfilled level = %d, want %d", lvl, RatingLevel("TV-MA"))
	}
	var idx int
	if err := st2.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN ('idx_items_parental','idx_items_kind_updated','idx_items_season_kind','idx_items_kind_sort','idx_user_data_fav','idx_media_streams_type_item')`).Scan(&idx); err != nil {
		t.Fatal(err)
	}
	if idx != 6 {
		t.Fatalf("only %d/6 new indexes were created on upgrade", idx)
	}
	items, total, err := st2.QueryItems(ItemFilter{MaxParentalRating: 3, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 || len(items) != 0 {
		t.Fatalf("TV-MA item leaked past a level-3 ceiling: %d/%d", len(items), total)
	}
}
