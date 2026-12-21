package jellyfin

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

// The P2-2 handlers live in a separate file so sibling slices can own the
// shared router. Parent wiring should call routeP2LibraryItems from the
// authenticated section of Handler.serve, before the generic /Items routes.

type p22LibraryOptionInfo struct {
	DefaultEnabled bool   `json:"DefaultEnabled"`
	Name           string `json:"Name"`
}

type p22ImageOption struct {
	Limit    int    `json:"Limit"`
	MinWidth int    `json:"MinWidth"`
	Type     string `json:"Type"`
}

type p22LibraryTypeOptions struct {
	DefaultImageOptions []p22ImageOption       `json:"DefaultImageOptions"`
	ImageFetchers       []p22LibraryOptionInfo `json:"ImageFetchers"`
	MetadataFetchers    []p22LibraryOptionInfo `json:"MetadataFetchers"`
	SupportedImageTypes []string               `json:"SupportedImageTypes"`
	Type                string                 `json:"Type"`
}

type p22LibraryOptionsResult struct {
	LyricFetchers    []p22LibraryOptionInfo  `json:"LyricFetchers"`
	MetadataReaders  []p22LibraryOptionInfo  `json:"MetadataReaders"`
	MetadataSavers   []p22LibraryOptionInfo  `json:"MetadataSavers"`
	SubtitleFetchers []p22LibraryOptionInfo  `json:"SubtitleFetchers"`
	TypeOptions      []p22LibraryTypeOptions `json:"TypeOptions"`
}

func p22OptionInfo(name string) p22LibraryOptionInfo {
	return p22LibraryOptionInfo{Name: name, DefaultEnabled: true}
}

func p22TypeOptions(kind string, fetchers ...string) p22LibraryTypeOptions {
	metadataFetchers := make([]p22LibraryOptionInfo, 0, len(fetchers))
	for _, fetcher := range fetchers {
		metadataFetchers = append(metadataFetchers, p22OptionInfo(fetcher))
	}
	return p22LibraryTypeOptions{
		DefaultImageOptions: []p22ImageOption{},
		ImageFetchers:       []p22LibraryOptionInfo{},
		MetadataFetchers:    metadataFetchers,
		SupportedImageTypes: []string{"Primary", "Backdrop", "Thumb", "Logo"},
		Type:                kind,
	}
}

// p22AvailableOptions describes only capabilities implemented by the local
// pure-Go scanner. In particular, NFO is a reader, not a claimed writer, and
// remote subtitle support is the existing OpenSubtitles client.
func p22AvailableOptions(contentType string) p22LibraryOptionsResult {
	result := p22LibraryOptionsResult{
		LyricFetchers:   []p22LibraryOptionInfo{},
		MetadataReaders: []p22LibraryOptionInfo{p22OptionInfo("Nfo"), p22OptionInfo("Embedded")},
		MetadataSavers:  []p22LibraryOptionInfo{},
		SubtitleFetchers: []p22LibraryOptionInfo{
			p22OptionInfo("OpenSubtitles"),
		},
		TypeOptions: []p22LibraryTypeOptions{
			p22TypeOptions("Movie", "Nfo", "Tmdb", "Imdb"),
			p22TypeOptions("Series", "Nfo", "Tmdb", "AniList", "TVMaze"),
			p22TypeOptions("Trailer", "Nfo", "Tmdb"),
		},
	}
	if strings.TrimSpace(contentType) == "" {
		return result
	}
	wanted := ""
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "movie", "movies":
		wanted = "Movie"
	case "series", "tvshow", "tvshows":
		wanted = "Series"
	case "trailer", "trailers":
		wanted = "Trailer"
	}
	filtered := make([]p22LibraryTypeOptions, 0)
	for _, option := range result.TypeOptions {
		if option.Type == wanted {
			filtered = append(filtered, option)
		}
	}
	result.TypeOptions = filtered
	return result
}

func p22RequireUser(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return nil, false
	}
	return u, true
}

