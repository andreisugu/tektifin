package jellyfin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

const (
	// p3FallbackFontListMaxEntries caps the fallback font listing; the official
	// server caps the cumulative byte size instead, but a bounded entry count
	// keeps the JSON response and per-request work bounded on any directory.
	p3FallbackFontListMaxEntries = 256
	p3FallbackFontCacheMaxAge    = "public, max-age=86400"
)

// p3FallbackFontExtensions maps the allowed fallback font extensions to their
// served content types.
var p3FallbackFontExtensions = map[string]string{
	".ttf":   "font/ttf",
	".otf":   "font/otf",
	".woff":  "font/woff",
	".woff2": "font/woff2",
	".ttc":   "font/collection",
}

// FontFile matches the Jellyfin 10.10.7 FontFile schema returned by
// GET /FallbackFont/Fonts.
type FontFile struct {
	Name         *string   `json:"Name,omitempty"`
	Size         int64     `json:"Size"`
	DateCreated  time.Time `json:"DateCreated"`
	DateModified time.Time `json:"DateModified"`
}

// TmdbConfigImageTypes matches the ConfigImageTypes schema returned by
// GET /Tmdb/ClientConfiguration: the Images portion of the TMDB client
// configuration, with PascalCase JSON fields like every other Jellyfin DTO.
type TmdbConfigImageTypes struct {
	BaseUrl       string   `json:"BaseUrl"`
	SecureBaseUrl string   `json:"SecureBaseUrl"`
	BackdropSizes []string `json:"BackdropSizes"`
	LogoSizes     []string `json:"LogoSizes"`
	PosterSizes   []string `json:"PosterSizes"`
	ProfileSizes  []string `json:"ProfileSizes"`
	StillSizes    []string `json:"StillSizes"`
}

// p3TmdbClientConfigurationJSON is the pre-built static ConfigImageTypes
// payload for GET /Tmdb/ClientConfiguration. TMDB's image configuration is
// stable, so it is marshaled once at package init: each request only writes
// these bytes, with zero outbound HTTP calls, zero goroutines, and zero
// timers. The optional TMDB API key affects metadata lookups elsewhere and
// does not change this static image configuration.
var p3TmdbClientConfigurationJSON = func() []byte {
	data, err := json.Marshal(TmdbConfigImageTypes{
		BaseUrl:       "http://image.tmdb.org/t/p/",
		SecureBaseUrl: "https://image.tmdb.org/t/p/",
		BackdropSizes: []string{"w300", "w780", "w1280", "original"},
		LogoSizes:     []string{"w45", "w92", "w154", "w185", "w300", "w500", "original"},
		PosterSizes:   []string{"w92", "w154", "w185", "w342", "w500", "w780", "original"},
		ProfileSizes:  []string{"w45", "w185", "h632", "original"},
		StillSizes:    []string{"w92", "w185", "w300", "original"},
	})
	if err != nil {
		panic("static TMDB client configuration must marshal: " + err.Error())
	}
	return data
}()

// --- Routing hooks ---------------------------------------------------------

// routeP3LongTailPublic handles unauthenticated P3 routes. None of the P3-2,
// P3-3, or P3-4 operations are public in official Jellyfin 10.10.7: both
// SubtitleController fallback-font actions carry [Authorize], the bundled
// TmdbController carries a class-level [Authorize], and
// VideoAttachmentsController.GetAttachment has no [AllowAnonymous], so all
// four routes sit behind authentication. It therefore always returns false
// and the router continues on to the authenticated section.
func (h *Handler) routeP3LongTailPublic(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	return false
}

// routeP3LongTailAuth handles the authenticated P3-2/3/4 routes:
//   - GET /FallbackFont/Fonts and /FallbackFont/Fonts/{name}
//   - GET /Tmdb/ClientConfiguration
//   - GET /Videos/{videoId}/{mediaSourceId}/Attachments/{index}
func (h *Handler) routeP3LongTailAuth(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	matched := false
	switch {
	case lowerTrim == "/fallbackfont/fonts":
		matched = true
		if p2Authenticated(w, r) {
			h.handleGetFallbackFontList(w, r)
		}
	case len(lowSegs) == 3 && lowSegs[0] == "fallbackfont" && lowSegs[1] == "fonts":
		matched = true
		if p2Authenticated(w, r) {
			h.handleGetFallbackFont(w, r, segs[2])
		}
	case lowerTrim == "/tmdb/clientconfiguration":
		matched = true
		if p2Authenticated(w, r) {
			h.handleTmdbClientConfiguration(w, r)
		}
	case len(lowSegs) == 5 && lowSegs[0] == "videos" && lowSegs[3] == "attachments":
		// /Videos/{videoId}/{mediaSourceId}/Attachments/{index}
		matched = true
		if p2Authenticated(w, r) {
			h.handleGetAttachment(w, r, segs[1], segs[2], segs[4])
		}
	}
	return matched
}

