package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Library represents a top-level media folder (Anime, Shows, Movies).
type Library struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	CollectionType string `json:"collection_type"` // "tvshows" | "movies"
	Prefix         string `json:"prefix"`
	IsAnime        bool   `json:"is_anime"`
	Etag           string `json:"etag"`
}

// Item represents a Series, Season, Episode, or Movie in SQLite.
type Item struct {
	ID               string            `json:"id"`
	LibraryID        string            `json:"library_id"`
	ParentID         string            `json:"parent_id"`
	SeriesID         string            `json:"series_id"`
	SeasonID         string            `json:"season_id"`
	Kind             string            `json:"kind"` // Series | Season | Episode | Movie
	Name             string            `json:"name"`
	SortName         string            `json:"sort_name"`
	OriginalTitle    string            `json:"original_title"`
	RelPath          string            `json:"rel_path"`
	SizeBytes        int64             `json:"size_bytes"`
	MtimeUnix        int64             `json:"mtime_unix"`
	Year             int               `json:"year"`
	SeasonNum        int               `json:"season_num"`
	EpisodeNum       int               `json:"episode_num"`
	EpisodeEndNum    int               `json:"episode_end_num"`
	Overview         string            `json:"overview"`
	Tagline          string            `json:"tagline"`
	Genres           []string          `json:"genres"`
	Studios          []string          `json:"studios"`
	Tags             []string          `json:"tags"`
	Rating           float64           `json:"rating"`
	OfficialRating   string            `json:"official_rating"`
	Status           string            `json:"status"`
	PremiereDate     string            `json:"premiere_date"`
	ProviderIDs      map[string]string `json:"provider_ids"`
	RuntimeTicks     int64             `json:"runtime_ticks"`
	Container        string            `json:"container"`
	Probed           bool              `json:"probed"`
	MetadataFetched  bool              `json:"metadata_fetched"`
	PrimaryImageTag  string            `json:"primary_image_tag"`
	BackdropImageTag string            `json:"backdrop_image_tag"`
	ThumbImageTag    string            `json:"thumb_image_tag"`
	LogoImageTag     string            `json:"logo_image_tag"`
	PrimaryBlurHash  string            `json:"primary_blurhash"`
	BackdropBlurHash string            `json:"backdrop_blurhash"`
	ThumbURL         string            `json:"thumb_url"`
	Chapters         []Chapter         `json:"chapters"`
	Segments         []MediaSegment    `json:"segments"`
	SegmentsFetched  bool              `json:"segments_fetched"`
	People           []Person          `json:"people"`
	Versions         []MediaVersion    `json:"versions"`
	CreatedAt        int64             `json:"created_at"`
	UpdatedAt        int64             `json:"updated_at"`

	// Image dimensions are captured at cache time from the same DecodeConfig the
	// BlurHash reads; 0 means unknown (legacy caches predating the column), and
	// the DTO omits Height/Width while the stored value is 0.
	PrimaryImageWidth   int `json:"primary_image_width"`
	PrimaryImageHeight  int `json:"primary_image_height"`
	BackdropImageWidth  int `json:"backdrop_image_width"`
	BackdropImageHeight int `json:"backdrop_image_height"`

	// Hydrated fields (not stored directly in items table)
	SeriesName       string        `json:"series_name,omitempty"`
	SeasonName       string        `json:"season_name,omitempty"`
	SeriesPrimaryTag string        `json:"series_primary_tag,omitempty"`
	ChildCount       int           `json:"child_count,omitempty"`
	Streams          []MediaStream `json:"streams,omitempty"`
	UserData         *UserData     `json:"user_data,omitempty"`
}

// MediaStream describes an embedded MKV/MP4 stream or external sidecar subtitle.
type MediaStream struct {
	ItemID          string  `json:"item_id"`
	StreamIndex     int     `json:"stream_index"`
	StreamType      string  `json:"stream_type"` // Video | Audio | Subtitle
	Codec           string  `json:"codec"`
	Language        string  `json:"language"`
	Title           string  `json:"title"`
	DisplayTitle    string  `json:"display_title"`
	Width           int     `json:"width"`
	Height          int     `json:"height"`
	BitDepth        int     `json:"bit_depth"`
	FrameRate       float64 `json:"frame_rate"`
	VideoRange      string  `json:"video_range"`      // SDR | HDR
	VideoRangeType  string  `json:"video_range_type"` // SDR | HDR10 | HLG | DOVI | DOVIWithHDR10
	Channels        int     `json:"channels"`
	ChannelLayout   string  `json:"channel_layout"` // mono | stereo | 5.1 | 7.1
	SampleRate      int     `json:"sample_rate"`
	IsDefault       bool    `json:"is_default"`
	IsForced        bool    `json:"is_forced"`
	HearingImpaired bool    `json:"hearing_impaired"`
	IsExternal      bool    `json:"is_external"`
	ExternalRelPath string  `json:"external_rel_path"`
}

// UserData tracks isolated per-user watch progress, played state, and favorites.
type UserData struct {
	UserID            string   `json:"user_id"`
	ItemID            string   `json:"item_id"`
	PositionTicks     int64    `json:"position_ticks"`
	Played            bool     `json:"played"`
	PlayCount         int      `json:"play_count"`
	IsFavorite        bool     `json:"is_favorite"`
	Likes             *bool    `json:"likes,omitempty"`
	Rating            *float64 `json:"rating,omitempty"`
	HideFromResume    bool     `json:"hide_from_resume"`
	LastPlayedAt      int64    `json:"last_played_at"`
	UnplayedItemCount int      `json:"unplayed_item_count"`
	PlayedPercentage  float64  `json:"played_percentage"`
}

// ItemFilter filters queries for /Users/{uid}/Items and /Items with full Jellyfin filter-bar parity.
type ItemFilter struct {
	UserID            string
	ParentID          string
	LibraryID         string
	SeriesID          string
	SeasonID          string
	IncludeKinds      []string
	ExcludeKinds      []string
	IncludeIDs        []string
	ExcludeIDs        []string
	Recursive         bool
	SearchTerm        string
	Genre             string
	Genres            []string
	Tag               string
	Tags              []string
	Person            string
	Studio            string
	Studios           []string
	NameStartsWith    string
	NameLessThan      string
	Years             []int
	MinRating         float64
	OfficialRating    string
	OfficialRatings   []string
	IsFavorite        *bool
	IsPlayed          *bool
	IsUnplayed        *bool
	IsResumable       *bool
	Is4K              *bool
	IsHD              *bool
	HasSubtitles      *bool
	HasOverview       *bool
	HasOfficialRating *bool
	// HasParentalRating is dual-semantics (official 10.10.7 probes Q2/Q4):
	// standalone it filters on INHERITED presence (parental_level, which
	// already encodes own-wins with ancestor fallback); when PostFilterActive
	// is set it filters on DIRECT presence (official_rating) instead.
	HasParentalRating *bool
	// PostFilterActive mirrors official Folder.RequiresPostFiltering: the
	// handler sets it when any post-filter activator param is present in the
	// query (hasOfficialRating, hasSubtitles, hasTrailer, is3D, ...; isPlayed
	// only for includeItemTypes=Series exactly).
	PostFilterActive  bool
	HasImdbID         *bool
	HasTmdbID         *bool
	HasTvdbID         *bool
	AllowedLibraryIDs []string
	MaxParentalRating int
	SortBy            string
	SortOrder         string // "Ascending" | "Descending"
	StartIndex        int
	Limit             int
	SkipTotalCount    bool
	IncludeStreams    bool
	IncludeSeriesInfo bool
}

// FilterOptions populates /Items/Filters & /Items/Filters2.
type FilterOptions struct {
	Genres          []string `json:"Genres"`
	Tags            []string `json:"Tags"`
	OfficialRatings []string `json:"OfficialRatings"`
	Years           []int    `json:"Years"`
}

// Counts summarizes item counts for /Items/Counts and /admin.
type Counts struct {
	MovieCount   int `json:"MovieCount"`
	SeriesCount  int `json:"SeriesCount"`
	EpisodeCount int `json:"EpisodeCount"`
	SeasonCount  int `json:"SeasonCount"`
	BoxSetCount  int `json:"BoxSetCount"`
}

