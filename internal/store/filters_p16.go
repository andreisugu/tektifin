package store

import (
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// ErrAppTooLong is returned when the app name exceeds the maximum length.
var ErrAppTooLong = errors.New("app name exceeds maximum length of 128 characters")

// ErrLabelTooLong is returned when the label exceeds the maximum length.
var ErrLabelTooLong = errors.New("label exceeds maximum length of 128 characters")

// MaxAPIKeyFieldLength is the maximum allowed length for app name and label.
const MaxAPIKeyFieldLength = 128

// NameGuidPair mirrors Jellyfin's NameGuidPair DTO used by /Items/Filters2.
type NameGuidPair struct {
	Id   string `json:"Id"`
	Name string `json:"Name"`
}

// QueryFilters mirrors Jellyfin's QueryFilters DTO for /Items/Filters2.
// Official 10.10.7 shape: Genres as NameGuidPair[], Tags as string[].
type QueryFilters struct {
	Genres []NameGuidPair `json:"Genres"`
	Tags   []string       `json:"Tags"`
}

// APIKeyInfo represents one API key row with joined user information.
// Token is never exposed; TokenID is the opaque non-secret identifier.
type APIKeyInfo struct {
	ID               int64  `json:"Id"`
	TokenID          string `json:"TokenId"`
	UserID           string `json:"UserId"`
	UserName         string `json:"UserName"`
	AppName          string `json:"AppName"`
	AppVersion       string `json:"AppVersion"`
	DeviceName       string `json:"DeviceName"`
	DeviceID         string `json:"DeviceId"`
	DateCreated      int64  `json:"DateCreated"`
	DateLastActivity int64  `json:"DateLastActivity"`
	IsActive         bool   `json:"IsActive"`
}

// GroupingOption mirrors Jellyfin's SpecialViewOptionDto for /UserViews/GroupingOptions.
type GroupingOption struct {
	Id   string `json:"Id"`
	Name string `json:"Name"`
}

// GetQueryFilters returns distinct genres (as NameGuidPair with deterministic
// IDs) and tags for /Items/Filters2, scoped to the target user's accessible
// libraries and parental rating. Honors userID (library/rating ACLs), parentID
// (library restriction), and includeItemTypes (kind restriction). Uses indexed
// facet queries, no N+1.
func (s *Store) GetQueryFilters(userID, parentID string, includeItemTypes []string) (*QueryFilters, error) {
	// Resolve the target user's library and parental-rating ACLs.
	var userLibIDs []string
	maxParentalRating := 0
	if userID != "" {
		u, err := s.GetUserByID(userID)
		if err != nil {
			return nil, err
		}
		if u != nil {
			userLibIDs = u.EnabledLibraries
			maxParentalRating = u.MaxParentalRating
		}
	}

	parent := NormalizeID(parentID)
	kinds := normalizeKinds(includeItemTypes)

	genres, err := s.facetNameGuidPairsScoped("item_genres", "genre", "genre_lower", parent, kinds, userLibIDs, maxParentalRating)
	if err != nil {
		return nil, err
	}
	tags, err := s.facetNamesScoped("item_tags", "tag", "tag_lower", parent, kinds, userLibIDs, maxParentalRating)
	if err != nil {
		return nil, err
	}
	return &QueryFilters{Genres: genres, Tags: tags}, nil
}

// normalizeKinds trims and lowercases includeItemTypes values for SQL matching.
func normalizeKinds(includeItemTypes []string) []string {
	out := make([]string, 0, len(includeItemTypes))
	for _, k := range includeItemTypes {
		k = strings.TrimSpace(k)
		if k != "" {
			out = append(out, strings.ToLower(k))
		}
	}
	return out
}

// facetNameGuidPairsScoped lists distinct values of a facet table as NameGuidPair,
// ordered case-insensitively, with deterministic IDs derived from the lowercase
// facet value. parentID optionally restricts to a library; kinds optionally
// restricts to item kinds; userLibIDs optionally restricts to the user's
// enabled libraries (empty = no library restriction).
func (s *Store) facetNameGuidPairsScoped(table, valueCol, lowerCol, parentID string, kinds []string, userLibIDs []string, maxParentalRating int) ([]NameGuidPair, error) {
	q := `SELECT MIN(f.` + valueCol + `), f.` + lowerCol + ` FROM ` + table + ` f JOIN items i ON i.id = f.item_id WHERE ` + seriesMovieScope
	args := []any{}
	if parentID != "" {
		q += ` AND i.library_id = ?`
		args = append(args, parentID)
	}
	if len(userLibIDs) > 0 {
		q += ` AND i.library_id IN (` + placeholders(len(userLibIDs)) + `)`
		for _, id := range userLibIDs {
			args = append(args, NormalizeID(id))
		}
	}
	if maxParentalRating > 0 {
		q += ` AND i.parental_level <= ?`
		args = append(args, maxParentalRating)
	}
	if len(kinds) > 0 {
		q += ` AND LOWER(i.kind) IN (` + placeholders(len(kinds)) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	q += ` GROUP BY f.` + lowerCol + ` ORDER BY f.` + lowerCol + ` ASC`
	rows, err := s.reader().Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []NameGuidPair{}
	for rows.Next() {
		var name, lower string
		if err := rows.Scan(&name, &lower); err != nil {
			return nil, err
		}
		out = append(out, NameGuidPair{
			Id:   DeterministicID("genre:" + lower),
			Name: name,
		})
	}
	return out, rows.Err()
}

// facetNamesScoped lists distinct values of a facet table as plain strings,
// ordered case-insensitively. parentID optionally restricts to a library;
// kinds optionally restricts to item kinds; userLibIDs optionally restricts
// to the user's enabled libraries (empty = no library restriction).
func (s *Store) facetNamesScoped(table, valueCol, lowerCol, parentID string, kinds []string, userLibIDs []string, maxParentalRating int) ([]string, error) {
	q := `SELECT MIN(f.` + valueCol + `) FROM ` + table + ` f JOIN items i ON i.id = f.item_id WHERE ` + seriesMovieScope
	args := []any{}
	if parentID != "" {
		q += ` AND i.library_id = ?`
		args = append(args, parentID)
	}
	if len(userLibIDs) > 0 {
		q += ` AND i.library_id IN (` + placeholders(len(userLibIDs)) + `)`
		for _, id := range userLibIDs {
			args = append(args, NormalizeID(id))
		}
	}
	if maxParentalRating > 0 {
		q += ` AND i.parental_level <= ?`
		args = append(args, maxParentalRating)
	}
	if len(kinds) > 0 {
		q += ` AND LOWER(i.kind) IN (` + placeholders(len(kinds)) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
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

// placeholders builds a comma-separated list of ? for SQL IN clauses.
func placeholders(n int) string {
	if n <= 0 {
		return "''"
	}
	parts := make([]string, n)
	for i := range parts {
		parts[i] = "?"
	}
	return strings.Join(parts, ",")
}

// ListAPIKeysJoined returns all static API keys with joined user information
// in a single indexed query (no per-key user lookups).
func (s *Store) ListAPIKeysJoined() ([]APIKeyInfo, error) {
	rows, err := s.reader().Query(`
		SELECT s.rowid, s.token, s.user_id, u.username, s.client, s.version, s.device, s.device_id, s.created_at, s.last_seen_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.is_api_key = 1 ORDER BY s.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKeyInfo{}
	for rows.Next() {
		var id int64
		var token, userID, username, client, version, device, deviceID string
		var createdAt, lastSeenAt int64
		if err := rows.Scan(&id, &token, &userID, &username, &client, &version, &device, &deviceID, &createdAt, &lastSeenAt); err != nil {
			return nil, err
		}
		out = append(out, APIKeyInfo{
			ID:               id,
			TokenID:          TokenID(token),
			UserID:           userID,
			UserName:         username,
			AppName:          client,
			AppVersion:       version,
			DeviceName:       device,
			DeviceID:         deviceID,
			DateCreated:      createdAt,
			DateLastActivity: lastSeenAt,
			IsActive:         true,
		})
	}
	return out, rows.Err()
}

// APIKeyRowID returns the stable SQLite rowid published as AuthenticationInfo.Id.
func (s *Store) APIKeyRowID(token string) (int64, error) {
	var id int64
	err := s.reader().QueryRow(`SELECT rowid FROM sessions WHERE token = ? AND is_api_key = 1`, token).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, ErrNotFound
	}
	return id, err
}

// DeleteAPIKeyP16 revokes by the published numeric rowid, with TokenID and raw
// token fallback for compatibility with the existing admin console.
func (s *Store) DeleteAPIKeyP16(idOrToken string) error {
	idOrToken = strings.TrimSpace(idOrToken)
	if id, err := strconv.ParseInt(idOrToken, 10, 64); err == nil && id > 0 {
		res, err := s.db.Exec(`DELETE FROM sessions WHERE rowid = ? AND is_api_key = 1`, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
	}
	return s.DeleteAPIKeyByID(idOrToken)
}

// CreateAPIKey creates a new static API key for the given user. The app name
// and label are bounded to 128 characters; overlong values return ErrAppTooLong
// or ErrLabelTooLong instead of being silently truncated.
// Returns the full Session including the raw token (to be returned only on create).
func (s *Store) CreateAPIKey(userID, app, label string) (*Session, error) {
	userID = NormalizeID(userID)
	app = strings.TrimSpace(app)
	if app == "" {
		return nil, errors.New("app name cannot be empty")
	}
	if len(app) > MaxAPIKeyFieldLength {
		return nil, ErrAppTooLong
	}
	label = strings.TrimSpace(label)
	if len(label) > MaxAPIKeyFieldLength {
		return nil, ErrLabelTooLong
	}
	// API keys use the app name as the client field, matching how Seerr and
	// other integrations identify themselves.
	return s.CreateSession(userID, app, "API Key", "", "", true, label)
}

// GetGroupingOptions returns the grouping options available to a user based on
// the collection types of libraries they can access. Returns SpecialViewOptionDto
// entries. A user with no accessible libraries gets an empty list.
//
// PROBE-NEEDED: The exact grouping options returned by official Jellyfin for
// each collection type combination has not been verified against a live server.
// The current mapping (Series/Season for tvshows, None fallback) is a
// conservative static approximation.
func (s *Store) GetGroupingOptions(userID string) ([]GroupingOption, error) {
	u, err := s.GetUserByID(userID)
	if err != nil {
		return nil, err
	}
	libs, err := s.ListLibraries()
	if err != nil {
		return nil, err
	}
	// Determine which collection types the user can access.
	seenTypes := map[string]bool{}
	for _, l := range libs {
		if u != nil && !u.CanAccessLibrary(l.ID) {
			continue
		}
		seenTypes[strings.ToLower(l.CollectionType)] = true
	}
	// Build grouping options from accessible collection types.
	// Jellyfin groups TV shows by Series/Season; movies have no grouping.
	// This is a conservative static mapping; live probe needed for exact parity.
	out := []GroupingOption{}
	if seenTypes["tvshows"] {
		out = append(out,
			GroupingOption{Id: "Series", Name: "Series"},
			GroupingOption{Id: "Season", Name: "Season"},
		)
	}
	if len(out) == 0 {
		// Always include a "None" option when any library is accessible.
		if len(libs) > 0 {
			out = append(out, GroupingOption{Id: "None", Name: "None"})
		}
	}
	return out, nil
}