// --- Shared serving helpers -------------------------------------------------

// p3WriteJSON writes one JSON response and suppresses the body for HEAD, which
// official ASP.NET routing matches to the GET actions.
func p3WriteJSON(w http.ResponseWriter, r *http.Request, code int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

// p3ServeFile streams one regular file that must resolve inside root, with an
// ETag/If-None-Match 304 and http.ServeContent handling of Range and
// If-Modified-Since. An empty contentType sniffs the file (known font
// extensions first) and falls back to application/octet-stream.
func p3ServeFile(w http.ResponseWriter, r *http.Request, root, filePath, contentType, cacheControl string) {
	if !p2PathInsideRoot(root, filePath) {
		writeWireNotFoundProblem(w)
		return
	}
	f, err := os.Open(filePath)
	if err != nil {
		writeWireNotFoundProblem(w)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		writeWireNotFoundProblem(w)
		return
	}
	if contentType == "" {
		contentType = p3SniffedContentType(f, filePath)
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
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, filepath.Base(filePath), info.ModTime(), f)
}

// p3SniffedContentType resolves a served content type from known font
// extensions first, then content sniffing, defaulting to
// application/octet-stream like the official FileStreamResult fallback.
func p3SniffedContentType(f *os.File, filePath string) string {
	if contentType, ok := p3FallbackFontExtensions[strings.ToLower(filepath.Ext(filePath))]; ok {
		return contentType
	}
	return p2DetectedFileContentType(f, filePath)
}

// --- Fallback fonts (P3-2) ---------------------------------------------------

// p3FontFileInfo builds one FontFile entry. DateCreated uses the inode change
// time where the platform exposes it, falling back to the modification time.
func p3FontFileInfo(name string, info os.FileInfo) FontFile {
	created := info.ModTime()
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		created = time.Unix(st.Ctim.Sec, st.Ctim.Nsec)
	}
	return FontFile{
		Name:         &name,
		Size:         info.Size(),
		DateCreated:  created.UTC(),
		DateModified: info.ModTime().UTC(),
	}
}

// handleGetFallbackFontList serves GET /FallbackFont/Fonts. When no fallback
// font directory is configured (or it cannot be read) it returns 200 with an
// empty JSON array and performs no directory I/O beyond the single ReadDir.
// The listing is non-recursive, skips symlinks and subdirectories, keeps only
// the allowed font extensions, and is capped at 256 entries.
func (h *Handler) handleGetFallbackFontList(w http.ResponseWriter, r *http.Request) {
	dir := ""
	if h.cfg != nil {
		dir = h.cfg.GetFallbackFontDir()
	}
	fonts := make([]FontFile, 0)
	if dir != "" {
		if entries, err := os.ReadDir(dir); err == nil {
			for _, entry := range entries {
				if len(fonts) >= p3FallbackFontListMaxEntries {
					break
				}
				if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
					continue
				}
				if _, ok := p3FallbackFontExtensions[strings.ToLower(filepath.Ext(entry.Name()))]; !ok {
					continue
				}
				info, err := entry.Info()
				if err != nil || !info.Mode().IsRegular() {
					continue
				}
				fonts = append(fonts, p3FontFileInfo(entry.Name(), info))
			}
		}
	}
	// Official order: by size, then name, then newest modification and
	// creation time first.
	sort.Slice(fonts, func(i, j int) bool {
		a, b := fonts[i], fonts[j]
		if a.Size != b.Size {
			return a.Size < b.Size
		}
		an, bn := "", ""
		if a.Name != nil {
			an = *a.Name
		}
		if b.Name != nil {
			bn = *b.Name
		}
		if an != bn {
			return an < bn
		}
		if !a.DateModified.Equal(b.DateModified) {
			return a.DateModified.After(b.DateModified)
		}
		return a.DateCreated.After(b.DateCreated)
	})
	p3WriteJSON(w, r, http.StatusOK, fonts)
}