// SyncLibraries ensures configured libraries exist in SQLite and removes stale ones.
func (s *Store) SyncLibraries(libs []Library) error {
	keep := make(map[string]bool, len(libs))
	for _, lib := range libs {
		if lib.ID == "" {
			lib.ID = DeterministicID("library:" + lib.Prefix)
		}
		keep[lib.ID] = true
		_, err := s.db.Exec(`
			INSERT INTO libraries(id, name, collection_type, prefix, is_anime, etag)
			VALUES(?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				name = excluded.name,
				collection_type = excluded.collection_type,
				prefix = excluded.prefix,
				is_anime = excluded.is_anime`,
			lib.ID, lib.Name, lib.CollectionType, lib.Prefix, boolInt(lib.IsAnime), lib.Etag,
		)
		if err != nil {
			return err
		}
	}
	existing, err := s.ListLibraries()
	if err != nil {
		return err
	}
	for _, ex := range existing {
		if !keep[ex.ID] {
			if _, err := s.db.Exec(`DELETE FROM libraries WHERE id = ?`, ex.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// ListLibraries returns all configured libraries in stable order.
func (s *Store) ListLibraries() ([]Library, error) {
	rows, err := s.reader().Query(`SELECT id, name, collection_type, prefix, is_anime, etag FROM libraries ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Library
	for rows.Next() {
		var l Library
		var animeInt int
		if err := rows.Scan(&l.ID, &l.Name, &l.CollectionType, &l.Prefix, &animeInt, &l.Etag); err != nil {
			return nil, err
		}
		l.IsAnime = animeInt != 0
		out = append(out, l)
	}
	return out, rows.Err()
}

// GetLibrary returns a single library by ID.
func (s *Store) GetLibrary(id string) (*Library, error) {
	id = NormalizeID(id)
	var l Library
	var animeInt int
	err := s.reader().QueryRow(
		`SELECT id, name, collection_type, prefix, is_anime, etag FROM libraries WHERE id = ?`, id,
	).Scan(&l.ID, &l.Name, &l.CollectionType, &l.Prefix, &animeInt, &l.Etag)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	l.IsAnime = animeInt != 0
	return &l, nil
}

// UpsertItem inserts or updates an item while preserving created_at on updates.
func (s *Store) UpsertItem(it *Item) error {
	now := nowUnix()
	if it.CreatedAt == 0 {
		it.CreatedAt = now
	}
	it.UpdatedAt = now
	if it.SortName == "" {
		it.SortName = SortName(it.Name)
	}
	genresJSON, _ := json.Marshal(nonNilSlice(it.Genres))
	studiosJSON, _ := json.Marshal(nonNilSlice(it.Studios))
	tagsJSON, _ := json.Marshal(nonNilSlice(it.Tags))
	provJSON, _ := json.Marshal(nonNilMap(it.ProviderIDs))
	chaptersJSON, _ := json.Marshal(nonNilChapters(it.Chapters))
	segmentsJSON, _ := json.Marshal(nonNilSegments(it.Segments))
	peopleJSON, _ := json.Marshal(nonNilPeople(it.People))
	versionsJSON, _ := json.Marshal(nonNilVersions(it.Versions))

	// The row and its facet rows move together: a concurrent reader must never
	// see an item whose genres say Drama while item_genres still says Comedy.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// parental_level is own-wins with ancestor fallback, matching official
	// 10.10.7 InheritedParentalRatingValue (probe Q2): a Season/Episode with its
	// OWN official_rating keeps its own RatingLevel - even when lower than the
	// series' - and only an unrated child derives the level from its series row
	// (episodes and seasons both carry series_id; the nearest-ancestor nuance for
	// rated Seasons is unproven, so no season-link inheritance). The lookup stays
	// inside this single INSERT (no per-upsert round trip); a missing series row
	// falls back to 0 and propagation/backfill repairs it later, as today.
	if _, err := tx.Exec(`
		INSERT INTO items(
			id, library_id, parent_id, series_id, season_id, kind,
			name, sort_name, original_title, rel_path, size_bytes, mtime_unix,
			year, season_num, episode_num, episode_end_num,
			overview, tagline, genres_json, studios_json, tags_json, rating, official_rating,
			status, premiere_date, provider_ids_json, runtime_ticks, container,
			probed, metadata_fetched, primary_image_tag, backdrop_image_tag, thumb_image_tag, logo_image_tag,
			primary_blurhash, backdrop_blurhash,
			thumb_url, chapters_json, segments_json, segments_fetched, people_json, versions_json,
			primary_image_width, primary_image_height, backdrop_image_width, backdrop_image_height,
			parental_level, created_at, updated_at
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,CASE WHEN ? IN ('Season','Episode') AND ? = '' THEN
				COALESCE((SELECT p.parental_level FROM items p WHERE p.id = ?), 0)
			ELSE ?
			END,?,?)
		ON CONFLICT(id) DO UPDATE SET
			library_id = excluded.library_id,
			parent_id = excluded.parent_id,
			series_id = excluded.series_id,
			season_id = excluded.season_id,
			kind = excluded.kind,
			name = excluded.name,
			sort_name = excluded.sort_name,
			original_title = excluded.original_title,
			rel_path = excluded.rel_path,
			size_bytes = excluded.size_bytes,
			mtime_unix = excluded.mtime_unix,
			year = excluded.year,
			season_num = excluded.season_num,
			episode_num = excluded.episode_num,
			episode_end_num = excluded.episode_end_num,
			overview = excluded.overview,
			tagline = excluded.tagline,
			genres_json = excluded.genres_json,
			studios_json = excluded.studios_json,
			tags_json = excluded.tags_json,
			rating = excluded.rating,
			official_rating = excluded.official_rating,
			status = excluded.status,
			premiere_date = excluded.premiere_date,
			provider_ids_json = excluded.provider_ids_json,
			runtime_ticks = excluded.runtime_ticks,
			container = excluded.container,
			probed = excluded.probed,
			metadata_fetched = excluded.metadata_fetched,
			primary_image_tag = excluded.primary_image_tag,
			backdrop_image_tag = excluded.backdrop_image_tag,
			thumb_image_tag = excluded.thumb_image_tag,
			logo_image_tag = excluded.logo_image_tag,
			primary_blurhash = excluded.primary_blurhash,
			backdrop_blurhash = excluded.backdrop_blurhash,
			thumb_url = excluded.thumb_url,
			chapters_json = excluded.chapters_json,
			segments_json = excluded.segments_json,
			segments_fetched = excluded.segments_fetched,
			people_json = excluded.people_json,
			versions_json = excluded.versions_json,
			primary_image_width = excluded.primary_image_width,
			primary_image_height = excluded.primary_image_height,
			backdrop_image_width = excluded.backdrop_image_width,
			backdrop_image_height = excluded.backdrop_image_height,
			parental_level = excluded.parental_level,
			updated_at = excluded.updated_at`,
		it.ID, it.LibraryID, it.ParentID, it.SeriesID, it.SeasonID, it.Kind,
		it.Name, it.SortName, it.OriginalTitle, it.RelPath, it.SizeBytes, it.MtimeUnix,
		it.Year, it.SeasonNum, it.EpisodeNum, it.EpisodeEndNum,
		it.Overview, it.Tagline, string(genresJSON), string(studiosJSON), string(tagsJSON), it.Rating, it.OfficialRating,
		it.Status, it.PremiereDate, string(provJSON), it.RuntimeTicks, it.Container,
		boolInt(it.Probed), boolInt(it.MetadataFetched), it.PrimaryImageTag, it.BackdropImageTag, it.ThumbImageTag, it.LogoImageTag,
		it.PrimaryBlurHash, it.BackdropBlurHash,
		it.ThumbURL, string(chaptersJSON), string(segmentsJSON), boolInt(it.SegmentsFetched), string(peopleJSON), string(versionsJSON),
		it.PrimaryImageWidth, it.PrimaryImageHeight, it.BackdropImageWidth, it.BackdropImageHeight,
		it.Kind, it.OfficialRating, it.SeriesID, RatingLevel(it.OfficialRating), it.CreatedAt, it.UpdatedAt,
	); err != nil {
		return err
	}
	if err := syncItemFacetsTx(tx, it); err != nil {
		return err
	}
	return tx.Commit()
}

// ReplaceMediaStreams atomically replaces all streams for a playable item.
func (s *Store) ReplaceMediaStreams(itemID string, streams []MediaStream) error {
	itemID = NormalizeID(itemID)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM media_streams WHERE item_id = ?`, itemID); err != nil {
		return err
	}
	stmt, err := tx.Prepare(`
		INSERT INTO media_streams(
			item_id, stream_index, stream_type, codec, language, title, display_title,
			width, height, bit_depth, frame_rate, video_range, video_range_type,
			channels, channel_layout, sample_rate,
			is_default, is_forced, hearing_impaired, is_external, external_rel_path
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for i, ms := range streams {
		idx := ms.StreamIndex
		if idx == 0 && i > 0 {
			idx = i
		}
		if _, err := stmt.Exec(
			itemID, idx, ms.StreamType, ms.Codec, ms.Language, ms.Title, ms.DisplayTitle,
			ms.Width, ms.Height, ms.BitDepth, ms.FrameRate, ms.VideoRange, ms.VideoRangeType,
			ms.Channels, ms.ChannelLayout, ms.SampleRate,
			boolInt(ms.IsDefault), boolInt(ms.IsForced), boolInt(ms.HearingImpaired), boolInt(ms.IsExternal), ms.ExternalRelPath,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// GetMediaStreams returns ordered media streams for an item.
func (s *Store) GetMediaStreams(itemID string) ([]MediaStream, error) {
	rows, err := s.reader().Query(`
		SELECT item_id, stream_index, stream_type, codec, language, title, display_title,
		       width, height, bit_depth, frame_rate, video_range, video_range_type,
		       channels, channel_layout, sample_rate,
		       is_default, is_forced, hearing_impaired, is_external, external_rel_path
		FROM media_streams WHERE item_id = ? ORDER BY stream_index ASC`, NormalizeID(itemID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MediaStream
	for rows.Next() {
		var ms MediaStream
		var defInt, frcInt, hiInt, extInt int
		if err := rows.Scan(
			&ms.ItemID, &ms.StreamIndex, &ms.StreamType, &ms.Codec, &ms.Language, &ms.Title, &ms.DisplayTitle,
			&ms.Width, &ms.Height, &ms.BitDepth, &ms.FrameRate, &ms.VideoRange, &ms.VideoRangeType,
			&ms.Channels, &ms.ChannelLayout, &ms.SampleRate,
			&defInt, &frcInt, &hiInt, &extInt, &ms.ExternalRelPath,
		); err != nil {
			return nil, err
		}
		ms.IsDefault = defInt != 0
		ms.IsForced = frcInt != 0
		ms.HearingImpaired = hiInt != 0
		ms.IsExternal = extInt != 0
		out = append(out, ms)
	}
	return out, rows.Err()
}

// GetItem fetches a single item by ID, optionally hydrating user data and streams.
func (s *Store) GetItem(id, userID string, includeStreams bool) (*Item, error) {
	id = NormalizeID(id)
	row := s.reader().QueryRow(selectItemCols+` FROM items i WHERE i.id = ?`, id)
	it, err := scanItem(row)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if includeStreams {
		it.Streams, _ = s.GetMediaStreams(it.ID)
	}
	if it.Kind == "Episode" || it.Kind == "Season" {
		s.hydrateParentNames(it)
	}
	if it.Kind == "Series" || it.Kind == "Season" {
		it.ChildCount = s.countChildren(it.ID, it.Kind)
	}
	if userID != "" {
		ud, err := s.GetUserData(userID, it)
		if err == nil {
			it.UserData = ud
		}
	}
	return it, nil
}

// GetAncestors returns the Jellyfin breadcrumb chain for itemID (Parent -> ... -> Library).
func (s *Store) GetAncestors(itemID string) ([]*Item, *Library, error) {
	it, err := s.GetItem(itemID, "", false)
	if err != nil {
		return nil, nil, err
	}
	var chain []*Item
	if it.Kind == "Episode" && it.SeasonID != "" {
		if sea, err := s.GetItem(it.SeasonID, "", false); err == nil {
			chain = append(chain, sea)
		}
	}
	if (it.Kind == "Episode" || it.Kind == "Season") && it.SeriesID != "" {
		if ser, err := s.GetItem(it.SeriesID, "", false); err == nil {
			chain = append(chain, ser)
		}
	}
	lib, _ := s.GetLibrary(it.LibraryID)
	return chain, lib, nil
}

// ListItemsByLibrary returns a map of item ID -> Item for incremental scanner diffing.
func (s *Store) ListItemsByLibrary(libraryID string) (map[string]*Item, error) {
	rows, err := s.reader().Query(selectItemCols+` FROM items i WHERE i.library_id = ?`, NormalizeID(libraryID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]*Item)
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out[it.ID] = it
	}
	return out, rows.Err()
}

// ListItemsNeedingBlurHash returns items that have cached Primary/Backdrop tags without BlurHashes yet.
func (s *Store) ListItemsNeedingBlurHash() ([]*Item, error) {
	rows, err := s.reader().Query(selectItemCols + ` FROM items i WHERE (i.primary_image_tag != '' AND i.primary_blurhash = '') OR (i.backdrop_image_tag != '' AND i.backdrop_blurhash = '')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err == nil {
			out = append(out, it)
		}
	}
	return out, rows.Err()
}

// DeleteItems removes deleted item IDs from SQLite.
func (s *Store) DeleteItems(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(`DELETE FROM items WHERE id = ?`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, id := range ids {
		if _, err := stmt.Exec(NormalizeID(id)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// QueryItems executes filtered, sorted, paginated Jellyfin item queries with full filter-bar parity.
func (s *Store) QueryItems(f ItemFilter) ([]*Item, int, error) {
	var where []string
	var args []any

	if len(f.AllowedLibraryIDs) > 0 {
		ph := make([]string, len(f.AllowedLibraryIDs))
		for i, lid := range f.AllowedLibraryIDs {
			ph[i] = "?"
			args = append(args, NormalizeID(lid))
		}
		where = append(where, "i.library_id IN ("+strings.Join(ph, ",")+")")
	}
	if f.LibraryID != "" {
		where = append(where, "i.library_id = ?")
		args = append(args, NormalizeID(f.LibraryID))
	}
	if f.ParentID != "" {
		pid := NormalizeID(f.ParentID)
		if f.Recursive {
			where = append(where, "(i.library_id = ? OR i.parent_id = ? OR i.series_id = ? OR i.season_id = ?)")
			args = append(args, pid, pid, pid, pid)
		} else {
			where = append(where, "i.parent_id = ?")
			args = append(args, pid)
		}
	}
	if f.SeriesID != "" {
		where = append(where, "i.series_id = ?")
		args = append(args, NormalizeID(f.SeriesID))
	}
	if f.SeasonID != "" {
		where = append(where, "i.season_id = ?")
		args = append(args, NormalizeID(f.SeasonID))
	}
	if len(f.IncludeKinds) > 0 {
		ph := make([]string, len(f.IncludeKinds))
		for idx, k := range f.IncludeKinds {
			ph[idx] = "?"
			args = append(args, k)
		}
		where = append(where, "i.kind IN ("+strings.Join(ph, ",")+")")
	}
	if len(f.ExcludeKinds) > 0 {
		ph := make([]string, len(f.ExcludeKinds))
		for idx, k := range f.ExcludeKinds {
			ph[idx] = "?"
			args = append(args, k)
		}
		where = append(where, "i.kind NOT IN ("+strings.Join(ph, ",")+")")
	}
	if len(f.IncludeIDs) > 0 {
		ph := make([]string, 0, len(f.IncludeIDs))
		for _, id := range f.IncludeIDs {
			if id = NormalizeID(id); id == "" {
				continue
			}
			ph = append(ph, "?")
			args = append(args, id)
		}
		if len(ph) == 0 {
			where = append(where, "0")
		} else {
			where = append(where, "i.id IN ("+strings.Join(ph, ",")+")")
		}
	}
	if len(f.ExcludeIDs) > 0 {
		ph := make([]string, 0, len(f.ExcludeIDs))
		for _, id := range f.ExcludeIDs {
			if id = NormalizeID(id); id == "" {
				continue
			}
			ph = append(ph, "?")
			args = append(args, id)
		}
		if len(ph) > 0 {
			where = append(where, "i.id NOT IN ("+strings.Join(ph, ",")+")")
		}
	}
	if f.SearchTerm != "" {
		q := "%" + strings.ToLower(strings.TrimSpace(f.SearchTerm)) + "%"
		where = append(where, "(LOWER(i.name) LIKE ? OR LOWER(i.original_title) LIKE ? OR LOWER(i.sort_name) LIKE ?)")
		args = append(args, q, q, q)
	}
	if f.NameStartsWith != "" {
		p := strings.ToLower(strings.TrimSpace(f.NameStartsWith))
		where = append(where, "(LOWER(i.sort_name) LIKE ? OR LOWER(i.name) LIKE ?)")
		args = append(args, p+"%", p+"%")
	}
	if f.NameLessThan != "" {
		where = append(where, "LOWER(i.sort_name) < ?")
		args = append(args, strings.ToLower(strings.TrimSpace(f.NameLessThan)))
	}
	if values := appendNonEmpty(f.Genres, f.Genre); len(values) > 0 {
		where = append(where, facetIn("item_genres", "genre_lower", values, &args))
	}
	if values := appendNonEmpty(f.Tags, f.Tag); len(values) > 0 {
		where = append(where, facetIn("item_tags", "tag_lower", values, &args))
	}
	if person := strings.TrimSpace(f.Person); person != "" {
		where = append(where, facetIn("item_people", "name_lower", []string{person}, &args))
	}
	if values := appendNonEmpty(f.Studios, f.Studio); len(values) > 0 {
		where = append(where, facetIn("item_studios", "studio_lower", values, &args))
	}
	if len(f.Years) > 0 {
		ph := make([]string, len(f.Years))
		for idx, y := range f.Years {
			ph[idx] = "?"
			args = append(args, y)
		}
		where = append(where, "i.year IN ("+strings.Join(ph, ",")+")")
	}
	if f.MinRating > 0 {
		where = append(where, "i.rating >= ?")
		args = append(args, f.MinRating)
	}
	if values := appendNonEmpty(f.OfficialRatings, f.OfficialRating); len(values) > 0 {
		ph := make([]string, 0, len(values))
		for _, v := range values {
			if v = strings.ToUpper(strings.TrimSpace(v)); v == "" {
				continue
			}
			ph = append(ph, "?")
			args = append(args, v)
		}
		if len(ph) > 0 {
			where = append(where, "UPPER(i.official_rating) IN ("+strings.Join(ph, ",")+")")
		}
	}
	// Parental levels are precomputed on write, so SQLite filters, counts and
	// paginates instead of the Go layer scanning the whole table.
	if f.MaxParentalRating > 0 {
		where = append(where, "i.parental_level <= ?")
		args = append(args, f.MaxParentalRating)
	}
	// Official 10.10.7 SqliteItemRepository binds width only: IsHD sets
	// minWidth=1200 (true) or maxWidth=1199 (false); Is4K sets minWidth=3800
	// (true) or maxWidth=3799 (false), overwriting the corresponding bound set
	// by IsHD so at most one min and one max survive. The width is the item's
	// OWN primary video stream (lowest stream_index); NULLIF(width,0) makes
	// missing/zero width behave as NULL, matching neither polarity. No height
	// alternatives, no descendant streams.
	//
	// PROBE-NEEDED: a live dual-filter wire probe (e.g. isHd=true&is4K=false
	// on a mid-width item) has not been captured; the boundary tests in
	// items_bool_p17_test.go are local-only and do not claim that probe ran.
	var minWidth, maxWidth *int
	if f.IsHD != nil {
		if *f.IsHD {
			v := 1200
			minWidth = &v
		} else {
			v := 1199
			maxWidth = &v
		}
	}
	if f.Is4K != nil {
		if *f.Is4K {
			v := 3800
			minWidth = &v
		} else {
			v := 3799
			maxWidth = &v
		}
	}
	if minWidth != nil || maxWidth != nil {
		const ownVideoWidth = `(SELECT NULLIF(ms.width, 0) FROM media_streams ms WHERE ms.item_id = i.id AND ms.stream_type = 'Video' ORDER BY ms.stream_index ASC LIMIT 1)`
		if minWidth != nil {
			where = append(where, ownVideoWidth+" >= ?")
			args = append(args, *minWidth)
		}
		if maxWidth != nil {
			where = append(where, ownVideoWidth+" <= ?")
			args = append(args, *maxWidth)
		}
	}
	// Official 10.10.7: HasSubtitles SQL checks item-only subtitle streams,
	// then UserViewBuilder post-filters to Video kinds only (item as Video;
	// folders return false for both polarities). Series/Season match NEITHER
	// true nor false, even when descendants have subtitles. Video kinds mirror
	// the DTO mapping in toBaseItemDto (Movie/Episode/Trailer/Extra/ThemeVideo).
	if f.HasSubtitles != nil {
		const videoKinds = `'Movie','Episode','Trailer','Extra','ThemeVideo'`
		const hasSub = `EXISTS (SELECT 1 FROM media_streams ms WHERE ms.item_id = i.id AND ms.stream_type = 'Subtitle')`
		if *f.HasSubtitles {
			where = append(where, "i.kind IN ("+videoKinds+") AND "+hasSub)
		} else {
			where = append(where, "i.kind IN ("+videoKinds+") AND NOT "+hasSub)
		}
	}
	// Official 10.10.7 probe: has* params are tri-state. true = attribute
	// present, false = attribute absent, nil = no filtering. The columns are
	// NOT NULL (overview/official_rating default '', provider_ids_json default
	// '{}'), so the complementary predicate is exact: LENGTH(TRIM(col)) = 0
	// for text columns and json_type(...) IS NULL for provider-ID keys.
	if f.HasOverview != nil {
		if *f.HasOverview {
			where = append(where, "LENGTH(TRIM(i.overview)) > 0")
		} else {
			where = append(where, "LENGTH(TRIM(i.overview)) = 0")
		}
	}
	if f.HasOfficialRating != nil {
		if *f.HasOfficialRating {
			where = append(where, "LENGTH(TRIM(i.official_rating)) > 0")
		} else {
			where = append(where, "LENGTH(TRIM(i.official_rating)) = 0")
		}
	}
	// HasParentalRating dual semantics (digest-pinned probes Q2/Q4): standalone
	// it is INHERITED presence — parental_level already encodes own-wins with
	// ancestor fallback, so > 0 includes both own-rated items and children
	// inheriting a series rating (probe Q2c: standalone true returned the
	// own-rated episode AND its inheriting siblings). With PostFilterActive it
	// is DIRECT presence — official UserViewBuilder.cs:696 post-filters on
	// CustomRating ?? OfficialRating; local has no CustomRating column (no probe
	// evidence exercises it), so official_rating alone. HasOfficialRating above
	// is direct-only in BOTH modes (probe Q2b), so it needs no switch.
	if f.HasParentalRating != nil {
		direct := f.PostFilterActive
		if *f.HasParentalRating {
			if direct {
				where = append(where, "LENGTH(TRIM(i.official_rating)) > 0")
			} else {
				where = append(where, "i.parental_level > 0")
			}
		} else {
			if direct {
				where = append(where, "LENGTH(TRIM(i.official_rating)) = 0")
			} else {
				where = append(where, "i.parental_level = 0")
			}
		}
	}
	// Provider-ID presence reads the provider_ids_json document with SQLite's
	// JSON1 functions. The column is always written by json.Marshal (default
	// '{}'), so json_type never raises; a missing key yields SQL NULL. These
	// are filter predicates on an already-bounded result set, not scan drivers.
	if f.HasImdbID != nil {
		if *f.HasImdbID {
			where = append(where, "json_type(i.provider_ids_json, '$.Imdb') IS NOT NULL")
		} else {
			where = append(where, "json_type(i.provider_ids_json, '$.Imdb') IS NULL")
		}
	}
	if f.HasTmdbID != nil {
		if *f.HasTmdbID {
			where = append(where, "json_type(i.provider_ids_json, '$.Tmdb') IS NOT NULL")
		} else {
			where = append(where, "json_type(i.provider_ids_json, '$.Tmdb') IS NULL")
		}
	}
	if f.HasTvdbID != nil {
		if *f.HasTvdbID {
			where = append(where, "json_type(i.provider_ids_json, '$.Tvdb') IS NOT NULL")
		} else {
			where = append(where, "json_type(i.provider_ids_json, '$.Tvdb') IS NULL")
		}
	}
	// Official: isFavorite=true requires an explicit is_favorite=1 row for the
	// target user; false matches items with NO favorite=1 row (missing rows and
	// explicit 0 both included).
	if f.UserID != "" && f.IsFavorite != nil {
		if *f.IsFavorite {
			where = append(where, "EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id AND ud.is_favorite = 1)")
		} else {
			where = append(where, "NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id AND ud.is_favorite = 1)")
		}
		args = append(args, NormalizeID(f.UserID))
	}
	// Official 10.10.7: for ordinary/mixed-kind queries, isPlayed=true means an
	// own played=1 row exists; false means NO own played=1 row (missing rows and
	// explicit 0 included). ONLY when IncludeKinds is exactly [Series] does the
	// episode-aggregate semantics apply: true=series with no unplayed episode,
	// false=series with at least one unplayed episode. Mixed Movie,Series must
	// NOT use aggregate semantics for series rows.
	//
	// PROVEN (digest-pinned Q3 items-width probe): a Series with zero episodes
	// is PLAYED (vacuous truth) — it matches isPlayed=true, not isPlayed=false,
	// and its UserData shows Played=true with UnplayedItemCount=0. The SQL
	// below already yields that (NOT EXISTS unplayed episode over zero rows);
	// the UserData hydration in batchUserData/GetUserData mirrors it.
	if f.UserID != "" && f.IsPlayed != nil {
		uid := NormalizeID(f.UserID)
		seriesOnly := len(f.IncludeKinds) == 1 && f.IncludeKinds[0] == "Series"
		if seriesOnly {
			const unplayedEp = `EXISTS (SELECT 1 FROM items e LEFT JOIN user_data ud ON ud.item_id = e.id AND ud.user_id = ? WHERE e.series_id = i.id AND e.kind = 'Episode' AND COALESCE(ud.played, 0) = 0)`
			if *f.IsPlayed {
				where = append(where, "NOT "+unplayedEp)
			} else {
				where = append(where, unplayedEp)
			}
			args = append(args, uid)
		} else {
			if *f.IsPlayed {
				where = append(where, "EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id AND ud.played = 1)")
			} else {
				where = append(where, "NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id AND ud.played = 1)")
			}
			args = append(args, uid)
		}
	}
	// IsUnplayed is retained for parity.go Suggestions, which sets it directly.
	if f.UserID != "" && f.IsUnplayed != nil && *f.IsUnplayed {
		where = append(where, "NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id AND ud.played = 1)")
		args = append(args, NormalizeID(f.UserID))
	}
	if f.UserID != "" && f.IsResumable != nil && *f.IsResumable {
		where = append(where, "EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id AND ud.position_ticks > 0 AND ud.played = 0 AND ud.hide_from_resume = 0)")
		args = append(args, NormalizeID(f.UserID))
	}

	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	orderDir := "ASC"
	if strings.EqualFold(f.SortOrder, "Descending") || strings.EqualFold(f.SortOrder, "DESC") {
		orderDir = "DESC"
	}

	var orderBy string
	var orderArgs []any
	switch strings.ToLower(strings.Split(f.SortBy, ",")[0]) {
	case "datecreated":
		orderBy = fmt.Sprintf("i.created_at %s, i.sort_name ASC", orderDir)
	case "datelastcontentadded":
		orderBy = fmt.Sprintf("i.updated_at %s, i.sort_name ASC", orderDir)
	case "officialrating":
		orderBy = fmt.Sprintf("i.official_rating %s, i.sort_name ASC", orderDir)
	case "criticrating":
		orderBy = fmt.Sprintf("i.rating %s, i.sort_name ASC", orderDir)
	case "premieredate", "productionyear":
		orderBy = fmt.Sprintf("i.year %s, i.premiere_date %s, i.sort_name ASC", orderDir, orderDir)
	case "communityrating":
		orderBy = fmt.Sprintf("i.rating %s, i.sort_name ASC", orderDir)
	case "runtime":
		orderBy = fmt.Sprintf("i.runtime_ticks %s, i.sort_name ASC", orderDir)
	case "random":
		orderBy = "RANDOM()"
	case "indexnumber", "parentindexnumber":
		orderBy = fmt.Sprintf("i.season_num %s, i.episode_num %s, i.sort_name ASC", orderDir, orderDir)
	case "dateplayed":
		if f.UserID != "" {
			orderBy = fmt.Sprintf("COALESCE((SELECT ud.last_played_at FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id), 0) %s, i.sort_name ASC", orderDir)
			orderArgs = append(orderArgs, NormalizeID(f.UserID))
		} else {
			orderBy = fmt.Sprintf("i.updated_at %s", orderDir)
		}
	default:
		if len(f.IncludeKinds) == 1 && (f.IncludeKinds[0] == "Episode" || f.IncludeKinds[0] == "Season") {
			orderBy = fmt.Sprintf("i.season_num %s, i.episode_num %s, i.sort_name ASC", orderDir, orderDir)
		} else {
			orderBy = fmt.Sprintf("i.sort_name %s, i.season_num ASC, i.episode_num ASC", orderDir)
		}
	}

	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	offset := f.StartIndex
	if offset < 0 {
		offset = 0
	}

	// Jellyfin reports TotalRecordCount = len(items) when EnableTotalRecordCount is
	// false, so the COUNT(*) scan is skipped entirely.
	var total int
	if !f.SkipTotalCount {
		if err := s.reader().QueryRow(`SELECT COUNT(*) FROM items i`+whereSQL, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}

	q := selectItemCols + ` FROM items i` + whereSQL + ` ORDER BY ` + orderBy + ` LIMIT ? OFFSET ?`
	queryArgs := append(append([]any{}, args...), orderArgs...)
	queryArgs = append(queryArgs, limit, offset)
	rows, err := s.reader().Query(q, queryArgs...)
	if err != nil {
		return nil, 0, err
	}

	var items []*Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		items = append(items, it)
	}
	rowsErr := rows.Err()
	rows.Close() // Release connection before hydrateItems!
	if rowsErr != nil {
		return nil, 0, rowsErr
	}
	if f.SkipTotalCount {
		total = len(items)
	}
	s.hydrateItems(items, f)
	return items, total, nil
}

// hydrateChunkSize bounds every IN (...) clause so a page of thousands of items
// never trips SQLite's variable limit.
const hydrateChunkSize = 400

// hydrateItems fills Streams, Series/Season names, ChildCount and UserData for a
// page of items using a fixed number of batched queries. Every per-item query it
// replaces would have been 2-5 round trips per item on a single connection.
func (s *Store) hydrateItems(items []*Item, f ItemFilter) {
	if len(items) == 0 {
		return
	}

	if f.IncludeStreams {
		var ids []string
		for _, it := range items {
			if it.Kind == "Episode" || it.Kind == "Movie" || it.Kind == "Trailer" || it.Kind == "Extra" {
				ids = append(ids, it.ID)
			}
		}
		if len(ids) > 0 {
			byItem := s.batchMediaStreams(ids)
			for _, it := range items {
				if streams, ok := byItem[it.ID]; ok {
					it.Streams = streams
				}
			}
		}
	}

	if f.IncludeSeriesInfo {
		parentIDs := make([]string, 0, len(items))
		seen := make(map[string]bool, len(items))
		for _, it := range items {
			if it.Kind != "Episode" && it.Kind != "Season" {
				continue
			}
			for _, pid := range []string{it.SeriesID, it.SeasonID} {
				if pid == "" || seen[pid] {
					continue
				}
				seen[pid] = true
				parentIDs = append(parentIDs, pid)
			}
		}
		if len(parentIDs) > 0 {
			type parentInfo struct {
				name    string
				tag     string
				present bool
			}
			parents := make(map[string]parentInfo, len(parentIDs))
			for _, chunk := range chunkStrings(parentIDs, hydrateChunkSize) {
				args := make([]any, len(chunk))
				for i, id := range chunk {
					args[i] = id
				}
				rows, err := s.reader().Query(`SELECT id, name, primary_image_tag FROM items WHERE id IN (`+sqlPlaceholders(len(chunk))+`)`, args...)
				if err != nil {
					return
				}
				for rows.Next() {
					var id string
					var pi parentInfo
					if err := rows.Scan(&id, &pi.name, &pi.tag); err != nil {
						continue
					}
					pi.present = true
					parents[id] = pi
				}
				rowsErr := rows.Err()
				rows.Close() // Release the reader connection before the next query.
				if rowsErr != nil {
					return
				}
			}
			for _, it := range items {
				if it.Kind != "Episode" && it.Kind != "Season" {
					continue
				}
				if p, ok := parents[it.SeriesID]; ok && p.present {
					it.SeriesName = p.name
					it.SeriesPrimaryTag = p.tag
				}
				if p, ok := parents[it.SeasonID]; ok && p.present {
					it.SeasonName = p.name
				}
			}
		}
	}

	var seriesIDs, seasonIDs []string
	for _, it := range items {
		switch it.Kind {
		case "Series":
			seriesIDs = append(seriesIDs, it.ID)
		case "Season":
			seasonIDs = append(seasonIDs, it.ID)
		}
	}
	if len(seriesIDs) > 0 {
		counts := s.batchChildCount(seriesIDs, "series_id", "Season")
		for _, it := range items {
			if it.Kind == "Series" {
				it.ChildCount = counts[it.ID]
			}
		}
	}
	if len(seasonIDs) > 0 {
		counts := s.batchChildCount(seasonIDs, "season_id", "Episode")
		for _, it := range items {
			if it.Kind == "Season" {
				it.ChildCount = counts[it.ID]
			}
		}
	}

	if f.UserID != "" {
		s.batchUserData(f.UserID, items, seriesIDs, seasonIDs)
	}
}

// sqlPlaceholders returns "?,?,...,?" with n markers.
func sqlPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// chunkStrings splits ids into slices of at most size elements.
func chunkStrings(ids []string, size int) [][]string {
	if size <= 0 || len(ids) <= size {
		return [][]string{ids}
	}
	out := make([][]string, 0, (len(ids)+size-1)/size)
	for start := 0; start < len(ids); start += size {
		end := start + size
		if end > len(ids) {
			end = len(ids)
		}
		out = append(out, ids[start:end])
	}
	return out
}

// batchMediaStreams returns ordered streams grouped by item ID.
func (s *Store) batchMediaStreams(ids []string) map[string][]MediaStream {
	out := make(map[string][]MediaStream, len(ids))
	for _, chunk := range chunkStrings(ids, hydrateChunkSize) {
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := s.reader().Query(`
			SELECT item_id, stream_index, stream_type, codec, language, title, display_title,
			       width, height, bit_depth, frame_rate, video_range, video_range_type,
			       channels, channel_layout, sample_rate,
			       is_default, is_forced, hearing_impaired, is_external, external_rel_path
			FROM media_streams WHERE item_id IN (`+sqlPlaceholders(len(chunk))+`)
			ORDER BY item_id, stream_index ASC`, args...)
		if err != nil {
			return out
		}
		for rows.Next() {
			var ms MediaStream
			var defInt, frcInt, hiInt, extInt int
			if err := rows.Scan(
				&ms.ItemID, &ms.StreamIndex, &ms.StreamType, &ms.Codec, &ms.Language, &ms.Title, &ms.DisplayTitle,
				&ms.Width, &ms.Height, &ms.BitDepth, &ms.FrameRate, &ms.VideoRange, &ms.VideoRangeType,
				&ms.Channels, &ms.ChannelLayout, &ms.SampleRate,
				&defInt, &frcInt, &hiInt, &extInt, &ms.ExternalRelPath,
			); err != nil {
				continue
			}
			ms.IsDefault = defInt != 0
			ms.IsForced = frcInt != 0
			ms.HearingImpaired = hiInt != 0
			ms.IsExternal = extInt != 0
			out[ms.ItemID] = append(out[ms.ItemID], ms)
		}
		rowsErr := rows.Err()
		rows.Close() // Release the reader connection before the next query.
		if rowsErr != nil {
			return out
		}
	}
	return out
}

// batchChildCount counts children per parent ID for one parent column and kind.
func (s *Store) batchChildCount(ids []string, parentCol, childKind string) map[string]int {
	out := make(map[string]int, len(ids))
	for _, chunk := range chunkStrings(ids, hydrateChunkSize) {
		args := make([]any, 0, len(chunk)+1)
		args = append(args, childKind)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.reader().Query(
			`SELECT `+parentCol+`, COUNT(*) FROM items WHERE kind = ? AND `+parentCol+` IN (`+sqlPlaceholders(len(chunk))+`) GROUP BY `+parentCol,
			args...)
		if err != nil {
			return out
		}
		for rows.Next() {
			var id string
			var n int
			if err := rows.Scan(&id, &n); err != nil {
				continue
			}
			out[id] = n
		}
		rowsErr := rows.Err()
		rows.Close() // Release the reader connection before the next query.
		if rowsErr != nil {
			return out
		}
	}
	return out
}

// batchUserData hydrates UserData with the exact GetUserData semantics: direct
// user_data columns for leaf items, and episode rollups for Series/Season.
func (s *Store) batchUserData(userID string, items []*Item, seriesIDs, seasonIDs []string) {
	uid := NormalizeID(userID)
	byItem := make(map[string]*UserData, len(items))
	for _, it := range items {
		byItem[it.ID] = &UserData{UserID: uid, ItemID: it.ID}
	}

	ids := make([]string, 0, len(items))
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	for _, chunk := range chunkStrings(ids, hydrateChunkSize) {
		args := make([]any, 0, len(chunk)+1)
		args = append(args, uid)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.reader().Query(`
			SELECT item_id, position_ticks, played, play_count, is_favorite, hide_from_resume, last_played_at, likes, rating
			FROM user_data WHERE user_id = ? AND item_id IN (`+sqlPlaceholders(len(chunk))+`)`, args...)
		if err != nil {
			return
		}
		for rows.Next() {
			var itemID string
			var playedInt, favInt, hideInt int
			var likesInt sql.NullInt64
			var ratingVal sql.NullFloat64
			ud := &UserData{UserID: uid}
			if err := rows.Scan(&itemID, &ud.PositionTicks, &playedInt, &ud.PlayCount, &favInt, &hideInt, &ud.LastPlayedAt, &likesInt, &ratingVal); err != nil {
				continue
			}
			ud.ItemID = itemID
			ud.Played = playedInt != 0
			ud.IsFavorite = favInt != 0
			ud.HideFromResume = hideInt != 0
			if likesInt.Valid {
				likes := likesInt.Int64 != 0
				ud.Likes = &likes
			}
			if ratingVal.Valid {
				rating := ratingVal.Float64
				ud.Rating = &rating
			}
			if dst, ok := byItem[itemID]; ok {
				dst.PositionTicks = ud.PositionTicks
				dst.Played = ud.Played
				dst.PlayCount = ud.PlayCount
				dst.IsFavorite = ud.IsFavorite
				dst.Likes = ud.Likes
				dst.Rating = ud.Rating
				dst.HideFromResume = ud.HideFromResume
				dst.LastPlayedAt = ud.LastPlayedAt
			}
		}
		rowsErr := rows.Err()
		rows.Close() // Release the reader connection before the next query.
		if rowsErr != nil {
			return
		}
	}

	seriesRollup := s.batchEpisodeRollup(uid, "series_id", seriesIDs)
	seasonRollup := s.batchEpisodeRollup(uid, "season_id", seasonIDs)

	for _, it := range items {
		ud := byItem[it.ID]
		if ud == nil {
			continue
		}
		if it.Kind == "Series" || it.Kind == "Season" {
			rollup := seriesRollup
			if it.Kind == "Season" {
				rollup = seasonRollup
			}
			total, played := rollup[it.ID][0], rollup[it.ID][1]
			ud.UnplayedItemCount = total - played
			if ud.UnplayedItemCount < 0 {
				ud.UnplayedItemCount = 0
			}
			if total > 0 {
				ud.Played = played >= total
				ud.PlayedPercentage = float64(played) * 100.0 / float64(total)
			} else {
				// Official 10.10.7 (digest-pinned Q3 items-width probe): a
				// Series with zero episodes is PLAYED (vacuous truth) —
				// UserData.Played=true, UnplayedItemCount=0 — and matches
				// isPlayed=true. The same aggregate rule applies to Seasons
				// (empty-Season UserData is PROBE-NEEDED; kept consistent with
				// Series). PlayedPercentage stays 0: the Q3 detail capture
				// shows present-null while Tier 1 golden lists omit the key,
				// so that detail-vs-list emission question is unresolved and
				// the DTO shape is deliberately unchanged.
				ud.Played = true
			}
		} else if it.RuntimeTicks > 0 && ud.PositionTicks > 0 {
			ud.PlayedPercentage = float64(ud.PositionTicks) * 100.0 / float64(it.RuntimeTicks)
			if ud.PlayedPercentage > 100 {
				ud.PlayedPercentage = 100
			}
		}
		it.UserData = ud
	}
}

// batchEpisodeRollup returns [total, played] episode counts keyed by the parent
// column, matching the single-item GetUserData rollup.
func (s *Store) batchEpisodeRollup(userID, parentCol string, ids []string) map[string][2]int {
	out := make(map[string][2]int, len(ids))
	if len(ids) == 0 {
		return out
	}
	for _, chunk := range chunkStrings(ids, hydrateChunkSize) {
		args := make([]any, 0, len(chunk)+1)
		args = append(args, userID)
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.reader().Query(`
			SELECT e.`+parentCol+`, COUNT(*),
			       COALESCE(SUM(CASE WHEN COALESCE(ud.played, 0) = 1 THEN 1 ELSE 0 END), 0)
			FROM items e
			LEFT JOIN user_data ud ON ud.item_id = e.id AND ud.user_id = ?
			WHERE e.kind = 'Episode' AND e.`+parentCol+` IN (`+sqlPlaceholders(len(chunk))+`)
			GROUP BY e.`+parentCol, args...)
		if err != nil {
			return out
		}
		for rows.Next() {
			var id string
			var total, played int
			if err := rows.Scan(&id, &total, &played); err != nil {
				continue
			}
			out[id] = [2]int{total, played}
		}
		rowsErr := rows.Err()
		rows.Close() // Release the reader connection before the next query.
		if rowsErr != nil {
			return out
		}
	}
	return out
}

// LatestItems returns recently added Series/Movies (or Episodes), honoring library permissions & HidePlayedInLatest.
func (s *Store) LatestItems(userID, parentID string, includeKinds []string, allowedLibs []string, maxRating int, hidePlayed bool, limit int) ([]*Item, error) {
	if limit <= 0 || limit > 100 {
		limit = 16
	}
	var where []string
	var args []any
	if len(allowedLibs) > 0 {
		ph := make([]string, len(allowedLibs))
		for i, lid := range allowedLibs {
			ph[i] = "?"
			args = append(args, NormalizeID(lid))
		}
		where = append(where, "i.library_id IN ("+strings.Join(ph, ",")+")")
	}
	if parentID != "" {
		where = append(where, "i.library_id = ?")
		args = append(args, NormalizeID(parentID))
	}
	if len(includeKinds) > 0 {
		kinds := make([]string, 0, len(includeKinds))
		seen := make(map[string]bool, len(includeKinds))
		for _, k := range includeKinds {
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			kinds = append(kinds, k)
		}
		if len(kinds) == 0 {
			kinds = []string{"Series", "Movie"}
		}
		includeKinds = kinds
	} else {
		includeKinds = []string{"Series", "Movie"}
	}
	if hidePlayed && userID != "" {
		where = append(where, "NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = i.id AND ud.played = 1)")
		args = append(args, NormalizeID(userID))
	}
	if maxRating > 0 {
		where = append(where, "i.parental_level <= ?")
		args = append(args, maxRating)
	}

	// One indexed scan per kind instead of `kind IN (...)`: the planner can then
	// walk idx_items_kind_updated in order and stop at LIMIT, rather than sorting
	// the whole kind set through a temp B-tree on every home-screen load.
	var items []*Item
	for _, kind := range includeKinds {
		kindWhere := append(append([]string{}, where...), "i.kind = ?")
		kindArgs := append(append([]any{}, args...), kind, limit)
		q := selectItemCols + ` FROM items i WHERE ` + strings.Join(kindWhere, " AND ") +
			` ORDER BY i.updated_at DESC, i.created_at DESC LIMIT ?`
		rows, err := s.reader().Query(q, kindArgs...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			it, err := scanItem(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			items = append(items, it)
		}
		rowsErr := rows.Err()
		rows.Close() // CRITICAL: close before issuing the next query.
		if rowsErr != nil {
			return nil, rowsErr
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].UpdatedAt != items[j].UpdatedAt {
			return items[i].UpdatedAt > items[j].UpdatedAt
		}
		return items[i].CreatedAt > items[j].CreatedAt
	})
	if len(items) > limit {
		items = items[:limit]
	}
	s.hydrateItems(items, ItemFilter{UserID: userID, IncludeSeriesInfo: true})
	return items, nil
}

// ResumeItems returns partially watched Episodes & Movies (excluding dismissed HideFromResume items).
// maxRating > 0 caps the result at the user's parental level so a resumable mature
// title cannot resurface on a capped profile.
func (s *Store) ResumeItems(userID, parentID string, allowedLibs []string, limit, maxRating int) ([]*Item, int, error) {
	userID = NormalizeID(userID)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	where := `ud.user_id = ? AND ud.position_ticks > 0 AND ud.played = 0 AND ud.hide_from_resume = 0 AND i.kind IN ('Episode', 'Movie')`
	args := []any{userID}
	if len(allowedLibs) > 0 {
		ph := make([]string, len(allowedLibs))
		for i, lid := range allowedLibs {
			ph[i] = "?"
			args = append(args, NormalizeID(lid))
		}
		where += " AND i.library_id IN (" + strings.Join(ph, ",") + ")"
	}
	if parentID != "" {
		where += ` AND i.library_id = ?`
		args = append(args, NormalizeID(parentID))
	}
	if maxRating > 0 {
		where += ` AND i.parental_level <= ?`
		args = append(args, maxRating)
	}
	var total int
	if err := s.reader().QueryRow(`SELECT COUNT(*) FROM user_data ud JOIN items i ON i.id = ud.item_id WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, limit)
	q := selectItemCols + ` FROM user_data ud JOIN items i ON i.id = ud.item_id WHERE ` + where + ` ORDER BY ud.last_played_at DESC LIMIT ?`
	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, 0, err
	}
	var items []*Item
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
	return items, total, nil
}

// SetHideFromResume dismisses (or restores) an item from Continue Watching without marking it played.
func (s *Store) SetHideFromResume(userID, itemID string, hide bool) error {
	_, err := s.db.Exec(`
		INSERT INTO user_data(user_id, item_id, hide_from_resume)
		VALUES(?, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET hide_from_resume = excluded.hide_from_resume`,
		NormalizeID(userID), NormalizeID(itemID), boolInt(hide),
	)
	return err
}

// NextUpItems returns the next unplayed episode for each series the user has watched.
// maxRating > 0 caps both the series it considers and the episode it returns at the
// user's parental level.
func (s *Store) NextUpItems(userID, parentID, seriesID string, allowedLibs []string, limit int, enableResumable bool, maxRating int) ([]*Item, int, error) {
	userID = NormalizeID(userID)
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	var seriesIDs []string
	if seriesID != "" {
		seriesIDs = []string{NormalizeID(seriesID)}
	} else {
		where := `ud.user_id = ? AND i.kind = 'Episode' AND i.series_id != '' AND (ud.played = 1 OR ud.position_ticks > 0)`
		args := []any{userID}
		if len(allowedLibs) > 0 {
			ph := make([]string, len(allowedLibs))
			for i, lid := range allowedLibs {
				ph[i] = "?"
				args = append(args, NormalizeID(lid))
			}
			where += " AND i.library_id IN (" + strings.Join(ph, ",") + ")"
		}
		if parentID != "" {
			where += ` AND i.library_id = ?`
			args = append(args, NormalizeID(parentID))
		}
		if maxRating > 0 {
			where += ` AND i.parental_level <= ?`
			args = append(args, maxRating)
		}
		rows, err := s.reader().Query(`
			SELECT i.series_id, MAX(ud.last_played_at) AS lp
			FROM user_data ud
			JOIN items i ON i.id = ud.item_id
			WHERE `+where+`
			GROUP BY i.series_id
			ORDER BY lp DESC
			LIMIT 100`, args...)
		if err != nil {
			return nil, 0, err
		}
		for rows.Next() {
			var sid string
			var lp int64
			if err := rows.Scan(&sid, &lp); err == nil {
				seriesIDs = append(seriesIDs, sid)
			}
		}
		rows.Close()
	}

	var result []*Item
	for _, sid := range seriesIDs {
		if len(result) >= limit {
			break
		}
		var maxSeason, maxEp int
		err := s.reader().QueryRow(`
			SELECT COALESCE(i.season_num, 0), COALESCE(i.episode_num, 0)
			FROM items i
			JOIN user_data ud ON ud.item_id = i.id AND ud.user_id = ?
			WHERE i.series_id = ? AND i.kind = 'Episode' AND ud.played = 1 AND i.season_num > 0
			ORDER BY i.season_num DESC, i.episode_num DESC
			LIMIT 1`, userID, sid,
		).Scan(&maxSeason, &maxEp)
		if err == sql.ErrNoRows {
			if seriesID == "" {
				continue
			}
			maxSeason, maxEp = 0, 0
		} else if err != nil {
			continue
		}

		resumableCond := "AND COALESCE(ud.position_ticks, 0) = 0"
		if enableResumable {
			resumableCond = ""
		}
		parentalCond := ""
		epArgs := []any{userID, sid, maxSeason, maxSeason, maxEp}
		if maxRating > 0 {
			parentalCond = "AND i.parental_level <= ?"
			epArgs = append(epArgs, maxRating)
		}
		row := s.reader().QueryRow(selectItemCols+`
			FROM items i
			LEFT JOIN user_data ud ON ud.item_id = i.id AND ud.user_id = ?
			WHERE i.series_id = ? AND i.kind = 'Episode' AND i.season_num > 0
			  AND (i.season_num > ? OR (i.season_num = ? AND i.episode_num > ?))
			  AND COALESCE(ud.played, 0) = 0
			  `+resumableCond+` `+parentalCond+`
			ORDER BY i.season_num ASC, i.episode_num ASC
			LIMIT 1`, epArgs...)
		ep, err := scanItem(row)
		if err != nil {
			continue
		}
		result = append(result, ep)
	}
	s.hydrateItems(result, ItemFilter{UserID: userID, IncludeSeriesInfo: true})
	return result, len(result), nil
}

// GetUserData returns watch progress/favorite/played state for one item.
func (s *Store) GetUserData(userID string, it *Item) (*UserData, error) {
	userID = NormalizeID(userID)
	ud := &UserData{UserID: userID, ItemID: it.ID}
	var playedInt, favInt, hideInt int
	var likesInt sql.NullInt64
	var ratingVal sql.NullFloat64
	err := s.reader().QueryRow(`
		SELECT position_ticks, played, play_count, is_favorite, hide_from_resume, last_played_at, likes, rating
		FROM user_data WHERE user_id = ? AND item_id = ?`, userID, it.ID,
	).Scan(&ud.PositionTicks, &playedInt, &ud.PlayCount, &favInt, &hideInt, &ud.LastPlayedAt, &likesInt, &ratingVal)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	ud.Played = playedInt != 0
	ud.IsFavorite = favInt != 0
	ud.HideFromResume = hideInt != 0
	if likesInt.Valid {
		likes := likesInt.Int64 != 0
		ud.Likes = &likes
	}
	if ratingVal.Valid {
		rating := ratingVal.Float64
		ud.Rating = &rating
	}

	if it.Kind == "Series" || it.Kind == "Season" {
		col := "series_id"
		if it.Kind == "Season" {
			col = "season_id"
		}
		var totalEp, playedEp int
		_ = s.reader().QueryRow(`
			SELECT COUNT(i.id),
			       COALESCE(SUM(CASE WHEN COALESCE(ud.played, 0) = 1 THEN 1 ELSE 0 END), 0)
			FROM items i
			LEFT JOIN user_data ud ON ud.item_id = i.id AND ud.user_id = ?
			WHERE i.kind = 'Episode' AND i.`+col+` = ?`, userID, it.ID,
		).Scan(&totalEp, &playedEp)
		ud.UnplayedItemCount = totalEp - playedEp
		if ud.UnplayedItemCount < 0 {
			ud.UnplayedItemCount = 0
		}
		if totalEp > 0 {
			ud.Played = playedEp >= totalEp
			ud.PlayedPercentage = float64(playedEp) * 100.0 / float64(totalEp)
		} else {
			// Vacuous truth for zero-episode Series/Season, mirroring the
			// batchUserData rollup (official 10.10.7 Q3 items-width probe:
			// Played=true, UnplayedItemCount=0, matches isPlayed=true).
			ud.Played = true
		}
	} else if it.RuntimeTicks > 0 && ud.PositionTicks > 0 {
		ud.PlayedPercentage = float64(ud.PositionTicks) * 100.0 / float64(it.RuntimeTicks)
		if ud.PlayedPercentage > 100 {
			ud.PlayedPercentage = 100
		}
	}
	return ud, nil
}

// UpdateProgress records playback ticks; clears HideFromResume and auto-marks played at >= 90%.
func (s *Store) UpdateProgress(userID, itemID string, positionTicks int64, isStopped bool) (*UserData, error) {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)
	it, err := s.GetItem(itemID, userID, false)
	if err != nil {
		return nil, err
	}
	now := nowUnix()
	played := 0
	if it.UserData != nil && it.UserData.Played {
		played = 1
	}
	playCount := 0
	if it.UserData != nil {
		playCount = it.UserData.PlayCount
	}

	if it.RuntimeTicks > 0 && positionTicks > 0 {
		pct := float64(positionTicks) / float64(it.RuntimeTicks)
		if pct >= 0.90 {
			played = 1
			if isStopped {
				positionTicks = 0
				playCount++
			}
		} else if isStopped && positionTicks < 15*10_000_000 {
			positionTicks = 0
		}
	}

	_, err = s.db.Exec(`
		INSERT INTO user_data(user_id, item_id, position_ticks, played, play_count, is_favorite, hide_from_resume, last_played_at)
		VALUES(?, ?, ?, ?, ?, 0, 0, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = CASE WHEN excluded.played = 1 THEN 1 ELSE user_data.played END,
			play_count = MAX(user_data.play_count, excluded.play_count),
			hide_from_resume = 0,
			last_played_at = excluded.last_played_at`,
		userID, itemID, positionTicks, played, playCount, now,
	)
	if err != nil {
		return nil, err
	}
	return s.GetUserData(userID, it)
}

// UpdateUserData merges non-nil fields onto an item's existing user_data row,
// leaving hide_from_resume and any nil field untouched.
func (s *Store) UpdateUserData(userID, itemID string, positionTicks *int64, played *bool, isFavorite *bool, playCount *int, lastPlayedAt *int64) (*UserData, error) {
	userID = NormalizeID(userID)
	it, err := s.GetItem(itemID, userID, false)
	if err != nil {
		return nil, err
	}
	var pos, last int64
	var cnt, playedInt, favInt, hideInt int
	if ud := it.UserData; ud != nil {
		pos, cnt, last = ud.PositionTicks, ud.PlayCount, ud.LastPlayedAt
		playedInt, favInt, hideInt = boolInt(ud.Played), boolInt(ud.IsFavorite), boolInt(ud.HideFromResume)
	}
	if positionTicks != nil {
		pos = *positionTicks
	}
	if played != nil {
		playedInt = boolInt(*played)
	}
	if isFavorite != nil {
		favInt = boolInt(*isFavorite)
	}
	if playCount != nil {
		cnt = *playCount
	}
	if lastPlayedAt != nil {
		last = *lastPlayedAt
	}
	_, err = s.db.Exec(`
		INSERT INTO user_data(user_id, item_id, position_ticks, played, play_count, is_favorite, hide_from_resume, last_played_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = excluded.position_ticks,
			played = excluded.played,
			play_count = excluded.play_count,
			is_favorite = excluded.is_favorite,
			last_played_at = excluded.last_played_at`,
		userID, it.ID, pos, playedInt, cnt, favInt, hideInt, last,
	)
	if err != nil {
		return nil, err
	}
	return s.GetUserData(userID, it)
}

// SetPlayed marks an item (or all episodes under a Series/Season) played or unplayed.
func (s *Store) SetPlayed(userID, itemID string, played bool) (*UserData, error) {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)
	it, err := s.GetItem(itemID, userID, false)
	if err != nil {
		return nil, err
	}
	now := nowUnix()
	pInt := boolInt(played)

	if it.Kind == "Series" || it.Kind == "Season" {
		col := "series_id"
		if it.Kind == "Season" {
			col = "season_id"
		}
		rows, err := s.db.Query(`SELECT id FROM items WHERE kind = 'Episode' AND `+col+` = ?`, it.ID)
		if err != nil {
			return nil, err
		}
		var epIDs []string
		for rows.Next() {
			var eid string
			if err := rows.Scan(&eid); err == nil {
				epIDs = append(epIDs, eid)
			}
		}
		rows.Close()
		for _, eid := range epIDs {
			_, _ = s.db.Exec(`
				INSERT INTO user_data(user_id, item_id, position_ticks, played, play_count, hide_from_resume, last_played_at)
				VALUES(?, ?, 0, ?, ?, 0, ?)
				ON CONFLICT(user_id, item_id) DO UPDATE SET
					position_ticks = 0,
					played = excluded.played,
					play_count = CASE WHEN excluded.played = 1 THEN MAX(1, user_data.play_count) ELSE 0 END,
					hide_from_resume = 0,
					last_played_at = excluded.last_played_at`,
				userID, eid, pInt, pInt, now,
			)
		}
	}

	_, err = s.db.Exec(`
		INSERT INTO user_data(user_id, item_id, position_ticks, played, play_count, hide_from_resume, last_played_at)
		VALUES(?, ?, 0, ?, ?, 0, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET
			position_ticks = 0,
			played = excluded.played,
			play_count = CASE WHEN excluded.played = 1 THEN MAX(1, user_data.play_count) ELSE 0 END,
			hide_from_resume = 0,
			last_played_at = excluded.last_played_at`,
		userID, itemID, pInt, pInt, now,
	)
	if err != nil {
		return nil, err
	}
	return s.GetUserData(userID, it)
}

// SetFavorite toggles favorite state on any item.
func (s *Store) SetFavorite(userID, itemID string, fav bool) (*UserData, error) {
	userID = NormalizeID(userID)
	itemID = NormalizeID(itemID)
	it, err := s.GetItem(itemID, userID, false)
	if err != nil {
		return nil, err
	}
	_, err = s.db.Exec(`
		INSERT INTO user_data(user_id, item_id, is_favorite)
		VALUES(?, ?, ?)
		ON CONFLICT(user_id, item_id) DO UPDATE SET is_favorite = excluded.is_favorite`,
		userID, itemID, boolInt(fav),
	)
	if err != nil {
		return nil, err
	}
	return s.GetUserData(userID, it)
}

// GetFilterOptions returns distinct Genres, Tags, OfficialRatings, and Years for Jellyfin filter menus.
func (s *Store) GetFilterOptions(parentID string) (FilterOptions, error) {
	empty := FilterOptions{Genres: []string{}, Tags: []string{}, OfficialRatings: []string{}, Years: []int{}}
	parent := NormalizeID(parentID)
	genres, err := s.facetNames("item_genres", "genre", "genre_lower", parent)
	if err != nil {
		return empty, err
	}
	tags, err := s.facetNames("item_tags", "tag", "tag_lower", parent)
	if err != nil {
		return empty, err
	}
	ratings, err := s.officialRatings(parent)
	if err != nil {
		return empty, err
	}
	years, err := s.years(parent)
	if err != nil {
		return empty, err
	}
	return FilterOptions{Genres: genres, Tags: tags, OfficialRatings: ratings, Years: years}, nil
}

// seriesMovieScope matches the kinds Jellyfin populates its filter menus from.
const seriesMovieScope = `i.kind IN ('Series', 'Movie')`

// facetNames lists distinct values of one normalized facet table, ordered
// case-insensitively. parentID optionally restricts the aggregation to a library.
func (s *Store) facetNames(table, valueCol, lowerCol, parentID string) ([]string, error) {
	q := `SELECT MIN(f.` + valueCol + `) FROM ` + table + ` f JOIN items i ON i.id = f.item_id WHERE ` + seriesMovieScope
	args := []any{}
	if parentID != "" {
		q += ` AND i.library_id = ?`
		args = append(args, parentID)
	}
	q += ` GROUP BY f.` + lowerCol + ` ORDER BY f.` + lowerCol + ` ASC`
	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// officialRatings lists the distinct non-empty official ratings in filter scope.
func (s *Store) officialRatings(parentID string) ([]string, error) {
	q := `SELECT TRIM(i.official_rating) FROM items i WHERE ` + seriesMovieScope + ` AND TRIM(i.official_rating) != ''`
	args := []any{}
	if parentID != "" {
		q += ` AND i.library_id = ?`
		args = append(args, parentID)
	}
	q += ` GROUP BY TRIM(i.official_rating) ORDER BY LOWER(TRIM(i.official_rating)) ASC`
	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// years lists the distinct production years in filter scope, newest first.
func (s *Store) years(parentID string) ([]int, error) {
	q := `SELECT i.year FROM items i WHERE ` + seriesMovieScope + ` AND i.year > 1900`
	args := []any{}
	if parentID != "" {
		q += ` AND i.library_id = ?`
		args = append(args, parentID)
	}
	q += ` GROUP BY i.year ORDER BY i.year DESC`
	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []int{}
	for rows.Next() {
		var y int
		if err := rows.Scan(&y); err != nil {
			return nil, err
		}
		out = append(out, y)
	}
	return out, rows.Err()
}

// ListGenres returns distinct genres sorted alphabetically.
func (s *Store) ListGenres(parentID string) ([]string, error) {
	genres, err := s.facetNames("item_genres", "genre", "genre_lower", NormalizeID(parentID))
	return nonNilSlice(genres), err
}

// UpdateItemSegments persists cached Intro/Outro/Recap MediaSegments for an episode/movie.
func (s *Store) UpdateItemSegments(itemID string, segs []MediaSegment, fetched bool) error {
	raw, _ := json.Marshal(nonNilSegments(segs))
	_, err := s.db.Exec(
		`UPDATE items SET segments_json = ?, segments_fetched = ?, updated_at = ? WHERE id = ?`,
		string(raw), boolInt(fetched), nowUnix(), NormalizeID(itemID),
	)
	return err
}

// UpdateItemPrimaryTag persists a lazily cached thumbnail/poster tag, optional BlurHash,
// and the dimensions captured at cache time on an item.
func (s *Store) UpdateItemPrimaryTag(itemID, tag, blurhash string, width, height int) error {
	_, err := s.db.Exec(
		`UPDATE items SET primary_image_tag = ?, thumb_image_tag = ?, primary_blurhash = CASE WHEN ? != '' THEN ? ELSE primary_blurhash END, primary_image_width = ?, primary_image_height = ?, updated_at = ? WHERE id = ?`,
		tag, tag, blurhash, blurhash, width, height, nowUnix(), NormalizeID(itemID),
	)
	return err
}

// UpdateItemBlurHashes updates stored Primary & Backdrop BlurHashes without touching tags.
func (s *Store) UpdateItemBlurHashes(itemID, primaryBH, backdropBH string) error {
	_, err := s.db.Exec(
		`UPDATE items SET primary_blurhash = CASE WHEN ? != '' THEN ? ELSE primary_blurhash END, backdrop_blurhash = CASE WHEN ? != '' THEN ? ELSE backdrop_blurhash END WHERE id = ?`,
		primaryBH, primaryBH, backdropBH, backdropBH, NormalizeID(itemID),
	)
	return err
}

// AppendMediaStream adds a newly downloaded external subtitle stream to an item cleanly.
func (s *Store) AppendMediaStream(itemID string, ms MediaStream) (int, error) {
	itemID = NormalizeID(itemID)
	var maxIdx int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(stream_index), -1) FROM media_streams WHERE item_id = ?`, itemID).Scan(&maxIdx)
	nextIdx := maxIdx + 1
	_, err := s.db.Exec(`
		INSERT INTO media_streams(
			item_id, stream_index, stream_type, codec, language, title, display_title,
			width, height, bit_depth, frame_rate, video_range, video_range_type,
			channels, channel_layout, sample_rate,
			is_default, is_forced, hearing_impaired, is_external, external_rel_path
		) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		itemID, nextIdx, ms.StreamType, ms.Codec, ms.Language, ms.Title, ms.DisplayTitle,
		ms.Width, ms.Height, ms.BitDepth, ms.FrameRate, ms.VideoRange, ms.VideoRangeType,
		ms.Channels, ms.ChannelLayout, ms.SampleRate,
		boolInt(ms.IsDefault), boolInt(ms.IsForced), boolInt(ms.HearingImpaired), boolInt(ms.IsExternal), ms.ExternalRelPath,
	)
	return nextIdx, err
}

// ListPeople returns distinct cast/people names across the library.
func (s *Store) ListPeople(searchTerm string, limit int) ([]Person, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT MIN(ip.name), MIN(ip.role), MIN(ip.person_type)
		FROM item_people ip JOIN items i ON i.id = ip.item_id
		WHERE ` + seriesMovieScope
	args := []any{}
	if term := strings.ToLower(strings.TrimSpace(searchTerm)); term != "" {
		q += ` AND ip.name_lower LIKE ?`
		args = append(args, "%"+term+"%")
	}
	q += ` GROUP BY ip.person_id ORDER BY MIN(ip.name_lower) ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Person{}
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.Name, &p.Role, &p.Type); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GenreFilter controls filtering, sorting, and pagination for ListGenres queries.
type GenreFilter struct {
	SearchTerm              string
	NameStartsWith          string
	NameStartsWithOrGreater string
	NameLessThan            string
	SortBy                  string
	SortOrder               string // "Ascending" | "Descending"
	StartIndex              int
	Limit                   int
	AllowedLibraryIDs       []string // empty = all libraries; restricts facets to these libraries
	MaxParentalRating       int      // >0 caps facets to items at or below this parental level
}

// StudioFilter controls filtering, sorting, and pagination for ListStudios queries.
type StudioFilter struct {
	SearchTerm              string
	NameStartsWith          string
	NameStartsWithOrGreater string
	NameLessThan            string
	SortBy                  string
	SortOrder               string // "Ascending" | "Descending"
	StartIndex              int
	Limit                   int
	AllowedLibraryIDs       []string // empty = all libraries; restricts facets to these libraries
	MaxParentalRating       int      // >0 caps facets to items at or below this parental level
}

// PersonFilter controls filtering, sorting, and pagination for ListPeople queries.
type PersonFilter struct {
	SearchTerm         string
	PersonTypes        []string
	ExcludePersonTypes []string
	AppearsInItemID    string
	SortBy             string
	SortOrder          string // "Ascending" | "Descending"
	StartIndex         int
	Limit              int
	AllowedLibraryIDs  []string // empty = all libraries; restricts people to these libraries
	MaxParentalRating  int      // >0 caps people to items at or below this parental level
}

// ListGenresFiltered returns distinct genres matching the filter, sorted.
func (s *Store) ListGenresFiltered(parentID string, f GenreFilter) ([]string, error) {
	genres, _, err := s.ListGenresPaged(parentID, f, false)
	return genres, err
}

// ListGenresPaged returns distinct genres with pagination and total count.
func (s *Store) ListGenresPaged(parentID string, f GenreFilter, withTotal bool) ([]string, int, error) {
	return s.facetNamesPaged("item_genres", "genre", "genre_lower", NormalizeID(parentID), facetFilter{
		searchTerm:              f.SearchTerm,
		nameStartsWith:          f.NameStartsWith,
		nameStartsWithOrGreater: f.NameStartsWithOrGreater,
		nameLessThan:            f.NameLessThan,
		sortOrder:               f.SortOrder,
		startIndex:              f.StartIndex,
		limit:                   f.Limit,
		allowedLibraryIDs:       f.AllowedLibraryIDs,
		maxParentalRating:       f.MaxParentalRating,
	}, withTotal)
}

// ListStudiosFiltered returns distinct studios matching the filter, sorted.
func (s *Store) ListStudiosFiltered(parentID string, f StudioFilter) ([]string, error) {
	studios, _, err := s.ListStudiosPaged(parentID, f, false)
	return studios, err
}

// ListStudiosPaged returns distinct studios with pagination and total count.
func (s *Store) ListStudiosPaged(parentID string, f StudioFilter, withTotal bool) ([]string, int, error) {
	return s.facetNamesPaged("item_studios", "studio", "studio_lower", NormalizeID(parentID), facetFilter{
		searchTerm:              f.SearchTerm,
		nameStartsWith:          f.NameStartsWith,
		nameStartsWithOrGreater: f.NameStartsWithOrGreater,
		nameLessThan:            f.NameLessThan,
		sortOrder:               f.SortOrder,
		startIndex:              f.StartIndex,
		limit:                   f.Limit,
		allowedLibraryIDs:       f.AllowedLibraryIDs,
		maxParentalRating:       f.MaxParentalRating,
	}, withTotal)
}

// facetFilter holds common filtering options for facet name queries.
type facetFilter struct {
	searchTerm              string
	nameStartsWith          string
	nameStartsWithOrGreater string
	nameLessThan            string
	sortOrder               string
	startIndex              int
	limit                   int
	allowedLibraryIDs       []string
	maxParentalRating       int
}

// facetNamesPaged lists distinct facet values with filtering, sorting, and pagination.
// allowedLibraryIDs and maxParentalRating restrict the facet source items to the
// effective user's library and parental scope, so a restricted user never sees
// facet names that only exist in hidden libraries or above their parental cap.
func (s *Store) facetNamesPaged(table, valueCol, lowerCol, parentID string, ff facetFilter, withTotal bool) ([]string, int, error) {
	subWhere := seriesMovieScope
	subArgs := []any{}
	if len(ff.allowedLibraryIDs) > 0 {
		ph := make([]string, len(ff.allowedLibraryIDs))
		for i, lid := range ff.allowedLibraryIDs {
			ph[i] = "?"
			subArgs = append(subArgs, NormalizeID(lid))
		}
		subWhere += ` AND i.library_id IN (` + strings.Join(ph, ",") + `)`
	}
	if ff.maxParentalRating > 0 {
		subWhere += ` AND i.parental_level <= ?`
		subArgs = append(subArgs, ff.maxParentalRating)
	}
	if parentID != "" {
		subWhere += ` AND i.library_id = ?`
		subArgs = append(subArgs, parentID)
	}
	baseWhere := `f.item_id IN (SELECT id FROM items i WHERE ` + subWhere + `)`
	args := append([]any{}, subArgs...)

	where := baseWhere
	if term := strings.ToLower(strings.TrimSpace(ff.searchTerm)); term != "" {
		where += ` AND LOWER(f.` + valueCol + `) LIKE ?`
		args = append(args, "%"+term+"%")
	}
	if sw := strings.ToLower(strings.TrimSpace(ff.nameStartsWith)); sw != "" {
		where += ` AND LOWER(f.` + lowerCol + `) LIKE ?`
		args = append(args, sw+"%")
	}
	if swg := strings.ToLower(strings.TrimSpace(ff.nameStartsWithOrGreater)); swg != "" {
		where += ` AND LOWER(f.` + lowerCol + `) >= ?`
		args = append(args, swg)
	}
	if lt := strings.ToLower(strings.TrimSpace(ff.nameLessThan)); lt != "" {
		where += ` AND LOWER(f.` + lowerCol + `) < ?`
		args = append(args, lt)
	}

	orderDir := "ASC"
	if strings.EqualFold(ff.sortOrder, "Descending") {
		orderDir = "DESC"
	}

	// Count total if requested
	total := 0
	if withTotal {
		countQ := `SELECT COUNT(DISTINCT f.` + lowerCol + `) FROM ` + table + ` f WHERE ` + where
		_ = s.reader().QueryRow(countQ, args...).Scan(&total)
	}

	limit := ff.limit
	if limit <= 0 || limit > 500 {
		limit = 500 // reasonable upper bound to avoid unbounded queries
	}
	startIndex := ff.startIndex
	if startIndex < 0 {
		startIndex = 0
	}

	q := `SELECT MIN(f.` + valueCol + `) FROM ` + table + ` f WHERE ` + where +
		` GROUP BY f.` + lowerCol + ` ORDER BY f.` + lowerCol + ` ` + orderDir +
		` LIMIT ? OFFSET ?`
	args = append(args, limit, startIndex)

	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return nonNilSlice(out), total, rows.Err()
}

// ListPeopleFiltered returns distinct people matching the filter.
func (s *Store) ListPeopleFiltered(f PersonFilter) ([]Person, error) {
	people, _, err := s.ListPeoplePaged(f, false)
	return people, err
}

// ListPeoplePaged returns distinct people with pagination and total count.
// AllowedLibraryIDs and MaxParentalRating restrict the source items to the
// effective user's library and parental scope so a restricted user never sees
// people who only appear in hidden libraries or above their parental cap.
func (s *Store) ListPeoplePaged(f PersonFilter, withTotal bool) ([]Person, int, error) {
	where := `i.kind IN ('Series', 'Movie')`
	args := []any{}

	if len(f.AllowedLibraryIDs) > 0 {
		ph := make([]string, len(f.AllowedLibraryIDs))
		for i, lid := range f.AllowedLibraryIDs {
			ph[i] = "?"
			args = append(args, NormalizeID(lid))
		}
		where += ` AND i.library_id IN (` + strings.Join(ph, ",") + `)`
	}
	if f.MaxParentalRating > 0 {
		where += ` AND i.parental_level <= ?`
		args = append(args, f.MaxParentalRating)
	}

	if term := strings.ToLower(strings.TrimSpace(f.SearchTerm)); term != "" {
		where += ` AND ip.name_lower LIKE ?`
		args = append(args, "%"+term+"%")
	}
	if len(f.PersonTypes) > 0 {
		ph := make([]string, len(f.PersonTypes))
		for i, pt := range f.PersonTypes {
			ph[i] = "?"
			args = append(args, pt)
		}
		where += ` AND ip.person_type IN (` + strings.Join(ph, ",") + `)`
	}
	if len(f.ExcludePersonTypes) > 0 {
		ph := make([]string, len(f.ExcludePersonTypes))
		for i, pt := range f.ExcludePersonTypes {
			ph[i] = "?"
			args = append(args, pt)
		}
		where += ` AND ip.person_type NOT IN (` + strings.Join(ph, ",") + `)`
	}
	if f.AppearsInItemID != "" {
		where += ` AND ip.item_id = ?`
		args = append(args, NormalizeID(f.AppearsInItemID))
	}

	orderDir := "ASC"
	if strings.EqualFold(f.SortOrder, "Descending") {
		orderDir = "DESC"
	}

	// Count total if requested
	total := 0
	if withTotal {
		countQ := `SELECT COUNT(DISTINCT ip.person_id) FROM item_people ip JOIN items i ON i.id = ip.item_id WHERE ` + where
		_ = s.reader().QueryRow(countQ, args...).Scan(&total)
	}

	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	startIndex := f.StartIndex
	if startIndex < 0 {
		startIndex = 0
	}

	q := `SELECT MIN(ip.name), MIN(ip.role), MIN(ip.person_type)
		FROM item_people ip JOIN items i ON i.id = ip.item_id
		WHERE ` + where + `
		GROUP BY ip.person_id ORDER BY MIN(ip.name_lower) ` + orderDir + `
		LIMIT ? OFFSET ?`
	args = append(args, limit, startIndex)

	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Person{}
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.Name, &p.Role, &p.Type); err != nil {
			return nil, 0, err
		}
		out = append(out, p)
	}
	return out, total, rows.Err()
}

// ListStudios returns distinct studios sorted alphabetically.
func (s *Store) ListStudios(parentID string) ([]string, error) {
	studios, err := s.facetNames("item_studios", "studio", "studio_lower", NormalizeID(parentID))
	if err != nil {
		return nil, err
	}
	return nonNilSlice(studios), nil
}

// FindPersonByID resolves a deterministic person ID to its display name with a
// single indexed lookup over item_people.
func (s *Store) FindPersonByID(personID string) string {
	want := NormalizeID(personID)
	if want == "" {
		return ""
	}
	var name string
	_ = s.reader().QueryRow(`SELECT name FROM item_people WHERE person_id = ? LIMIT 1`, want).Scan(&name)
	return name
}

// GetPersonImageURL looks up a cached remote headshot URL for personID via the
// indexed item_people table so /Items/{personId}/Images/Primary can lazy-cache
// actor/voice-actor photos on first view without storing a separate table.
func (s *Store) GetPersonImageURL(personID string) string {
	want := NormalizeID(personID)
	if want == "" {
		return ""
	}
	rows, err := s.reader().Query(`
		SELECT i.people_json
		FROM item_people ip
		JOIN items i ON i.id = ip.item_id
		WHERE ip.person_id = ?
		LIMIT 8`, want)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil || raw == "" || raw == "[]" {
			continue
		}
		var people []Person
		if json.Unmarshal([]byte(raw), &people) != nil {
			continue
		}
		for _, p := range people {
			if p.ImageURL != "" && DeterministicID("person:"+strings.ToLower(p.Name)) == want {
				return p.ImageURL
			}
		}
	}
	return ""
}

// FindRenameTarget locates a surviving/newly-scanned item in the same logical
// slot as old (same series+season+episode for Episodes, or same library+name+year
// for Movies) so watch progress survives file renames, folder flattening, or
// quality upgrades.
func (s *Store) FindRenameTarget(old *Item) string {
	if old == nil {
		return ""
	}
	var newID string
	switch old.Kind {
	case "Episode":
		if old.SeriesID == "" || old.EpisodeNum <= 0 {
			return ""
		}
		_ = s.reader().QueryRow(`
			SELECT id FROM items
			WHERE kind = 'Episode' AND series_id = ? AND season_num = ? AND episode_num = ? AND id != ?
			LIMIT 1`,
			old.SeriesID, old.SeasonNum, old.EpisodeNum, old.ID).Scan(&newID)
	case "Movie":
		if old.LibraryID == "" || old.Name == "" {
			return ""
		}
		_ = s.reader().QueryRow(`
			SELECT id FROM items
			WHERE kind = 'Movie' AND library_id = ? AND lower(name) = lower(?) AND (year = ? OR year = 0 OR ? = 0) AND id != ?
			LIMIT 1`,
			old.LibraryID, old.Name, old.Year, old.Year, old.ID).Scan(&newID)
	}
	return newID
}

// MigrateItemUserData copies per-user watch state, playlist membership, and
// collection membership from oldID to newID before oldID is pruned, so renaming
// or upgrading a file never wipes Continue Watching or Played history.
func (s *Store) MigrateItemUserData(oldID, newID string) error {
	if oldID == "" || newID == "" || oldID == newID {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
		INSERT OR IGNORE INTO user_data (user_id, item_id, played, position_ticks, play_count, is_favorite, last_played_at, hide_from_resume)
		SELECT user_id, ?, played, position_ticks, play_count, is_favorite, last_played_at, hide_from_resume
		FROM user_data WHERE item_id = ?`, newID, oldID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		INSERT OR IGNORE INTO playlist_items (playlist_id, item_id, position)
		SELECT playlist_id, ?, position FROM playlist_items WHERE item_id = ?`, newID, oldID); err != nil {
		return err
	}
	if _, err := tx.Exec(`
		INSERT OR IGNORE INTO collection_items (collection_id, item_id, position)
		SELECT collection_id, ?, position FROM collection_items WHERE item_id = ?`, newID, oldID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) FindStudioByID(studioID string) string {
	return s.findFacetByID("item_studios", "studio", "studio_lower", "studio:", studioID)
}

// FindGenreByID resolves the deterministic genre ID back to its canonical name.
func (s *Store) FindGenreByID(genreID string) string {
	return s.findFacetByID("item_genres", "genre", "genre_lower", "genre:", genreID)
}

// findFacetByID matches the deterministic UUIDv5 of a facet value against the
// distinct values of one facet table. There are tens of genres and studios, so
// comparing short IDs beats unmarshalling every item's JSON.
func (s *Store) findFacetByID(table, valueCol, lowerCol, prefix, rawID string) string {
	want := NormalizeID(rawID)
	if want == "" {
		return ""
	}
	values, err := s.facetNames(table, valueCol, lowerCol, "")
	if err != nil {
		return ""
	}
	for _, v := range values {
		if DeterministicID(prefix+strings.ToLower(v)) == want {
			return v
		}
	}
	return ""
}

// SimilarItems scores candidate Series/Movies by shared genres (+3), studio (+4),
// same library (+2) and decade proximity (+1). Scoring happens in SQLite over the
// normalized facet tables, so no candidate's JSON is ever unmarshalled in Go.
// maxRating > 0 caps candidates at the user's parental level.
func (s *Store) SimilarItems(userID string, base *Item, allowedLibs []string, limit, maxRating int) ([]*Item, error) {
	if limit <= 0 || limit > 30 {
		limit = 12
	}

	q, args := similarItemsQuery(base, allowedLibs, maxRating)
	args = append(args, similarMinScore, limit)
	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, err
	}
	var cands []*Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		cands = append(cands, it)
	}
	rowsErr := rows.Err()
	rows.Close() // Release the reader connection before hydrating user data.
	if rowsErr != nil {
		return nil, rowsErr
	}

	out := make([]*Item, 0, len(cands))
	for _, it := range cands {
		if userID != "" {
			if ud, err := s.GetUserData(userID, it); err == nil {
				it.UserData = ud
			}
		}
		out = append(out, it)
	}
	return out, nil
}

// similarItemsQuery builds the candidate query: shared genres (+3), shared
// studios (+4), same library (+2) and decade proximity (+1). The overlap counts
// come from the normalized facet tables, so no candidate's JSON is unmarshalled.
// The relevance floor is applied to the computed score, which is why candidates
// are scored in a subquery before their full columns are read back.
func similarItemsQuery(base *Item, allowedLibs []string, maxRating int) (string, []any) {
	score := `(CASE WHEN c.library_id = ? THEN 2 ELSE 0 END)`
	args := []any{base.LibraryID}
	// SQLite binds ? left to right over the finished SQL text, and the whole
	// score expression is emitted ahead of the JOIN clauses, so the year
	// placeholders bind before the genre and studio keys. Append them here, in
	// text order, or every later binding shifts by one group and no candidate
	// ever reaches the relevance floor.
	score += ` + (CASE WHEN ? > 0 AND c.year > 0 AND ABS(c.year - ?) <= 5 THEN 1 ELSE 0 END)`
	args = append(args, base.Year, base.Year)
	joins := make([]string, 0, 2)

	if keys := facetKeys(base.Genres); len(keys) > 0 {
		score += ` + 3 * COALESCE(g.n, 0)`
		joins = append(joins, `LEFT JOIN (
			SELECT gg.item_id, COUNT(*) AS n FROM item_genres gg
			WHERE gg.genre_lower IN (`+sqlPlaceholders(len(keys))+`)
			GROUP BY gg.item_id) g ON g.item_id = c.id`)
		for _, k := range keys {
			args = append(args, k)
		}
	}
	if keys := facetKeys(base.Studios); len(keys) > 0 {
		score += ` + 4 * COALESCE(st.n, 0)`
		joins = append(joins, `LEFT JOIN (
			SELECT ss.item_id, COUNT(*) AS n FROM item_studios ss
			WHERE ss.studio_lower IN (`+sqlPlaceholders(len(keys))+`)
			GROUP BY ss.item_id) st ON st.item_id = c.id`)
		for _, k := range keys {
			args = append(args, k)
		}
	}
	where := `c.kind = ? AND c.id != ?`
	args = append(args, base.Kind, base.ID)
	if maxRating > 0 {
		where += ` AND c.parental_level <= ?`
		args = append(args, maxRating)
	}
	if libs := facetKeys(allowedLibs); len(libs) > 0 {
		where += ` AND c.library_id IN (` + sqlPlaceholders(len(libs)) + `)`
		for _, l := range libs {
			args = append(args, NormalizeID(l))
		}
	}

	inner := `SELECT c.id AS cand_id, ` + score + ` AS score FROM items c ` +
		strings.Join(joins, " ") + ` WHERE ` + where
	q := selectItemCols + `
		FROM (` + inner + `) s
		JOIN items i ON i.id = s.cand_id
		WHERE s.score >= ?
		ORDER BY s.score DESC, i.rating DESC
		LIMIT ?`
	return q, args
}

// similarMinScore is the relevance floor a candidate must reach to be recommended.
const similarMinScore = 3

// facetKeys lowercases, trims and de-duplicates facet values for equality lookup.
func facetKeys(values []string) []string {
	pairs := facetPairs(values)
	out := make([]string, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, p.lower)
	}
	return out
}

// GetCounts returns aggregate counts of Movies, Series, Seasons, Episodes and BoxSets.
func (s *Store) GetCounts() (Counts, error) {
	var c Counts
	byKind := map[string]int{}
	rows, err := s.reader().Query(`SELECT kind, COUNT(*) FROM items GROUP BY kind`)
	if err != nil {
		return c, err
	}
	for rows.Next() {
		var kind string
		var cnt int
		if err := rows.Scan(&kind, &cnt); err == nil {
			byKind[kind] = cnt
		}
	}
	rowsErr := rows.Err()
	rows.Close() // Release the reader connection before counting collections.
	if rowsErr != nil {
		return c, rowsErr
	}
	c.MovieCount = byKind["Movie"]
	c.SeriesCount = byKind["Series"]
	c.SeasonCount = byKind["Season"]
	c.EpisodeCount = byKind["Episode"]
	c.BoxSetCount = countRows(s.reader(), `SELECT COUNT(*) FROM collections`)
	return c, nil
}

// countRows returns a single COUNT(*) value, or 0 when the query fails.
func countRows(db *sql.DB, query string, args ...any) int {
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		return 0
	}
	return n
}

func (s *Store) hydrateParentNames(it *Item) {
	if it.SeriesID != "" {
		_ = s.reader().QueryRow(`SELECT name, primary_image_tag FROM items WHERE id = ?`, it.SeriesID).Scan(&it.SeriesName, &it.SeriesPrimaryTag)
	}
	if it.SeasonID != "" {
		_ = s.reader().QueryRow(`SELECT name FROM items WHERE id = ?`, it.SeasonID).Scan(&it.SeasonName)
	}
}

func (s *Store) countChildren(id, kind string) int {
	var n int
	if kind == "Series" {
		_ = s.reader().QueryRow(`SELECT COUNT(*) FROM items WHERE series_id = ? AND kind = 'Season'`, id).Scan(&n)
	} else if kind == "Season" {
		_ = s.reader().QueryRow(`SELECT COUNT(*) FROM items WHERE season_id = ? AND kind = 'Episode'`, id).Scan(&n)
	}
	return n
}

const selectItemCols = `
SELECT i.id, i.library_id, i.parent_id, i.series_id, i.season_id, i.kind,
       i.name, i.sort_name, i.original_title, i.rel_path, i.size_bytes, i.mtime_unix,
       i.year, i.season_num, i.episode_num, i.episode_end_num,
       i.overview, i.tagline, i.genres_json, i.studios_json, i.tags_json, i.rating, i.official_rating,
       i.status, i.premiere_date, i.provider_ids_json, i.runtime_ticks, i.container,
       i.probed, i.metadata_fetched, i.primary_image_tag, i.backdrop_image_tag, i.thumb_image_tag, i.logo_image_tag,
       i.primary_blurhash, i.backdrop_blurhash,
       i.primary_image_width, i.primary_image_height, i.backdrop_image_width, i.backdrop_image_height,
       i.thumb_url, i.chapters_json, i.segments_json, i.segments_fetched, i.people_json, i.versions_json,
       i.created_at, i.updated_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanItem(r rowScanner) (*Item, error) {
	var it Item
	var genresJSON, studiosJSON, tagsJSON, provJSON string
	var chaptersJSON, segmentsJSON, peopleJSON, versionsJSON string
	var probedInt, metaInt, segFetchedInt int
	err := r.Scan(
		&it.ID, &it.LibraryID, &it.ParentID, &it.SeriesID, &it.SeasonID, &it.Kind,
		&it.Name, &it.SortName, &it.OriginalTitle, &it.RelPath, &it.SizeBytes, &it.MtimeUnix,
		&it.Year, &it.SeasonNum, &it.EpisodeNum, &it.EpisodeEndNum,
		&it.Overview, &it.Tagline, &genresJSON, &studiosJSON, &tagsJSON, &it.Rating, &it.OfficialRating,
		&it.Status, &it.PremiereDate, &provJSON, &it.RuntimeTicks, &it.Container,
		&probedInt, &metaInt, &it.PrimaryImageTag, &it.BackdropImageTag, &it.ThumbImageTag, &it.LogoImageTag,
		&it.PrimaryBlurHash, &it.BackdropBlurHash,
		&it.PrimaryImageWidth, &it.PrimaryImageHeight, &it.BackdropImageWidth, &it.BackdropImageHeight,
		&it.ThumbURL, &chaptersJSON, &segmentsJSON, &segFetchedInt, &peopleJSON, &versionsJSON,
		&it.CreatedAt, &it.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	it.Probed = probedInt != 0
	it.MetadataFetched = metaInt != 0
	it.SegmentsFetched = segFetchedInt != 0
	_ = json.Unmarshal([]byte(genresJSON), &it.Genres)
	_ = json.Unmarshal([]byte(studiosJSON), &it.Studios)
	_ = json.Unmarshal([]byte(tagsJSON), &it.Tags)
	_ = json.Unmarshal([]byte(provJSON), &it.ProviderIDs)
	_ = json.Unmarshal([]byte(chaptersJSON), &it.Chapters)
	_ = json.Unmarshal([]byte(segmentsJSON), &it.Segments)
	_ = json.Unmarshal([]byte(peopleJSON), &it.People)
	_ = json.Unmarshal([]byte(versionsJSON), &it.Versions)
	if it.Genres == nil {
		it.Genres = []string{}
	}
	if it.Studios == nil {
		it.Studios = []string{}
	}
	if it.Tags == nil {
		it.Tags = []string{}
	}
	if it.ProviderIDs == nil {
		it.ProviderIDs = map[string]string{}
	}
	if it.Chapters == nil {
		it.Chapters = []Chapter{}
	}
	if it.Segments == nil {
		it.Segments = []MediaSegment{}
	}
	if it.People == nil {
		it.People = []Person{}
	}
	if it.Versions == nil {
		it.Versions = []MediaVersion{}
	}
	return &it, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// appendNonEmpty merges the multi-value filter with its legacy single-value
// counterpart so both spellings produce one OR group.
func appendNonEmpty(values []string, legacy string) []string {
	out := make([]string, 0, len(values)+1)
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	if legacy = strings.TrimSpace(legacy); legacy != "" {
		out = append(out, legacy)
	}
	return out
}

// facetIn builds "the item carries one of these facet values" as an IN subquery
// over a normalized facet table. The subquery is what drives the scan, so SQLite
// seeks the (value, item_id) lookup index instead of scanning every item's JSON.
// Values are matched case-insensitively, like the JSON LIKE matching it replaces.
func facetIn(table, column string, values []string, args *[]any) string {
	ph := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "" {
			continue
		}
		ph = append(ph, "?")
		*args = append(*args, v)
	}
	if len(ph) == 0 {
		return "1"
	}
	return "i.id IN (SELECT item_id FROM " + table + " WHERE " + column + " IN (" + strings.Join(ph, ",") + "))"
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func nonNilChapters(c []Chapter) []Chapter {
	if c == nil {
		return []Chapter{}
	}
	return c
}

func nonNilSegments(s []MediaSegment) []MediaSegment {
	if s == nil {
		return []MediaSegment{}
	}
	return s
}

func nonNilPeople(p []Person) []Person {
	if p == nil {
		return []Person{}
	}
	return p
}

func nonNilVersions(v []MediaVersion) []MediaVersion {
	if v == nil {
		return []MediaVersion{}
	}
	return v
}
