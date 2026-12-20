package jellyfin

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andreisugu/tektifin/internal/probe"
	"github.com/andreisugu/tektifin/internal/store"
	"github.com/andreisugu/tektifin/internal/subtitles"
)

const (
	p2MaxSubtitleUploadBytes = 4 * 1024 * 1024
	p2MaxRemoteSubtitleBytes = 2 * 1024 * 1024
	p2MaxSplashscreenBytes   = 4 * 1024 * 1024
	p2MaxSubtitleJSONBytes   = (p2MaxSubtitleUploadBytes * 4 / 3) + 64*1024
	p2DefaultVTTTimestampMap = int64(900000)
	p2EntityCacheMaxAge      = "public, max-age=86400"
	p2SubtitleCacheMaxAge    = "public, max-age=3600"
	p2BrandingCacheMaxAge    = "public, max-age=3600"
)

// ThemeMediaResult is the theme-specific QueryResult shape. OwnerId is
// intentionally present on every result, including empty results.
type ThemeMediaResult struct {
	Items            []BaseItemDto `json:"Items"`
	OwnerId          string        `json:"OwnerId"`
	TotalRecordCount int           `json:"TotalRecordCount"`
	StartIndex       int           `json:"StartIndex"`
}

// AllThemeMediaResult matches Jellyfin's AllThemeMediaResult DTO.
type AllThemeMediaResult struct {
	ThemeVideosResult     ThemeMediaResult `json:"ThemeVideosResult"`
	ThemeSongsResult      ThemeMediaResult `json:"ThemeSongsResult"`
	SoundtrackSongsResult ThemeMediaResult `json:"SoundtrackSongsResult"`
}

// UploadSubtitleDto matches the subtitle upload request body.
type UploadSubtitleDto struct {
	Data              string `json:"Data"`
	Format            string `json:"Format"`
	IsForced          bool   `json:"IsForced"`
	IsHearingImpaired bool   `json:"IsHearingImpaired"`
	Language          string `json:"Language"`
}

var p2ErrTooLarge = errors.New("p2 payload too large")

// Subtitle upload and delete are read-modify-write cycles. Serializing them in
// this process prevents concurrent admin requests from losing each other's
// rows; SQLite transactions remain the cross-process consistency boundary.
var p2SubtitleMutationMu sync.Mutex

func p2Admin(w http.ResponseWriter, r *http.Request) bool {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeAuthorizationDenied(w)
		return false
	}
	return true
}

func p2Authenticated(w http.ResponseWriter, r *http.Request) bool {
	if currentUser(r) == nil {
		writeAuthChallenge(w)
		return false
	}
	return true
}

// p2ItemForRead applies the same library/parental check as the existing item
// handlers. AdditionalParts deliberately hides denied items with 404; the
// other item-scoped routes retain the existing 403 behavior.
func (h *Handler) p2ItemForRead(w http.ResponseWriter, r *http.Request, itemID string, deniedNotFound bool) (*store.User, *store.Item, bool) {
	if !p2Authenticated(w, r) {
		return nil, nil, false
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return nil, nil, false
	}
	u := currentUser(r)
	it, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return nil, nil, false
	}
	if !h.canAccessItem(u, it) {
		if deniedNotFound {
			writeWireException(w, wireExceptionResourceNotFound)
		} else {
			writeWireException(w, wireExceptionSecurity)
		}
		return nil, nil, false
	}
	return u, it, true
}

// --- Routing hooks ---------------------------------------------------------

// routeP2MediaBrandingPublic handles only the unauthenticated GET/HEAD routes.
// It returns false for every other route so the existing router can continue.
func (h *Handler) routeP2MediaBrandingPublic(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch lowerTrim {
	case "/branding/css":
		h.handleGetBrandingCss(w, r)
		return true
	case "/branding/css.css":
		h.handleGetBrandingCss_2(w, r)
		return true
	case "/branding/splashscreen":
		h.handleGetSplashscreen(w, r)
		return true
	}
	if len(segs) != len(lowSegs) {
		return false
	}
	if len(lowSegs) < 4 || lowSegs[2] != "images" || (len(lowSegs) != 4 && len(lowSegs) != 5) {
		return false
	}
	switch lowSegs[0] {
	case "genres":
		if len(lowSegs) == 4 {
			h.handleGetGenreImage(w, r, segs[1], segs[3])
		} else {
			h.handleGetGenreImageByIndex(w, r, segs[1], segs[3], segs[4])
		}
		return true
	case "persons":
		if len(lowSegs) == 4 {
			h.handleGetPersonImage(w, r, segs[1], segs[3])
		} else {
			h.handleGetPersonImageByIndex(w, r, segs[1], segs[3], segs[4])
		}
		return true
	case "studios":
		if len(lowSegs) == 4 {
			h.handleGetStudioImage(w, r, segs[1], segs[3])
		} else {
			h.handleGetStudioImageByIndex(w, r, segs[1], segs[3], segs[4])
		}
		return true
	}
	return false
}

// p2SubtitleRouteParts recognizes both official subtitle stream shapes and the
// legacy shorthand already accepted by Tektifin.
func p2SubtitleRouteParts(segs, lowSegs []string) (itemID, sourceID, index, start, format string, withTicks, ok bool) {
	if len(segs) != len(lowSegs) || len(lowSegs) < 5 || lowSegs[0] != "videos" {
		return "", "", "", "", "", false, false
	}
	last := lowSegs[len(lowSegs)-1]
	if !strings.HasPrefix(last, "stream.") || len(last) <= len("stream.") {
		return "", "", "", "", "", false, false
	}
	lastOriginal := segs[len(segs)-1]
	if dot := strings.LastIndex(lastOriginal, "."); dot >= 0 {
		format = lastOriginal[dot+1:]
	}
	switch {
	case len(lowSegs) == 6 && lowSegs[3] == "subtitles":
		itemID, sourceID, index = segs[1], segs[2], segs[4]
	case len(lowSegs) == 7 && lowSegs[3] == "subtitles":
		itemID, sourceID, index, start = segs[1], segs[2], segs[4], segs[5]
		withTicks = true
	case len(lowSegs) == 5 && lowSegs[2] == "subtitles":
		itemID, sourceID, index = segs[1], segs[1], segs[3]
	default:
		return "", "", "", "", "", false, false
	}
	return itemID, sourceID, index, start, format, withTicks, true
}