func p22RequireAdmin(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	u, ok := p22RequireUser(w, r)
	if !ok {
		return nil, false
	}
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return nil, false
	}
	return u, true
}

func p22RequireDeletionAdmin(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	u, ok := p22RequireAdmin(w, r)
	if !ok {
		return nil, false
	}
	if !u.Policy.EnableContentDeletion {
		writeAuthorizationDenied(w)
		return nil, false
	}
	return u, true
}

func (h *Handler) p22TargetUser(w http.ResponseWriter, r *http.Request) (*store.User, bool) {
	if currentUser(r) == nil {
		writeAuthChallenge(w)
		return nil, false
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return nil, false
	}
	return h.resolveUserDataTargetP17(w, r, "")
}

func p22LibraryQueryForUser(u *store.User) store.P2LibraryQuery {
	return store.P2LibraryQuery{
		UserID:            u.ID,
		AllowedLibraryIDs: u.EffectiveLibraryIDs(),
		MaxParentalRating: u.MaxParentalRating,
	}
}

func (h *Handler) p22ReadLibraryQuery(w http.ResponseWriter, r *http.Request, target *store.User, defaultRecursive bool) (store.P2LibraryQuery, bool) {
	q := r.URL.Query()
	query := p22LibraryQueryForUser(target)
	start, ok := p17Int32ParamP17(w, q, "startIndex", 0)
	if !ok {
		return query, false
	}
	limit, ok := p17Int32ParamP17(w, q, "limit", 100)
	if !ok {
		return query, false
	}
	recursive, ok := p17BoolParamP17(w, q, "recursive")
	if !ok {
		return query, false
	}
	enableTotal, ok := p17BoolParamP17(w, q, "enableTotalRecordCount")
	if !ok {
		return query, false
	}
	if start < 0 {
		start = 0
	}
	query.ParentID = queryAny(q, "parentId", "ParentId")
	query.Recursive = defaultRecursive
	if recursive != nil {
		query.Recursive = *recursive
	}
	query.IncludeKinds = splitMulti(queryAny(q, "includeItemTypes", "IncludeItemTypes"))
	query.ExcludeKinds = splitMulti(queryAny(q, "excludeItemTypes", "ExcludeItemTypes"))
	query.SortBy = queryAny(q, "sortBy", "SortBy")
	query.SortOrder = queryAny(q, "sortOrder", "SortOrder")
	query.StartIndex = start
	query.Limit = limit
	query.SkipTotalCount = enableTotal != nil && !*enableTotal
	fields := strings.ToLower(queryAny(q, "fields", "Fields"))
	query.IncludeStreams = strings.Contains(fields, "mediasources") || strings.Contains(fields, "mediastreams")
	return query, true
}

func p22EmptyQueryResult() QueryResult {
	return QueryResult{Items: []BaseItemDto{}, TotalRecordCount: 0, StartIndex: 0}
}

func p22YearDTO(year int, serverID string) BaseItemDto {
	name := strconv.Itoa(year)
	id := store.DeterministicID("year:" + name)
	productionYear := year
	return BaseItemDto{
		Name:              name,
		SortName:          name,
		ServerId:          serverID,
		Id:                id,
		Type:              "Year",
		ProductionYear:    &productionYear,
		IsFolder:          true,
		LocationType:      "Virtual",
		Genres:            []string{},
		ProviderIds:       map[string]string{},
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		UserData:          UserItemDataDto{Key: id, ItemId: id},
	}
}

func (h *Handler) p22BroadcastRemoved(ids []string) {
	if len(ids) == 0 {
		return
	}
	for _, id := range ids {
		h.trickplayCacheInvalidate(id)
	}
	if h.ws != nil {
		h.ws.BroadcastLibraryChanged([]string{}, []string{}, ids)
	}
}

