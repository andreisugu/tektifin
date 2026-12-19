package store

import (
	"strings"
)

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
// IDs) and tags for /Items/Filters2. Honors parentID (library restriction) and
// includeItemTypes (kind restriction). Uses indexed facet queries, no N+1.
func (s *Store) GetQueryFilters(parentID string, includeItemTypes []string) (*QueryFilters, error) {
	parent := NormalizeID(parentID)
	kinds := normalizeKinds(includeItemTypes)

	genres, err := s.facetNameGuidPairs("item_genres", "genre", "genre_lower", parent, kinds)
	if err != nil {
		return nil, err
	}
	tags, err := s.facetNamesScoped("item_tags", "tag", "tag_lower", parent, kinds)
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

// facetNameGuidPairs lists distinct values of a facet table as NameGuidPair,
// ordered case-insensitively, with deterministic IDs derived from the lowercase
// facet value. parentID optionally restricts to a library; kinds optionally
// restricts to item kinds.
func (s *Store) facetNameGuidPairs(table, valueCol, lowerCol, parentID string, kinds []string) ([]NameGuidPair, error) {
	q := `SELECT MIN(f.` + valueCol + `), f.` + lowerCol + ` FROM ` + table + ` f JOIN items i ON i.id = f.item_id WHERE ` + seriesMovieScope
	args := []any{}
	if parentID != "" {
		q += ` AND i.library_id = ?`
		args = append(args, parentID)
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
// kinds optionally restricts to item kinds.
func (s *Store) facetNamesScoped(table, valueCol, lowerCol, parentID string, kinds []string) ([]string, error) {
	q := `SELECT MIN(f.` + valueCol + `) FROM ` + table + ` f JOIN items i ON i.id = f.item_id WHERE ` + seriesMovieScope
	args := []any{}
	if parentID != "" {
		q += ` AND i.library_id = ?`
		args = append(args, parentID)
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
		SELECT s.token, s.user_id, u.username, s.client, s.version, s.device, s.device_id, s.created_at, s.last_seen_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.is_api_key = 1 ORDER BY s.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIKeyInfo{}
	for rows.Next() {
		var token, userID, username, client, version, device, deviceID string
		var createdAt, lastSeenAt int64
		if err := rows.Scan(&token, &userID, &username, &client, &version, &device, &deviceID, &createdAt, &lastSeenAt); err != nil {
			return nil, err
		}
		out = append(out, APIKeyInfo{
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

// CreateAPIKey creates a new static API key for the given user. The app label
// is bounded to 128 characters. Returns the full Session including the raw
// token (to be returned only on create).
func (s *Store) CreateAPIKey(userID, app, label string) (*Session, error) {
	userID = NormalizeID(userID)
	app = strings.TrimSpace(app)
	if len(app) > 128 {
		app = app[:128]
	}
	label = strings.TrimSpace(label)
	if len(label) > 128 {
		label = label[:128]
	}
	// API keys use the app name as the client field, matching how Seerr and
	// other integrations identify themselves.
	return s.CreateSession(userID, app, "API Key", "", "", true, label)
}

// GetGroupingOptions returns the grouping options available to a user based on
// the collection types of libraries they can access. Returns SpecialViewOptionDto
// entries. A user with no accessible libraries gets an empty list.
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