// routeP2MediaBrandingAuth handles all authenticated P2-4 routes.
func (h *Handler) routeP2MediaBrandingAuth(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	matched := false
	switch {
	case lowerTrim == "/videos/mergeversions" && r.Method == http.MethodPost:
		matched = true
		if p2Authenticated(w, r) {
			h.handleMergeVersions(w, r)
		}
	case len(lowSegs) == 3 && lowSegs[0] == "videos" && lowSegs[2] == "additionalparts" && r.Method == http.MethodGet:
		matched = true
		if p2Authenticated(w, r) {
			h.handleGetAdditionalPart(w, r, segs[1])
		}
	case len(lowSegs) == 3 && lowSegs[0] == "videos" && lowSegs[2] == "alternatesources" && r.Method == http.MethodDelete:
		matched = true
		if p2Authenticated(w, r) {
			h.handleDeleteAlternateSources(w, r, segs[1])
		}
	case len(lowSegs) == 3 && lowSegs[0] == "items" && (lowSegs[2] == "thememedia" || lowSegs[2] == "themevideos") && r.Method == http.MethodGet:
		matched = true
		if p2Authenticated(w, r) {
			if lowSegs[2] == "thememedia" {
				h.handleGetThemeMedia(w, r, segs[1])
			} else {
				h.handleGetThemeVideos(w, r, segs[1])
			}
		}
	case len(lowSegs) == 4 && lowSegs[0] == "providers" && lowSegs[1] == "subtitles" && lowSegs[2] == "subtitles" && r.Method == http.MethodGet:
		matched = true
		if p2Authenticated(w, r) {
			h.handleGetRemoteSubtitles(w, r, segs[3])
		}
	case len(lowSegs) == 3 && lowSegs[0] == "videos" && lowSegs[2] == "subtitles" && r.Method == http.MethodPost:
		matched = true
		if p2Authenticated(w, r) {
			h.handleUploadSubtitle(w, r, segs[1])
		}
	case len(lowSegs) == 4 && lowSegs[0] == "videos" && lowSegs[2] == "subtitles" && r.Method == http.MethodDelete:
		matched = true
		if p2Authenticated(w, r) {
			h.handleDeleteSubtitle(w, r, segs[1], segs[3])
		}
	case lowerTrim == "/branding/splashscreen" && r.Method == http.MethodPost:
		matched = true
		if p2Authenticated(w, r) {
			h.handleUploadCustomSplashscreen(w, r)
		}
	case lowerTrim == "/branding/splashscreen" && r.Method == http.MethodDelete:
		matched = true
		if p2Authenticated(w, r) {
			h.handleDeleteCustomSplashscreen(w, r)
		}
	default:
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && len(lowSegs) >= 5 {
			itemID, sourceID, index, start, format, withTicks, ok := p2SubtitleRouteParts(segs, lowSegs)
			if ok {
				matched = true
				if p2Authenticated(w, r) {
					if withTicks {
						h.handleGetSubtitleWithTicks(w, r, itemID, sourceID, index, start, format)
					} else {
						h.handleGetSubtitle(w, r, itemID, sourceID, index, format)
					}
				}
			}
		}
	}
	return matched
}

// --- Videos and versions ---------------------------------------------------

func (h *Handler) handleMergeVersions(w http.ResponseWriter, r *http.Request) {
	if !p2Admin(w, r) {
		return
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	ids := splitCSV(queryAny(r.URL.Query(), "ids", "Ids", "IDs"))
	if len(ids) < 2 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if err := h.store.MergeItemVersions(ids[0], ids[1:]); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeWireException(w, wireExceptionResourceNotFound)
		} else {
			writeWireException(w, wireExceptionArgument)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleGetAdditionalPart(w http.ResponseWriter, r *http.Request, itemID string) {
	u, it, ok := h.p2ItemForRead(w, r, itemID, true)
	if !ok {
		return
	}
	children, _, err := h.store.QueryItems(store.ItemFilter{
		UserID: u.ID, ParentID: it.ID, IncludeKinds: []string{"Movie", "Episode", "Video"},
		IncludeStreams: true, Limit: 200,
	})
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos := make([]BaseItemDto, 0, len(children))
	for _, child := range children {
		if h.canAccessItem(u, child) {
			dtos = append(dtos, toBaseItemDtoForUser(child, h.serverID, true, u, nil))
		}
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: len(dtos), StartIndex: 0})
}

func (h *Handler) handleDeleteAlternateSources(w http.ResponseWriter, r *http.Request, itemID string) {
	if !p2Admin(w, r) {
		return
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if err := h.store.DeleteAlternateSources(itemID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeWireException(w, wireExceptionResourceNotFound)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Theme media -----------------------------------------------------------

func (h *Handler) p2QueryThemeItems(u *store.User, owner *store.Item, kinds []string, sortBy, sortOrder string) []*store.Item {
	if h.store == nil || owner == nil {
		return nil
	}
	items, _, err := h.store.QueryItems(store.ItemFilter{
		UserID: u.ID, ParentID: owner.ID, IncludeKinds: kinds, IncludeStreams: true,
		Limit: 200, SortBy: sortBy, SortOrder: sortOrder,
	})
	if err != nil {
		return nil
	}
	out := make([]*store.Item, 0, len(items))
	for _, it := range items {
		if h.canAccessItem(u, it) {
			out = append(out, it)
		}
	}
	return out
}

func (h *Handler) p2ThemeSources(owner *store.Item, inherit bool) []*store.Item {
	out := []*store.Item{owner}
	if !inherit || h.store == nil {
		return out
	}
	seen := map[string]struct{}{store.NormalizeID(owner.ID): {}}
	current := owner
	for depth := 0; depth < 16; depth++ {
		if current == nil || current.ParentID == "" {
			break
		}
		parentID := store.NormalizeID(current.ParentID)
		if _, ok := seen[parentID]; ok {
			break
		}
		parent, err := h.store.GetItem(parentID, "", false)
		if err != nil {
			break
		}
		seen[parentID] = struct{}{}
		out = append(out, parent)
		current = parent
	}
	return out
}

func p2SafeMediaPath(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return false
	}
	clean := path.Clean(rel)
	return clean == rel && clean != ".." && !strings.HasPrefix(clean, "../")
}

func p2ThemeVideoExtension(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mp4", ".mkv", ".avi", ".mov", ".webm", ".m4v", ".mpeg", ".mpg", ".ts", ".wmv", ".flv", ".ogm", ".ogv":
		return true
	default:
		return false
	}
}

func p2IsThemeVideoEntry(name string, backdrops bool) bool {
	if !p2ThemeVideoExtension(name) {
		return false
	}
	lower := strings.ToLower(name)
	if backdrops {
		return strings.HasPrefix(lower, "theme.")
	}
	return lower == "theme.mp4" || lower == "theme.mkv"
}

func (h *Handler) p2DiscoverThemeVideos(r *http.Request, owner *store.Item) []*store.Item {
	if h.dav == nil || owner == nil || owner.RelPath == "" {
		return nil
	}
	dir := path.Dir(owner.RelPath)
	if dir == "." {
		dir = ""
	}
	backdropDir := path.Join(dir, "backdrops")
	dirs := []struct {
		rel       string
		backdrops bool
	}{{rel: dir}, {rel: backdropDir, backdrops: true}}
	out := make([]*store.Item, 0)
	seen := make(map[string]struct{})
	for _, d := range dirs {
		entries, err := h.dav.ListDir(r.Context(), d.rel)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir || !p2IsThemeVideoEntry(entry.Name, d.backdrops) {
				continue
			}
			rel := entry.RelPath
			if rel == "" {
				rel = path.Join(d.rel, entry.Name)
			}
			if !p2SafeMediaPath(rel) {
				continue
			}
			if _, ok := seen[rel]; ok {
				continue
			}
			seen[rel] = struct{}{}
			ext := strings.ToLower(path.Ext(rel))
			name := strings.TrimSuffix(entry.Name, path.Ext(entry.Name))
			if strings.EqualFold(name, "theme") {
				name = "Theme"
			}
			var mtime int64
			if !entry.ModTime.IsZero() {
				mtime = entry.ModTime.Unix()
			}
			out = append(out, &store.Item{
				ID: store.DeterministicID("theme:" + rel), LibraryID: owner.LibraryID,
				ParentID: owner.ID, Kind: "ThemeVideo", Name: name, RelPath: rel,
				SizeBytes: entry.Size, MtimeUnix: mtime,
				Container: strings.TrimPrefix(ext, "."), Probed: true,
			})
		}
	}
	return out
}

func p2MergeThemeItems(groups ...[]*store.Item) []*store.Item {
	out := make([]*store.Item, 0)
	ids := make(map[string]struct{})
	paths := make(map[string]struct{})
	for _, group := range groups {
		for _, it := range group {
			if it == nil {
				continue
			}
			id := store.NormalizeID(it.ID)
			rel := strings.ToLower(strings.TrimSpace(it.RelPath))
			if id != "" {
				if _, ok := ids[id]; ok {
					continue
				}
			}
			if rel != "" {
				if _, ok := paths[rel]; ok {
					continue
				}
			}
			if id != "" {
				ids[id] = struct{}{}
			}
			if rel != "" {
				paths[rel] = struct{}{}
			}
			out = append(out, it)
		}
	}
	return out
}

func (h *Handler) p2ThemeDTOs(u *store.User, items []*store.Item) []BaseItemDto {
	out := make([]BaseItemDto, 0, len(items))
	for _, it := range items {
		if it != nil && h.canAccessItem(u, it) {
			out = append(out, toBaseItemDtoForUser(it, h.serverID, true, u, nil))
		}
	}
	return out
}

func p2SortThemeDTOs(items []BaseItemDto, sortBy, sortOrder string) {
	key := strings.ToLower(strings.TrimSpace(sortBy))
	if key == "" {
		key = "name"
	}
	descending := strings.EqualFold(strings.TrimSpace(sortOrder), "descending") || strings.EqualFold(strings.TrimSpace(sortOrder), "desc")
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		cmp := 0
		switch key {
		case "sortname", "sort name":
			cmp = strings.Compare(strings.ToLower(a.SortName), strings.ToLower(b.SortName))
		case "datecreated", "date created":
			cmp = strings.Compare(a.DateCreated, b.DateCreated)
		case "productionyear", "year":
			av, bv := 0, 0
			if a.ProductionYear != nil {
				av = *a.ProductionYear
			}
			if b.ProductionYear != nil {
				bv = *b.ProductionYear
			}
			if av < bv {
				cmp = -1
			} else if av > bv {
				cmp = 1
			}
		case "runtime", "runtimeticks", "run time ticks":
			av, bv := int64(0), int64(0)
			if a.RunTimeTicks != nil {
				av = *a.RunTimeTicks
			}
			if b.RunTimeTicks != nil {
				bv = *b.RunTimeTicks
			}
			if av < bv {
				cmp = -1
			} else if av > bv {
				cmp = 1
			}
		default:
			cmp = strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		}
		if cmp == 0 {
			cmp = strings.Compare(a.Id, b.Id)
		}
		if descending {
			return cmp > 0
		}
		return cmp < 0
	})
}