// p3ValidFontName reports whether name is a strict basename for a fallback
// font file: no path separators, no "..", no null bytes, and an allowed font
// extension.
func p3ValidFontName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || strings.Contains(name, "..") {
		return false
	}
	if filepath.Base(name) != name {
		return false
	}
	_, ok := p3FallbackFontExtensions[strings.ToLower(filepath.Ext(name))]
	return ok
}

// handleGetFallbackFont serves GET /FallbackFont/Fonts/{name}. The name must
// be a strict basename and the file must resolve inside the configured
// fallback font directory; anything else, an unconfigured directory, or a
// missing file returns 404.
func (h *Handler) handleGetFallbackFont(w http.ResponseWriter, r *http.Request, name string) {
	dir := ""
	if h.cfg != nil {
		dir = h.cfg.GetFallbackFontDir()
	}
	if dir == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if !p3ValidFontName(name) {
		writeWireNotFoundProblem(w)
		return
	}
	contentType := p3FallbackFontExtensions[strings.ToLower(filepath.Ext(name))]
	p3ServeFile(w, r, dir, filepath.Join(dir, name), contentType, p3FallbackFontCacheMaxAge)
}

// --- TMDB client configuration (P3-3) ----------------------------------------

// handleTmdbClientConfiguration serves GET /Tmdb/ClientConfiguration from the
// pre-built static payload: zero per-request outbound HTTP calls and zero
// timers.
func (h *Handler) handleTmdbClientConfiguration(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(p3TmdbClientConfigurationJSON)
	}
}

// --- Video attachments (P3-4) ------------------------------------------------

// p3FindAttachmentSidecar locates the pre-extracted sidecar for one attachment
// index: exactly <index> first, then the lexicographically first <index>.*
// regular file directly inside <DataDir>/attachments/<normalizedItemID>/. Every
// candidate must resolve inside the attachments root, so a symlink escaping
// it is rejected. It never re-demuxes a container and never runs FFmpeg.
func (h *Handler) p3FindAttachmentSidecar(normalizedID string, index int) (root, filePath string) {
	if h.cfg == nil || h.cfg.DataDir == "" || !p2SafeCacheID(normalizedID) {
		return "", ""
	}
	root = filepath.Join(h.cfg.DataDir, "attachments")
	dir := filepath.Join(root, normalizedID)
	base := strconv.Itoa(index)
	candidates := []string{filepath.Join(dir, base)}
	if entries, err := os.ReadDir(dir); err == nil {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), base+".") {
				continue
			}
			names = append(names, entry.Name())
		}
		sort.Strings(names)
		for _, name := range names {
			candidates = append(candidates, filepath.Join(dir, name))
		}
	}
	for _, candidate := range candidates {
		if !p2PathInsideRoot(root, candidate) {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return root, candidate
		}
	}
	return root, ""
}

// handleGetAttachment serves GET /Videos/{videoId}/{mediaSourceId}/Attachments/{index}.
// The item must exist and pass the caller's library/parental ACL, and the
// index must be a non-negative integer. Only a pre-extracted sidecar inside
// <DataDir>/attachments/<normalizedItemID>/ is served; a missing sidecar
// returns the 404 ProblemDetails shape. mediaSourceId is accepted for route
// parity but the sidecar lookup is keyed by item and index only.
func (h *Handler) handleGetAttachment(w http.ResponseWriter, r *http.Request, videoID, mediaSourceID, indexRaw string) {
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	index, err := strconv.Atoi(indexRaw)
	if err != nil || index < 0 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	it, err := h.store.GetItem(videoID, u.ID, false)
	if err != nil {
		writeWireNotFoundProblem(w)
		return
	}
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	root, filePath := h.p3FindAttachmentSidecar(store.NormalizeID(it.ID), index)
	if filePath == "" {
		writeJSON(w, http.StatusNotFound, "Attachment not found.")
		return
	}
	p3ServeFile(w, r, root, filePath, "", "")
}