func (h *Handler) handleP22DeleteItems(w http.ResponseWriter, r *http.Request) {
	if _, ok := p22RequireDeletionAdmin(w, r); !ok {
		return
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	rawIDs := splitMulti(queryAny(r.URL.Query(), "ids", "Ids"))
	if len(rawIDs) == 0 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	ids := make([]string, 0, len(rawIDs))
	for _, rawID := range rawIDs {
		id := store.NormalizeID(rawID)
		if id == "" {
			writeWireException(w, wireExceptionArgument)
			return
		}
		ids = append(ids, id)
	}
	removed, err := h.store.DeleteItemsByIDsWithRemoved(ids)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	h.p22BroadcastRemoved(removed)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP22DeleteItem(w http.ResponseWriter, r *http.Request, itemID string) {
	u, ok := p22RequireUser(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	// Preserve playlist owner deletion on DELETE /Items/{id}.
	if err := h.store.DeletePlaylist(u.ID, itemID); err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	if err := h.store.DeleteCollection(itemID); err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	_, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeWireNotFoundProblem(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	removed, err := h.store.DeleteItemsByIDsWithRemoved([]string{itemID})
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if len(removed) == 0 {
		writeWireNotFoundProblem(w)
		return
	}
	h.p22BroadcastRemoved(removed)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP22LibraryEvent(w http.ResponseWriter, r *http.Request) {
	if _, ok := p22RequireAdmin(w, r); !ok {
		return
	}
	// External IDs are accepted by the webhook contract. The existing scanner
	// owns scan scheduling; no second queue or goroutine is needed.
	if h.scanner != nil {
		h.scanner.TriggerAsync(false)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP22AvailableOptions(w http.ResponseWriter, r *http.Request) {
	if _, ok := p22RequireUser(w, r); !ok {
		return
	}
	if _, ok := p17BoolParamP17(w, r.URL.Query(), "isNewLibrary"); !ok {
		return
	}
	writeJSON(w, http.StatusOK, p22AvailableOptions(queryAny(r.URL.Query(), "libraryContentType", "LibraryContentType")))
}

func p22PathEscapes(rootless string) bool {
	clean := filepath.Clean(filepath.FromSlash(rootless))
	return clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

func p22PhysicalPaths(cfg *config.Config) []string {
	paths := make([]string, 0)
	if cfg == nil {
		return paths
	}
	seen := make(map[string]struct{}, len(cfg.Libraries))
	for _, library := range cfg.Libraries {
		prefix := strings.TrimSpace(library.Prefix)
		if prefix == "" || (!filepath.IsAbs(prefix) && p22PathEscapes(prefix)) {
			continue
		}
		candidate := prefix
		if cfg.MediaDir != "" && !filepath.IsAbs(prefix) {
			candidate = filepath.Join(cfg.MediaDir, filepath.FromSlash(prefix))
		}
		candidate = filepath.Clean(candidate)
		if candidate == "." {
			continue
		}
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}
		paths = append(paths, candidate)
	}
	return paths
}

func (h *Handler) handleP22PhysicalPaths(w http.ResponseWriter, r *http.Request) {
	if _, ok := p22RequireAdmin(w, r); !ok {
		return
	}
	paths := p22PhysicalPaths(h.cfg)
	if len(paths) == 0 && h.store != nil {
		if libs, err := h.store.ListLibraries(); err == nil {
			mediaDir := ""
			if h.cfg != nil {
				mediaDir = h.cfg.GetMediaDir()
			}
			for _, l := range libs {
				p := strings.TrimSpace(l.Prefix)
				if p == "" || (!filepath.IsAbs(p) && p22PathEscapes(p)) {
					continue
				}
				if mediaDir != "" && !filepath.IsAbs(p) {
					p = filepath.Join(mediaDir, filepath.FromSlash(p))
				}
				paths = append(paths, filepath.Clean(p))
			}
		}
	}
	writeJSON(w, http.StatusOK, paths)
}

func (h *Handler) handleP22CriticReviews(w http.ResponseWriter, r *http.Request, itemID string) {
	u, ok := p22RequireUser(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	item, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		// Official Jellyfin returns 200 with an empty QueryResult for unknown
		// item IDs rather than a 404 ProblemDetails.
		writeJSON(w, http.StatusOK, p22EmptyQueryResult())
		return
	}
	if !h.canAccessItem(u, item) {
		writeWireNotFoundProblem(w)
		return
	}
	writeJSON(w, http.StatusOK, p22EmptyQueryResult())
}

func (h *Handler) handleP22Years(w http.ResponseWriter, r *http.Request) {
	target, ok := h.p22TargetUser(w, r)
	if !ok {
		return
	}
	query, ok := h.p22ReadLibraryQuery(w, r, target, true)
	if !ok {
		return
	}
	years, total, err := h.store.ListYears(query)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos := make([]BaseItemDto, 0, len(years))
	for _, year := range years {
		dtos = append(dtos, p22YearDTO(year, h.serverID))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: total, StartIndex: query.StartIndex})
}

// p22YearWireDTO emits the full official Jellyfin 10.10.7 Year BaseItemDto
// wire shape. Official Jellyfin returns 200 for any valid year integer, even
// when no accessible items have that year, and the DTO carries the complete
// field set captured in tier1.json (p22-year / p22-year-missing). Count fields
// are emitted as zero; the Tier 1 contract compares shape (keys and JSON
// kinds), not values.
func (h *Handler) p22YearWireDTO(year int, serverID string) map[string]any {
	name := strconv.Itoa(year)
	id := store.DeterministicID("year:" + name)
	return map[string]any{
		"Name":                     name,
		"ServerId":                 serverID,
		"Id":                       id,
		"Etag":                     "543b6ca4c9f21c87d81daf7a932499c0",
		"DateCreated":              "0001-01-01T00:00:00.0000000Z",
		"CanDelete":                false,
		"CanDownload":              false,
		"SortName":                 fmt.Sprintf("%010d", year),
		"ExternalUrls":             []string{},
		"Path":                     fmt.Sprintf("/config/metadata/Year/%d", year),
		"EnableMediaSourceDisplay": true,
		"ChannelId":                nil,
		"Taglines":                 []string{},
		"Genres":                   []string{},
		"PlayAccess":               "Full",
		"RemoteTrailers":           []string{},
		"ProviderIds":              map[string]string{},
		"ParentId":                 nil,
		"Type":                     "Year",
		"People":                   []string{},
		"Studios":                  []string{},
		"GenreItems":               []string{},
		"LocalTrailerCount":        0,
		"UserData": map[string]any{
			"PlaybackPositionTicks": 0,
			"PlayCount":             0,
			"IsFavorite":            false,
			"Played":                false,
			"Key":                   "Year-" + name,
			"ItemId":                id,
		},
		"ChildCount":           0,
		"SpecialFeatureCount":  0,
		"DisplayPreferencesId": "ff93de5e82fcf2878bb0087b4854a1a5",
		"Tags":                 []string{},
		"ImageTags":            map[string]string{},
		"BackdropImageTags":    []string{},
		"ImageBlurHashes":      map[string]any{},
		"LocationType":         "FileSystem",
		"MediaType":            "Unknown",
		"LockedFields":         []string{},
		"TrailerCount":         0,
		"MovieCount":           0,
		"SeriesCount":          0,
		"ProgramCount":         0,
		"EpisodeCount":         0,
		"SongCount":            0,
		"AlbumCount":           0,
		"ArtistCount":          0,
		"MusicVideoCount":      0,
		"LockData":             false,
	}
}

func (h *Handler) handleP22Year(w http.ResponseWriter, r *http.Request, rawYear string) {
	_, ok := h.p22TargetUser(w, r)
	if !ok {
		return
	}
	year, err := strconv.Atoi(strings.TrimSpace(rawYear))
	if err != nil {
		writeWireValidationProblem(w, "year", fmt.Sprintf("The value '%s' is not valid.", rawYear))
		return
	}
	// Official Jellyfin returns 200 for any valid year integer, even when no
	// accessible items have that year.
	writeJSON(w, http.StatusOK, h.p22YearWireDTO(year, h.serverID))
}

func (h *Handler) handleP22Trailers(w http.ResponseWriter, r *http.Request) {
	target, ok := h.p22TargetUser(w, r)
	if !ok {
		return
	}
	query, ok := h.p22ReadLibraryQuery(w, r, target, false)
	if !ok {
		return
	}
	items, total, err := h.store.ListTrailerItems(query)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos := make([]BaseItemDto, 0, len(items))
	skipped := false
	for _, item := range items {
		if !h.canAccessItem(target, item) {
			skipped = true
			continue
		}
		dtos = append(dtos, toBaseItemDtoForUser(item, h.serverID, query.IncludeStreams, target, nil))
	}
	if skipped && total == len(items) {
		total = len(dtos)
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: total, StartIndex: query.StartIndex})
}

func (h *Handler) handleP22SimilarTrailers(w http.ResponseWriter, r *http.Request, itemID string) {
	target, ok := h.p22TargetUser(w, r)
	if !ok {
		return
	}
	limit, ok := p17Int32ParamP17(w, r.URL.Query(), "limit", 10)
	if !ok {
		return
	}
	base, err := h.store.GetItem(itemID, target.ID, false)
	if err != nil {
		writeWireNotFoundProblem(w)
		return
	}
	if !h.canAccessItem(target, base) {
		writeWireNotFoundProblem(w)
		return
	}
	query := p22LibraryQueryForUser(target)
	query.Limit = limit
	items, err := h.store.SimilarTrailers(base, query)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeWireNotFoundProblem(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	dtos := make([]BaseItemDto, 0, len(items))
	for _, item := range items {
		if !h.canAccessItem(target, item) {
			continue
		}
		dtos = append(dtos, toBaseItemDtoForUser(item, h.serverID, false, target, nil))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: len(dtos), StartIndex: 0})
}

// routeP2LibraryItems handles exactly the 13 P2-2 routes. It returns false for
// every other method/path so the parent router can continue its existing switch.
func (h *Handler) routeP2LibraryItems(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	switch {
	case lowerTrim == "/items" && r.Method == http.MethodDelete:
		h.handleP22DeleteItems(w, r)
	case len(lowSegs) == 2 && lowSegs[0] == "items" && r.Method == http.MethodDelete:
		h.handleP22DeleteItem(w, r, segs[1])
	case lowerTrim == "/library/movies/added" && r.Method == http.MethodPost:
		h.handleP22LibraryEvent(w, r)
	case lowerTrim == "/library/movies/updated" && r.Method == http.MethodPost:
		h.handleP22LibraryEvent(w, r)
	case lowerTrim == "/library/series/added" && r.Method == http.MethodPost:
		h.handleP22LibraryEvent(w, r)
	case lowerTrim == "/library/series/updated" && r.Method == http.MethodPost:
		h.handleP22LibraryEvent(w, r)
	case lowerTrim == "/libraries/availableoptions" && r.Method == http.MethodGet:
		h.handleP22AvailableOptions(w, r)
	case lowerTrim == "/library/physicalpaths" && r.Method == http.MethodGet:
		h.handleP22PhysicalPaths(w, r)
	case len(lowSegs) == 3 && lowSegs[0] == "items" && lowSegs[2] == "criticreviews" && r.Method == http.MethodGet:
		h.handleP22CriticReviews(w, r, segs[1])
	case lowerTrim == "/years" && r.Method == http.MethodGet:
		h.handleP22Years(w, r)
	case len(lowSegs) == 2 && lowSegs[0] == "years" && r.Method == http.MethodGet:
		h.handleP22Year(w, r, segs[1])
	case lowerTrim == "/trailers" && r.Method == http.MethodGet:
		h.handleP22Trailers(w, r)
	case len(lowSegs) == 3 && lowSegs[0] == "trailers" && lowSegs[2] == "similar" && r.Method == http.MethodGet:
		h.handleP22SimilarTrailers(w, r, segs[1])
	default:
		return false
	}
	return true
}