func p2ThemeResult(ownerID string, items []BaseItemDto, sortBy, sortOrder string) ThemeMediaResult {
	if items == nil {
		items = make([]BaseItemDto, 0)
	}
	p2SortThemeDTOs(items, sortBy, sortOrder)
	return ThemeMediaResult{OwnerId: ownerID, Items: items, TotalRecordCount: len(items), StartIndex: 0}
}

func p2InheritFromParent(r *http.Request) bool {
	raw := queryAny(r.URL.Query(), "inheritFromParent", "InheritFromParent")
	if raw == "" {
		return false
	}
	v, err := strconv.ParseBool(raw)
	return err == nil && v
}

func (h *Handler) p2ThemeVideoItems(r *http.Request, sources []*store.Item) []*store.Item {
	groups := make([][]*store.Item, 0, len(sources)*2)
	for _, source := range sources {
		if h.store != nil {
			if videos, err := h.store.GetThemeVideosForItem(source.ID); err == nil {
				groups = append(groups, videos)
			}
		}
		groups = append(groups, h.p2DiscoverThemeVideos(r, source))
	}
	return p2MergeThemeItems(groups...)
}

func (h *Handler) handleGetThemeMedia(w http.ResponseWriter, r *http.Request, itemID string) {
	u, owner, ok := h.p2ItemForRead(w, r, itemID, false)
	if !ok {
		return
	}
	sortBy := queryAny(r.URL.Query(), "sortBy", "SortBy")
	sortOrder := queryAny(r.URL.Query(), "sortOrder", "SortOrder")
	sources := h.p2ThemeSources(owner, p2InheritFromParent(r))
	songs := make([]*store.Item, 0)
	soundtracks := make([]*store.Item, 0)
	for _, source := range sources {
		songs = append(songs, h.p2QueryThemeItems(u, source, []string{"ThemeSong"}, sortBy, sortOrder)...)
		soundtracks = append(soundtracks, h.p2QueryThemeItems(u, source, []string{"SoundtrackSong", "Soundtrack"}, sortBy, sortOrder)...)
	}
	videos := h.p2ThemeVideoItems(r, sources)
	writeJSON(w, http.StatusOK, AllThemeMediaResult{
		ThemeVideosResult:     p2ThemeResult(owner.ID, h.p2ThemeDTOs(u, videos), sortBy, sortOrder),
		ThemeSongsResult:      p2ThemeResult(owner.ID, h.p2ThemeDTOs(u, p2MergeThemeItems(songs)), sortBy, sortOrder),
		SoundtrackSongsResult: p2ThemeResult(owner.ID, h.p2ThemeDTOs(u, p2MergeThemeItems(soundtracks)), sortBy, sortOrder),
	})
}

func (h *Handler) handleGetThemeVideos(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	owner, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeWireNotFoundProblem(w)
		return
	}
	if !h.canAccessItem(u, owner) {
		writeWireNotFoundProblem(w)
		return
	}
	sortBy := queryAny(r.URL.Query(), "sortBy", "SortBy")
	sortOrder := queryAny(r.URL.Query(), "sortOrder", "SortOrder")
	sources := h.p2ThemeSources(owner, p2InheritFromParent(r))
	videos := h.p2ThemeVideoItems(r, sources)
	writeJSON(w, http.StatusOK, p2ThemeResult(owner.ID, h.p2ThemeDTOs(u, videos), sortBy, sortOrder))
}

// --- Subtitle upload, delete, and provider download ------------------------

func p2DecodeSubtitleBase64(encoded string) ([]byte, error) {
	// Check the encoded length before decoding so a malicious string cannot
	// cause an unbounded allocation. StdEncoding also rejects bad padding and
	// trailing bits, unlike the legacy image-oriented helper.
	maxEncoded := ((p2MaxSubtitleUploadBytes + 2) / 3) * 4
	if len(encoded) > maxEncoded {
		return nil, p2ErrTooLarge
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	if len(data) > p2MaxSubtitleUploadBytes {
		return nil, p2ErrTooLarge
	}
	return data, nil
}

func p2SubtitleCodec(format string) string {
	switch format {
	case "srt":
		return "subrip"
	case "vtt":
		return "vtt"
	case "ssa":
		return "ass"
	default:
		return format
	}
}

func p2NormalizeSubtitleFormat(format string) string {
	format = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(format), ".")))
	switch format {
	case "subrip", "srt":
		return "srt"
	case "webvtt", "vtt":
		return "vtt"
	case "ass", "ssa", "sub":
		return format
	default:
		return format
	}
}

func p2SubtitleFormatFromPath(relPath, codec string) string {
	format := strings.ToLower(strings.TrimPrefix(path.Ext(relPath), "."))
	if format == "" {
		format = strings.ToLower(codec)
	}
	return p2NormalizeSubtitleFormat(format)
}

func (h *Handler) p2SubtitleSidecarPath(it *store.Item, language, format string) (string, error) {
	if it == nil || it.RelPath == "" {
		return "", fmt.Errorf("item has no media path")
	}
	dir := path.Dir(it.RelPath)
	base := path.Base(it.RelPath)
	stem := strings.TrimSuffix(base, path.Ext(base))
	if stem == "" || stem == "." || stem == "/" {
		return "", fmt.Errorf("invalid media filename")
	}
	language = subtitles.SanitizeLang(language)
	rel := path.Join(dir, fmt.Sprintf("%s.%s.%s", stem, language, format))
	if !p2SafeMediaPath(rel) || path.Dir(rel) != dir {
		return "", fmt.Errorf("unsafe subtitle path")
	}
	return rel, nil
}

func p2SafeFilename(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func (h *Handler) p2SubtitleCachePath(itemID, relPath string) string {
	if h.cfg == nil || h.cfg.DataDir == "" || !p2SafeMediaPath(relPath) {
		return ""
	}
	base := path.Base(relPath)
	if !p2SafeFilename(base) {
		return ""
	}
	return filepath.Join(h.cfg.DataDir, "subtitles", store.NormalizeID(itemID), base)
}

func p2ReadFileBounded(filePath string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, p2ErrTooLarge
	}
	return data, nil
}

func (h *Handler) p2ReadSubtitle(r *http.Request, itemID string, ms store.MediaStream) ([]byte, error) {
	var backendErr error
	if h.dav != nil {
		data, err := h.dav.ReadSmallFile(r.Context(), ms.ExternalRelPath, p2MaxSubtitleUploadBytes+1)
		if err == nil && int64(len(data)) <= p2MaxSubtitleUploadBytes {
			return data, nil
		}
		if err == nil {
			return nil, p2ErrTooLarge
		}
		backendErr = err
	}
	if cachePath := h.p2SubtitleCachePath(itemID, ms.ExternalRelPath); cachePath != "" {
		data, err := p2ReadFileBounded(cachePath, p2MaxSubtitleUploadBytes)
		if err == nil {
			return data, nil
		}
		if errors.Is(err, p2ErrTooLarge) {
			return nil, err
		}
	}
	if backendErr != nil {
		return nil, backendErr
	}
	return nil, os.ErrNotExist
}

func (h *Handler) p2WriteSubtitleCache(itemID, relPath string, data []byte) error {
	if h.cfg == nil || h.cfg.DataDir == "" {
		return fmt.Errorf("data directory is not configured")
	}
	base := path.Base(relPath)
	if !p2SafeFilename(base) {
		return fmt.Errorf("unsafe subtitle filename")
	}
	rel := path.Join("subtitles", store.NormalizeID(itemID), base)
	return p2AtomicWriteFile(h.cfg.DataDir, rel, data)
}

func (h *Handler) handleUploadSubtitle(w http.ResponseWriter, r *http.Request, itemID string) {
	if !p2Admin(w, r) {
		return
	}
	p2SubtitleMutationMu.Lock()
	defer p2SubtitleMutationMu.Unlock()
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if r.Body == nil {
		writeWireRequestValidationProblem(w)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, p2MaxSubtitleJSONBytes+1))
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if len(raw) > p2MaxSubtitleJSONBytes {
		writeWireStatus(w, http.StatusRequestEntityTooLarge)
		return
	}
	var wire struct {
		Data              *string `json:"Data"`
		Format            *string `json:"Format"`
		IsForced          *bool   `json:"IsForced"`
		IsHearingImpaired *bool   `json:"IsHearingImpaired"`
		Language          *string `json:"Language"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil || wire.Data == nil || wire.Format == nil || wire.IsForced == nil || wire.IsHearingImpaired == nil || wire.Language == nil || strings.TrimSpace(*wire.Language) == "" {
		writeWireRequestValidationProblem(w)
		return
	}
	format := p2NormalizeSubtitleFormat(*wire.Format)
	switch format {
	case "srt", "vtt", "ass", "ssa", "sub":
	default:
		writeWireException(w, wireExceptionArgument)
		return
	}
	data, err := p2DecodeSubtitleBase64(*wire.Data)
	if err != nil {
		if errors.Is(err, p2ErrTooLarge) {
			writeWireStatus(w, http.StatusRequestEntityTooLarge)
		} else {
			writeWireException(w, wireExceptionArgument)
		}
		return
	}
	language := subtitles.SanitizeLang(*wire.Language)
	relPath, err := h.p2SubtitleSidecarPath(it, language, format)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	ms := store.MediaStream{
		ItemID: it.ID, StreamType: "Subtitle", Codec: p2SubtitleCodec(format), Language: language,
		IsForced: *wire.IsForced, HearingImpaired: *wire.IsHearingImpaired,
		IsExternal: true, ExternalRelPath: relPath,
	}
	ms.DisplayTitle = probe.BuildDisplayTitle(&ms)

	allStreams, err := h.store.GetMediaStreams(it.ID)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	external := make([]store.MediaStream, 0, len(allStreams)+1)
	maxIndex := -1
	replaceIndex := -1
	for _, existing := range allStreams {
		if existing.StreamIndex > maxIndex {
			maxIndex = existing.StreamIndex
		}
		if !strings.EqualFold(existing.StreamType, "Subtitle") || !existing.IsExternal {
			continue
		}
		if strings.EqualFold(existing.Language, language) && p2SubtitleFormatFromPath(existing.ExternalRelPath, existing.Codec) == format {
			replaceIndex = existing.StreamIndex
			continue
		}
		external = append(external, existing)
	}
	if replaceIndex >= 0 {
		ms.StreamIndex = replaceIndex
	} else {
		ms.StreamIndex = maxIndex + 1
	}
	external = append(external, ms)

	fallback := false
	var putErr error
	if h.dav != nil {
		putErr = h.dav.PutFile(r.Context(), relPath, data, subtitleMime(format, relPath))
	} else {
		putErr = os.ErrNotExist
	}
	if putErr != nil {
		if err := h.p2WriteSubtitleCache(it.ID, relPath, data); err != nil {
			writeWireStatus(w, http.StatusBadGateway)
			return
		}
		fallback = true
	}
	if err := h.store.UpdateItemSubtitles(it.ID, external); err != nil {
		if fallback {
			_ = os.Remove(h.p2SubtitleCachePath(it.ID, relPath))
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleDeleteSubtitle(w http.ResponseWriter, r *http.Request, itemID, indexRaw string) {
	if !p2Admin(w, r) {
		return
	}
	p2SubtitleMutationMu.Lock()
	defer p2SubtitleMutationMu.Unlock()
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	index, err := strconv.Atoi(indexRaw)
	if err != nil || index < 0 {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	streams, err := h.store.GetMediaStreams(it.ID)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	external := make([]store.MediaStream, 0, len(streams))
	found := false
	for _, ms := range streams {
		if ms.StreamIndex == index && strings.EqualFold(ms.StreamType, "Subtitle") {
			if !ms.IsExternal || ms.ExternalRelPath == "" {
				writeWireException(w, wireExceptionResourceNotFound)
				return
			}
			found = true
			continue
		}
		if strings.EqualFold(ms.StreamType, "Subtitle") && ms.IsExternal {
			external = append(external, ms)
		}
	}
	if !found {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if err := h.store.UpdateItemSubtitles(it.ID, external); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	// The media backend has no delete operation in its small interface. Remove
	// only our disk fallback; the media sidecar itself is left untouched.
	for _, ms := range streams {
		if ms.StreamIndex == index {
			if cachePath := h.p2SubtitleCachePath(it.ID, ms.ExternalRelPath); cachePath != "" {
				_ = os.Remove(cachePath)
			}
			break
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func p2AllowedRemoteSubtitleHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "strem.io" || strings.HasSuffix(host, ".strem.io")
}

func p2RemoteSubtitleURL(token string) (string, error) {
	token = strings.TrimSpace(token)
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		raw, err = base64.StdEncoding.DecodeString(token)
	}
	if err != nil {
		return "", fmt.Errorf("invalid subtitle token")
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", fmt.Errorf("malformed subtitle token")
	}
	u, err := url.Parse(parts[1])
	if err != nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || !p2AllowedRemoteSubtitleHost(u.Hostname()) {
		return "", fmt.Errorf("unsafe subtitle URL")
	}
	return u.String(), nil
}

func p2DownloadRemoteSubtitle(r *http.Request, token string) ([]byte, error) {
	rawURL, err := p2RemoteSubtitleURL(token)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 12 * time.Second}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("too many subtitle redirects")
		}
		if req.URL == nil || req.URL.User != nil || (req.URL.Scheme != "https" && req.URL.Scheme != "http") || !p2AllowedRemoteSubtitleHost(req.URL.Hostname()) {
			return fmt.Errorf("unsafe subtitle redirect")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Tektifin/1.1")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("subtitle provider HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, p2MaxRemoteSubtitleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > p2MaxRemoteSubtitleBytes {
		return nil, p2ErrTooLarge
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("empty subtitle")
	}
	return data, nil
}

func (h *Handler) handleGetRemoteSubtitles(w http.ResponseWriter, r *http.Request, subtitleID string) {
	if !p2Authenticated(w, r) {
		return
	}
	if h.subs == nil || strings.TrimSpace(subtitleID) == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	data, err := p2DownloadRemoteSubtitle(r, subtitleID)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	p2WriteBytes(w, r, data, subtitleMime("srt", ""), p2BytesETag(data), p2SubtitleCacheMaxAge)
}

// --- Subtitle stream parsing and tick trimming -----------------------------

type p2SubtitleCue struct {
	ID       string
	Start    int64
	End      int64
	Settings string
	Lines    []string
}

type p2SubtitleOptions struct {
	itemID, sourceID, format      string
	index                         int
	startTicks, endTicks          int64
	hasEnd                        bool
	copyTimestamps, addVttTimeMap bool
	vttTimestampMapMpegts         int64
}

func p2ParseTimestamp(raw string) (int64, error) {
	raw = strings.ReplaceAll(strings.TrimSpace(raw), ",", ".")
	parts := strings.Split(raw, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, fmt.Errorf("invalid timestamp")
	}
	hours, minutes := int64(0), int64(0)
	secondsPart := parts[len(parts)-1]
	if len(parts) == 3 {
		var err error
		hours, err = strconv.ParseInt(parts[0], 10, 64)
		if err != nil || hours < 0 {
			return 0, fmt.Errorf("invalid hours")
		}
		minutes, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil || minutes < 0 || minutes > 59 {
			return 0, fmt.Errorf("invalid minutes")
		}
	} else {
		var err error
		minutes, err = strconv.ParseInt(parts[0], 10, 64)
		if err != nil || minutes < 0 {
			return 0, fmt.Errorf("invalid minutes")
		}
	}
	// Bound the civil-time components before multiplying to ticks. This keeps
	// hostile, very large timestamps from overflowing int64 arithmetic.
	if hours > 1000000 || minutes > 1000000 {
		return 0, fmt.Errorf("timestamp out of range")
	}
	secondParts := strings.Split(secondsPart, ".")
	if len(secondParts) > 2 {
		return 0, fmt.Errorf("invalid seconds")
	}
	seconds, err := strconv.ParseInt(secondParts[0], 10, 64)
	if err != nil || seconds < 0 || seconds > 59 {
		return 0, fmt.Errorf("invalid seconds")
	}
	milliseconds := int64(0)
	if len(secondParts) == 2 {
		fraction := secondParts[1]
		if fraction == "" || len(fraction) > 3 {
			return 0, fmt.Errorf("invalid fraction")
		}
		for _, r := range fraction {
			if r < '0' || r > '9' {
				return 0, fmt.Errorf("invalid fraction")
			}
		}
		milliseconds, err = strconv.ParseInt(fraction, 10, 64)
		if err != nil {
			return 0, err
		}
		for i := len(fraction); i < 3; i++ {
			milliseconds *= 10
		}
	}
	totalMilliseconds := ((hours*3600 + minutes*60 + seconds) * 1000) + milliseconds
	return totalMilliseconds * 10000, nil
}

func p2FormatTimestamp(ticks int64, format string) string {
	if ticks < 0 {
		ticks = 0
	}
	// Subtitle timestamps have millisecond precision. Round to the nearest
	// millisecond rather than allowing floating-point drift in long files.
	milliseconds := (ticks + 5000) / 10000
	hours := milliseconds / 3600000
	milliseconds %= 3600000
	minutes := milliseconds / 60000
	milliseconds %= 60000
	seconds := milliseconds / 1000
	milliseconds %= 1000
	separator := "."
	if format == "srt" {
		separator = ","
	}
	return fmt.Sprintf("%02d:%02d:%02d%s%03d", hours, minutes, seconds, separator, milliseconds)
}

func p2ParseSubtitleTiming(line string) (int64, int64, string, error) {
	parts := strings.SplitN(line, "-->", 2)
	if len(parts) != 2 {
		return 0, 0, "", fmt.Errorf("missing timestamp separator")
	}
	start, err := p2ParseTimestamp(parts[0])
	if err != nil {
		return 0, 0, "", err
	}
	right := strings.Fields(parts[1])
	if len(right) == 0 {
		return 0, 0, "", fmt.Errorf("missing end timestamp")
	}
	end, err := p2ParseTimestamp(right[0])
	if err != nil {
		return 0, 0, "", err
	}
	return start, end, strings.Join(right[1:], " "), nil
}

func p2ParseSubtitleCues(raw []byte) ([]p2SubtitleCue, error) {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	text = strings.TrimPrefix(text, "\ufeff")
	lines := strings.Split(text, "\n")
	cues := make([]p2SubtitleCue, 0)
	for i := 0; i < len(lines); {
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
			i++
		}
		if i >= len(lines) {
			break
		}
		start := i
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			i++
		}
		block := lines[start:i]
		if len(block) == 0 {
			continue
		}
		first := strings.ToUpper(strings.TrimSpace(block[0]))
		if first == "WEBVTT" || strings.HasPrefix(first, "NOTE") || first == "STYLE" || first == "REGION" {
			continue
		}
		timingIndex := -1
		for j, line := range block {
			if strings.Contains(line, "-->") {
				timingIndex = j
				break
			}
		}
		if timingIndex < 0 {
			continue
		}
		startTicks, endTicks, settings, err := p2ParseSubtitleTiming(block[timingIndex])
		if err != nil {
			return nil, err
		}
		id := ""
		if timingIndex > 0 {
			id = strings.Join(block[:timingIndex], "\n")
		}
		cueLines := append([]string(nil), block[timingIndex+1:]...)
		cues = append(cues, p2SubtitleCue{ID: id, Start: startTicks, End: endTicks, Settings: settings, Lines: cueLines})
	}
	return cues, nil
}

func p2FilterSubtitleCues(cues []p2SubtitleCue, opts p2SubtitleOptions) []p2SubtitleCue {
	out := make([]p2SubtitleCue, 0, len(cues))
	for _, cue := range cues {
		// This is deliberately the same strict comparison as Jellyfin's
		// FilterEvents: cues ending exactly at start, or starting exactly at
		// end, are retained and clamped/shifted rather than discarded.
		if cue.Start < opts.startTicks && cue.End < opts.startTicks {
			continue
		}
		if opts.hasEnd && opts.endTicks > 0 && cue.Start > opts.endTicks {
			continue
		}
		if !opts.copyTimestamps {
			cue.Start -= opts.startTicks
			if cue.Start < 0 {
				cue.Start = 0
			}
			cue.End -= opts.startTicks
			if cue.End < 0 {
				cue.End = 0
			}
		}
		out = append(out, cue)
	}
	return out
}

func p2SerializeSubtitleCues(cues []p2SubtitleCue, format string, opts p2SubtitleOptions) []byte {
	var b strings.Builder
	if format == "vtt" {
		b.WriteString("WEBVTT")
		if opts.addVttTimeMap {
			mpegts := opts.vttTimestampMapMpegts
			b.WriteString("\nX-TIMESTAMP-MAP=MPEGTS:")
			b.WriteString(strconv.FormatInt(mpegts, 10))
			b.WriteString(",LOCAL:00:00:00.000")
		}
		b.WriteString("\n\n")
		for _, cue := range cues {
			if cue.ID != "" {
				b.WriteString(cue.ID)
				b.WriteByte('\n')
			}
			b.WriteString(p2FormatTimestamp(cue.Start, format))
			b.WriteString(" --> ")
			b.WriteString(p2FormatTimestamp(cue.End, format))
			if cue.Settings != "" {
				b.WriteByte(' ')
				b.WriteString(cue.Settings)
			}
			b.WriteByte('\n')
			for _, line := range cue.Lines {
				b.WriteString(line)
				b.WriteByte('\n')
			}
			b.WriteByte('\n')
		}
		return []byte(b.String())
	}
	for i, cue := range cues {
		fmt.Fprintf(&b, "%d\n", i+1)
		b.WriteString(p2FormatTimestamp(cue.Start, format))
		b.WriteString(" --> ")
		b.WriteString(p2FormatTimestamp(cue.End, format))
		b.WriteByte('\n')
		for _, line := range cue.Lines {
			b.WriteString(line)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

func p2TransformSubtitle(raw []byte, sourceFormat string, opts p2SubtitleOptions) ([]byte, error) {
	outFormat := p2NormalizeSubtitleFormat(opts.format)
	if outFormat == "" {
		outFormat = sourceFormat
	}
	if sourceFormat == outFormat && sourceFormat != "srt" && sourceFormat != "vtt" {
		return raw, nil
	}
	if sourceFormat == "srt" && outFormat == "vtt" && opts.startTicks == 0 && !opts.hasEnd && !opts.addVttTimeMap && !opts.copyTimestamps {
		return srtToWebVTT(raw), nil
	}
	needsProcessing := sourceFormat != outFormat || opts.startTicks != 0 || (opts.hasEnd && opts.endTicks > 0) || (outFormat == "vtt" && opts.addVttTimeMap)
	if !needsProcessing {
		return raw, nil
	}
	if (sourceFormat != "srt" && sourceFormat != "vtt") || (outFormat != "srt" && outFormat != "vtt") {
		return nil, fmt.Errorf("unsupported subtitle conversion")
	}
	cues, err := p2ParseSubtitleCues(raw)
	if err != nil {
		return nil, err
	}
	cues = p2FilterSubtitleCues(cues, opts)
	return p2SerializeSubtitleCues(cues, outFormat, opts), nil
}

func p2BoolQuery(q url.Values, keys ...string) (bool, error) {
	raw := queryAny(q, keys...)
	if raw == "" {
		return false, nil
	}
	return strconv.ParseBool(raw)
}

func p2SubtitleOptionsFromRequest(r *http.Request, itemID, sourceID, indexRaw, routeStart, format string) (p2SubtitleOptions, error) {
	opts := p2SubtitleOptions{itemID: itemID, sourceID: sourceID, format: format, vttTimestampMapMpegts: p2DefaultVTTTimestampMap}
	var err error
	opts.index, err = strconv.Atoi(indexRaw)
	if err != nil || opts.index < 0 {
		return opts, fmt.Errorf("invalid subtitle index")
	}
	q := r.URL.Query()
	if value := queryAny(q, "itemId", "ItemId"); value != "" {
		opts.itemID = value
	}
	if value := queryAny(q, "mediaSourceId", "MediaSourceId"); value != "" {
		opts.sourceID = value
	}
	if value := queryAny(q, "index", "Index"); value != "" {
		opts.index, err = strconv.Atoi(value)
		if err != nil || opts.index < 0 {
			return opts, fmt.Errorf("invalid subtitle index")
		}
	}
	if value := queryAny(q, "format", "Format"); value != "" {
		opts.format = value
	}
	if value := queryAny(q, "startPositionTicks", "StartPositionTicks"); value != "" {
		opts.startTicks, err = strconv.ParseInt(value, 10, 64)
		if err != nil || opts.startTicks < 0 {
			return opts, fmt.Errorf("invalid start position")
		}
	} else if routeStart != "" {
		if parsed, perr := strconv.ParseInt(routeStart, 10, 64); perr == nil {
			if parsed < 0 {
				return opts, fmt.Errorf("invalid start position")
			}
			opts.startTicks = parsed
		}
	}
	if value := queryAny(q, "endPositionTicks", "EndPositionTicks"); value != "" {
		opts.endTicks, err = strconv.ParseInt(value, 10, 64)
		if err != nil || opts.endTicks < 0 {
			return opts, fmt.Errorf("invalid end position")
		}
		opts.hasEnd = true
	}
	if opts.copyTimestamps, err = p2BoolQuery(q, "copyTimestamps", "CopyTimestamps"); err != nil {
		return opts, fmt.Errorf("invalid copyTimestamps")
	}
	if opts.addVttTimeMap, err = p2BoolQuery(q, "addVttTimeMap", "AddVttTimeMap"); err != nil {
		return opts, fmt.Errorf("invalid addVttTimeMap")
	}
	if value := queryAny(q, "vttTimestampMapMpegts", "VttTimestampMapMpegts"); value != "" {
		opts.vttTimestampMapMpegts, err = strconv.ParseInt(value, 10, 64)
		if err != nil || opts.vttTimestampMapMpegts < 0 {
			return opts, fmt.Errorf("invalid VTT timestamp map")
		}
	}
	opts.format = p2NormalizeSubtitleFormat(opts.format)
	return opts, nil
}

func (h *Handler) p2ServeSubtitle(w http.ResponseWriter, r *http.Request, opts p2SubtitleOptions) {
	_, it, ok := h.p2ItemForRead(w, r, opts.itemID, false)
	if !ok {
		return
	}
	streams, err := h.store.GetMediaStreams(it.ID)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	sourceID := store.NormalizeID(opts.sourceID)
	if sourceID != "" && sourceID != store.NormalizeID(it.ID) {
		for _, version := range it.Versions {
			if store.NormalizeID(version.ID) == sourceID {
				streams = version.Streams
				break
			}
		}
	}
	var selected *store.MediaStream
	for i := range streams {
		ms := &streams[i]
		if ms.StreamIndex == opts.index && strings.EqualFold(ms.StreamType, "Subtitle") && ms.IsExternal && ms.ExternalRelPath != "" {
			selected = ms
			break
		}
	}
	if selected == nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	raw, err := h.p2ReadSubtitle(r, it.ID, *selected)
	if err != nil {
		if errors.Is(err, p2ErrTooLarge) {
			writeWireStatus(w, http.StatusRequestEntityTooLarge)
		} else {
			writeWireException(w, wireExceptionResourceNotFound)
		}
		return
	}
	sourceFormat := p2SubtitleFormatFromPath(selected.ExternalRelPath, selected.Codec)
	if opts.format == "" {
		opts.format = sourceFormat
	}
	output, err := p2TransformSubtitle(raw, sourceFormat, opts)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	outFormat := p2NormalizeSubtitleFormat(opts.format)
	p2WriteBytes(w, r, output, subtitleMime(outFormat, selected.ExternalRelPath), p2BytesETag(output), p2SubtitleCacheMaxAge)
}

func (h *Handler) handleGetSubtitle(w http.ResponseWriter, r *http.Request, itemID, sourceID, indexRaw, format string) {
	opts, err := p2SubtitleOptionsFromRequest(r, itemID, sourceID, indexRaw, "", format)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	h.p2ServeSubtitle(w, r, opts)
}

func (h *Handler) handleGetSubtitleWithTicks(w http.ResponseWriter, r *http.Request, itemID, sourceID, indexRaw, routeStart, format string) {
	opts, err := p2SubtitleOptionsFromRequest(r, itemID, sourceID, indexRaw, routeStart, format)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	h.p2ServeSubtitle(w, r, opts)
}

// --- Branding CSS and splashscreen ----------------------------------------

func p2BytesETag(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("\"%x\"", sum)
}

func p2NotModified(r *http.Request, etag string) bool {
	if etag == "" {
		return false
	}
	for _, candidate := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		candidate = strings.TrimSpace(candidate)
		candidate = strings.TrimPrefix(candidate, "W/")
		if candidate == "*" || candidate == etag {
			return true
		}
	}
	return false
}

func p2WriteBytes(w http.ResponseWriter, r *http.Request, data []byte, contentType, etag, cacheControl string) {
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	if cacheControl != "" {
		w.Header().Set("Cache-Control", cacheControl)
	}
	if p2NotModified(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (h *Handler) handleGetBrandingCss(w http.ResponseWriter, r *http.Request) {
	css := ""
	if h.store != nil {
		css, _ = h.store.GetMeta("branding_css")
	}
	if css == "" {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	p2WriteBytes(w, r, []byte(css), "text/css; charset=utf-8", p2BytesETag([]byte(css)), p2BrandingCacheMaxAge)
}

func (h *Handler) handleGetBrandingCss_2(w http.ResponseWriter, r *http.Request) {
	h.handleGetBrandingCss(w, r)
}

func (h *Handler) handleGetBrandingCss2(w http.ResponseWriter, r *http.Request) {
	h.handleGetBrandingCss(w, r)
}

func (h *Handler) p2SplashscreenPath() string {
	if h.cfg == nil || h.cfg.DataDir == "" {
		return ""
	}
	return filepath.Join(h.cfg.DataDir, "branding", "splashscreen")
}

func p2ImageMagic(data []byte) (string, bool) {
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return "image/png", true
	}
	if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff {
		return "image/jpeg", true
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return "image/webp", true
	}
	if len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a") {
		return "image/gif", true
	}
	return "", false
}

func p2CleanRelative(rel string) (string, bool) {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return "", false
	}
	clean := path.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean != rel {
		return "", false
	}
	return clean, true
}

func p2PathInsideRoot(root, target string) bool {
	if root == "" || target == "" {
		return false
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	targetAbs, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	resolvedRoot, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		resolvedRoot = rootAbs
	}
	resolvedTarget, err := filepath.EvalSymlinks(targetAbs)
	if err != nil {
		return false
	}
	rel, err = filepath.Rel(resolvedRoot, resolvedTarget)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func p2AtomicWriteFile(root, rel string, data []byte) error {
	clean, ok := p2CleanRelative(rel)
	if !ok || root == "" {
		return fmt.Errorf("unsafe output path")
	}
	target := filepath.Join(root, filepath.FromSlash(clean))
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return err
	}
	if !p2PathInsideRoot(root, target) {
		// The leaf does not exist yet; validate the resolved parent instead.
		if !p2PathInsideRoot(root, filepath.Dir(target)) {
			return fmt.Errorf("output escapes data directory")
		}
	}
	f, err := os.CreateTemp(filepath.Dir(target), ".p2-upload-")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer func() {
		_ = f.Close()
		_ = os.Remove(temp)
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Chmod(0o640); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(temp, target)
}

func p2DetectedFileContentType(f *os.File, filePath string) string {
	var header [512]byte
	n, _ := f.Read(header[:])
	_, _ = f.Seek(0, io.SeekStart)
	if n > 0 {
		if contentType, ok := p2ImageMagic(header[:n]); ok {
			return contentType
		}
		if contentType := http.DetectContentType(header[:n]); contentType != "application/octet-stream" {
			return contentType
		}
	}
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return "application/octet-stream"
	}
}

func p2ServeFile(w http.ResponseWriter, r *http.Request, root, filePath, cacheControl string) {
	if !p2PathInsideRoot(root, filePath) {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	f, err := os.Open(filePath)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.IsDir() {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	etag := fmt.Sprintf("\"%x-%x\"", info.Size(), info.ModTime().UnixNano())
	w.Header().Set("ETag", etag)
	if cacheControl != "" {
		w.Header().Set("Cache-Control", cacheControl)
	}
	if p2NotModified(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", p2DetectedFileContentType(f, filePath))
	http.ServeContent(w, r, filepath.Base(filePath), info.ModTime(), f)
}

func (h *Handler) handleGetSplashscreen(w http.ResponseWriter, r *http.Request) {
	filePath := h.p2SplashscreenPath()
	if filePath == "" || !p2PathInsideRoot(h.cfg.DataDir, filePath) {
		writeWireNotFoundProblem(w)
		return
	}
	p2ServeFile(w, r, h.cfg.DataDir, filePath, p2BrandingCacheMaxAge)
}

func (h *Handler) handleUploadCustomSplashscreen(w http.ResponseWriter, r *http.Request) {
	if !p2Admin(w, r) {
		return
	}
	if h.cfg == nil || h.cfg.DataDir == "" {
		writeWireException(w, wireExceptionInternal)
		return
	}
	// Official Jellyfin 10.10.7 gates on the Content-Type header: image/* is
	// accepted with 204, anything else is rejected with 400 and a JSON string
	// body. The Tier 1 harness sends raw ASCII base64 with image/png (see
	// p1_image_body in scripts/jellyfin-harness.py); official accepts it with
	// 204 but does not persist a servable splashscreen, so GET still returns
	// 404. We mirror that: accept image/* uploads, but only store the body
	// when it carries valid image magic bytes.
	ct := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("Content-Type"), ";")[0]))
	if !strings.HasPrefix(ct, "image/") {
		writeJSON(w, http.StatusBadRequest, "Incorrect ContentType.")
		return
	}
	if r.Body == nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, p2MaxSplashscreenBytes+1))
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if len(data) > p2MaxSplashscreenBytes {
		writeWireStatus(w, http.StatusRequestEntityTooLarge)
		return
	}
	if _, ok := p2ImageMagic(data); ok {
		if err := p2AtomicWriteFile(h.cfg.DataDir, "branding/splashscreen", data); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleDeleteCustomSplashscreen(w http.ResponseWriter, r *http.Request) {
	if !p2Admin(w, r) {
		return
	}
	filePath := h.p2SplashscreenPath()
	if filePath == "" {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if err := os.Remove(filePath); err != nil && !os.IsNotExist(err) {
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Genre, person, and studio entity images -------------------------------

func p2EntityDirectories(kind string) ([]string, bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "genre", "genres":
		return []string{"genres", "genre"}, true
	case "person", "persons", "people":
		return []string{"persons", "person", "people"}, true
	case "studio", "studios":
		return []string{"studios", "studio"}, true
	default:
		return nil, false
	}
}

func p2EntityHashes(kind, name string) []string {
	lower := strings.ToLower(strings.TrimSpace(name))
	values := []string{
		fmt.Sprintf("%x", sha256.Sum256([]byte(lower))),
		fmt.Sprintf("%x", sha256.Sum256([]byte(name))),
		fmt.Sprintf("%x", sha256.Sum256([]byte(kind+":"+lower))),
		store.DeterministicID("entity:" + kind + ":" + lower),
		store.DeterministicID("entity:" + kind + ":" + name),
		store.DeterministicID(kind + ":" + lower),
		store.DeterministicID(lower),
		store.DeterministicID(name),
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{})
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func p2FindEntityImageInDir(root, dir string, wanted map[string]struct{}) string {
	f, err := os.Open(dir)
	if err != nil {
		return ""
	}
	defer f.Close()
	for {
		entries, readErr := f.ReadDir(256)
		for _, entry := range entries {
			if _, ok := wanted[entry.Name()]; !ok || entry.IsDir() {
				continue
			}
			filePath := filepath.Join(dir, entry.Name())
			if info, err := os.Stat(filePath); err == nil && info.Mode().IsRegular() && p2PathInsideRoot(root, filePath) {
				return filePath
			}
		}
		if readErr == io.EOF {
			return ""
		}
		if readErr != nil {
			return ""
		}
	}
}

func p2FindCustomEntityImage(h *Handler, kind, name, imageType string, index int) string {
	if h.cfg == nil || h.cfg.DataDir == "" {
		return ""
	}
	directories, ok := p2EntityDirectories(kind)
	if !ok {
		return ""
	}
	canonical := store.CanonicalImageType(imageType)
	if canonical == "" {
		return ""
	}
	types := []string{canonical, strings.ToLower(canonical), imageType}
	extensions := []string{"", ".jpg", ".jpeg", ".png", ".webp", ".gif"}
	for _, directory := range directories {
		dir := filepath.Join(h.cfg.ImagesDir(), "entities", directory)
		wanted := make(map[string]struct{})
		for _, hash := range p2EntityHashes(kind, name) {
			for _, typ := range types {
				if !p2SafeFilename(typ) {
					continue
				}
				base := hash + "_" + typ + "_" + strconv.Itoa(index)
				for _, ext := range extensions {
					wanted[base+ext] = struct{}{}
				}
			}
		}
		if filePath := p2FindEntityImageInDir(h.cfg.DataDir, dir, wanted); filePath != "" {
			return filePath
		}
	}
	return ""
}

func p2SafeCacheID(id string) bool {
	if id == "" || len(id) > 128 || strings.ContainsAny(id, "/\\") || id == "." || id == ".." {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func p2ExistingImagePath(root string, candidates ...string) string {
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && p2PathInsideRoot(root, candidate) {
			return candidate
		}
	}
	return ""
}

func (h *Handler) p2EntityFallbackImage(kind, name, imageType string, index int) string {
	if h.store == nil || h.cfg == nil || h.cfg.DataDir == "" {
		return ""
	}
	canonical := store.CanonicalImageType(imageType)
	if canonical == "" {
		return ""
	}
	it, err := h.store.ResolveEntityImageItem(kind, name)
	if err != nil || !p2SafeCacheID(it.ID) {
		return ""
	}
	if h.fetcher != nil {
		if index == 0 {
			if filePath := h.fetcher.ImageFilePath(it.ID, canonical); filePath != "" {
				return filePath
			}
		}
		if rec, recErr := h.store.GetIndexedImage(it.ID, canonical, index); recErr == nil {
			if filePath := h.fetcher.IndexedImageFilePathForRecord(it.ID, canonical, index, rec.ImageTag, rec.FileExt); filePath != "" {
				return filePath
			}
		}
		if filePath := h.fetcher.IndexedImageFilePath(it.ID, canonical, index); filePath != "" {
			return filePath
		}
	}
	root := h.cfg.ImagesDir()
	dir := filepath.Join(root, it.ID)
	if index == 0 {
		extensions := []string{".jpg", ".png"}
		if canonical == "Logo" {
			extensions = []string{".png", ".jpg"}
		}
		candidates := make([]string, 0, len(extensions))
		for _, ext := range extensions {
			candidates = append(candidates, filepath.Join(dir, canonical+ext))
		}
		if filePath := p2ExistingImagePath(root, candidates...); filePath != "" {
			return filePath
		}
	}
	rec, recErr := h.store.GetIndexedImage(it.ID, canonical, index)
	candidates := make([]string, 0, 8)
	for _, ext := range []string{".jpg", ".png"} {
		if index > 0 {
			candidates = append(candidates, filepath.Join(dir, fmt.Sprintf("%s_%d%s", canonical, index, ext)))
		}
		if recErr == nil && p2SafeCacheID(rec.ImageTag) {
			candidates = append(candidates, filepath.Join(dir, canonical+"_"+strings.ToLower(rec.ImageTag)+ext))
		}
	}
	return p2ExistingImagePath(root, candidates...)
}

func (h *Handler) p2HandleEntityImage(w http.ResponseWriter, r *http.Request, kind, rawName, rawType string, index int) {
	name, err := url.PathUnescape(rawName)
	if err != nil || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	imageType, err := url.PathUnescape(rawType)
	if err != nil || store.CanonicalImageType(imageType) == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if filePath := p2FindCustomEntityImage(h, kind, name, imageType, index); filePath != "" {
		p2ServeFile(w, r, h.cfg.DataDir, filePath, p2EntityCacheMaxAge)
		return
	}
	if filePath := h.p2EntityFallbackImage(kind, name, imageType, index); filePath != "" {
		p2ServeFile(w, r, h.cfg.ImagesDir(), filePath, p2EntityCacheMaxAge)
		return
	}
	writeWireException(w, wireExceptionResourceNotFound)
}

func p2EntityIndex(raw string) (int, bool) {
	if raw == "" {
		return 0, true
	}
	return parseImageIndex(raw)
}

func (h *Handler) handleGetGenreImage(w http.ResponseWriter, r *http.Request, name, imageType string) {
	index, ok := p2EntityIndex(queryAny(r.URL.Query(), "imageIndex", "ImageIndex"))
	if !ok {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	h.p2HandleEntityImage(w, r, "genre", name, imageType, index)
}

func (h *Handler) handleGetGenreImageByIndex(w http.ResponseWriter, r *http.Request, name, imageType, indexRaw string) {
	index, ok := p2EntityIndex(indexRaw)
	if !ok || indexRaw == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	h.p2HandleEntityImage(w, r, "genre", name, imageType, index)
}

func (h *Handler) handleGetPersonImage(w http.ResponseWriter, r *http.Request, name, imageType string) {
	index, ok := p2EntityIndex(queryAny(r.URL.Query(), "imageIndex", "ImageIndex"))
	if !ok {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	h.p2HandleEntityImage(w, r, "person", name, imageType, index)
}

func (h *Handler) handleGetPersonImageByIndex(w http.ResponseWriter, r *http.Request, name, imageType, indexRaw string) {
	index, ok := p2EntityIndex(indexRaw)
	if !ok || indexRaw == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	h.p2HandleEntityImage(w, r, "person", name, imageType, index)
}

func (h *Handler) handleGetStudioImage(w http.ResponseWriter, r *http.Request, name, imageType string) {
	index, ok := p2EntityIndex(queryAny(r.URL.Query(), "imageIndex", "ImageIndex"))
	if !ok {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	h.p2HandleEntityImage(w, r, "studio", name, imageType, index)
}

func (h *Handler) handleGetStudioImageByIndex(w http.ResponseWriter, r *http.Request, name, imageType, indexRaw string) {
	index, ok := p2EntityIndex(indexRaw)
	if !ok || indexRaw == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	h.p2HandleEntityImage(w, r, "studio", name, imageType, index)
}
