package jellyfin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

const maxP2LibraryBodyBytes int64 = 64 * 1024

var (
	errP2LibraryBody = errors.New("invalid library request body")
	// Admin library mutations are rare. Serializing the config and store update
	// as one critical section prevents concurrent requests from overwriting each
	// other's snapshots; it does not create a worker or an idle goroutine.
	p2LibraryMutationMu sync.Mutex
)

type p2MediaPathInfoDTO struct {
	Path string `json:"Path"`
}

type p2LibraryOptionsDTO struct {
	PathInfos []p2MediaPathInfoDTO `json:"PathInfos"`
}

type p2AddVirtualFolderDTO struct {
	LibraryOptions *p2LibraryOptionsDTO `json:"LibraryOptions"`
}

type p2UpdateLibraryOptionsDTO struct {
	Id             string               `json:"Id"`
	LibraryOptions *p2LibraryOptionsDTO `json:"LibraryOptions"`
}

type p2MediaPathDTO struct {
	Name     string              `json:"Name"`
	Path     string              `json:"Path"`
	PathInfo *p2MediaPathInfoDTO `json:"PathInfo"`
}

type p2UpdateMediaPathRequestDTO struct {
	Name     string              `json:"Name"`
	PathInfo *p2MediaPathInfoDTO `json:"PathInfo"`
}

// routeP2LibraryStructure dispatches the Phase 2 library-structure mutations.
// The existing GET branch remains authoritative for GET /Library/VirtualFolders;
// the parent router can therefore call this hook before that branch safely.
func (h *Handler) routeP2LibraryStructure(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	if len(lowSegs) == 0 && lowerTrim != "" {
		lowSegs = splitPath(lowerTrim)
	}
	if len(lowSegs) < 2 || lowSegs[0] != "library" || lowSegs[1] != "virtualfolders" {
		return false
	}

	if len(lowSegs) == 2 {
		switch r.Method {
		case http.MethodGet:
			return false
		case http.MethodPost:
			h.handleP2AddVirtualFolder(w, r)
			return true
		case http.MethodDelete:
			h.handleP2RemoveVirtualFolder(w, r)
			return true
		default:
			writeWireException(w, wireExceptionMethodNotAllowed)
			return true
		}
	}

	if len(lowSegs) == 3 {
		switch lowSegs[2] {
		case "libraryoptions":
			if r.Method == http.MethodPost {
				h.handleP2UpdateLibraryOptions(w, r)
				return true
			}
		case "name":
			if r.Method == http.MethodPost {
				h.handleP2RenameVirtualFolder(w, r)
				return true
			}
		case "paths":
			switch r.Method {
			case http.MethodPost:
				h.handleP2AddMediaPath(w, r)
				return true
			case http.MethodDelete:
				h.handleP2RemoveMediaPath(w, r)
				return true
			}
		}
	}
	if len(lowSegs) == 4 && lowSegs[2] == "paths" && lowSegs[3] == "update" && r.Method == http.MethodPost {
		h.handleP2UpdateMediaPath(w, r)
		return true
	}
	return false
}

func (h *Handler) handleP2AddVirtualFolder(w http.ResponseWriter, r *http.Request) {
	if !p2RequireLibraryAdmin(w, r) || !h.p2Ready(w) {
		return
	}
	q := r.URL.Query()
	name := strings.TrimSpace(queryAny(q, "name", "Name"))
	if err := config.ValidateLibraryName(name); err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	collectionType := strings.ToLower(strings.TrimSpace(queryAny(q, "collectionType", "CollectionType")))
	if collectionType == "" {
		collectionType = "movies"
	}
	if len(collectionType) > 32 || config.ValidateLibraryName(collectionType) != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	refresh, ok := p2RefreshLibrary(w, q)
	if !ok {
		return
	}
	var body p2AddVirtualFolderDTO
	if err := decodeP2LibraryBody(r, &body, true); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	paths, err := h.p2QueryPaths(q)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if body.LibraryOptions != nil {
		optionPaths, err := h.p2NormalizePaths(p2PathInfoStrings(body.LibraryOptions.PathInfos), true)
		if err != nil {
			writeWireException(w, wireExceptionArgument)
			return
		}
		if len(paths) == 0 {
			paths = optionPaths
		}
	}
	prefix := name
	if len(paths) > 0 {
		prefix = paths[0]
	} else {
		prefix, err = config.NormalizeLibraryPath(name, h.cfg.GetMediaDir())
		if err != nil {
			writeWireException(w, wireExceptionArgument)
			return
		}
	}
	lib := config.LibraryConfig{Name: name, CollectionType: collectionType, Prefix: prefix}
	if err := h.p2MutateLibraries(func() error { return h.cfg.AddLibrary(lib) }); err != nil {
		writeP2LibraryError(w, err)
		return
	}
	p2TriggerLibraryRefresh(h, refresh)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP2RemoveVirtualFolder(w http.ResponseWriter, r *http.Request) {
	if !p2RequireLibraryAdmin(w, r) || !h.p2Ready(w) {
		return
	}
	q := r.URL.Query()
	name := strings.TrimSpace(queryAny(q, "name", "Name"))
	if config.ValidateLibraryName(name) != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	refresh, ok := p2RefreshLibrary(w, q)
	if !ok {
		return
	}
	if err := h.p2MutateLibraries(func() error { return h.cfg.RemoveLibrary(name) }); err != nil {
		writeP2LibraryError(w, err)
		return
	}
	p2TriggerLibraryRefresh(h, refresh)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP2UpdateLibraryOptions(w http.ResponseWriter, r *http.Request) {
	if !p2RequireLibraryAdmin(w, r) || !h.p2Ready(w) {
		return
	}
	var body p2UpdateLibraryOptionsDTO
	if err := decodeP2LibraryBody(r, &body, false); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if strings.TrimSpace(body.Id) == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	stored, err := h.store.GetLibrary(store.NormalizeID(body.Id))
	if err != nil {
		writeP2LibraryError(w, err)
		return
	}
	if _, ok := h.cfg.FindLibrary(stored.Name); !ok {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if body.LibraryOptions == nil || len(body.LibraryOptions.PathInfos) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	paths, err := h.p2NormalizePaths(p2PathInfoStrings(body.LibraryOptions.PathInfos), true)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if len(paths) == 0 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if err := h.p2MutateLibraries(func() error {
		return h.cfg.SetLibraryPrefix(stored.Name, paths[0])
	}); err != nil {
		writeP2LibraryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP2RenameVirtualFolder(w http.ResponseWriter, r *http.Request) {
	if !p2RequireLibraryAdmin(w, r) || !h.p2Ready(w) {
		return
	}
	q := r.URL.Query()
	name := strings.TrimSpace(queryAny(q, "name", "Name"))
	newName := strings.TrimSpace(queryAny(q, "newName", "NewName"))
	if name == "" || config.ValidateLibraryName(newName) != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	refresh, ok := p2RefreshLibrary(w, q)
	if !ok {
		return
	}
	if err := h.p2MutateLibraries(func() error { return h.cfg.RenameLibrary(name, newName) }); err != nil {
		writeP2LibraryError(w, err)
		return
	}
	p2TriggerLibraryRefresh(h, refresh)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP2AddMediaPath(w http.ResponseWriter, r *http.Request) {
	if !p2RequireLibraryAdmin(w, r) || !h.p2Ready(w) {
		return
	}
	var body p2MediaPathDTO
	if err := decodeP2LibraryBody(r, &body, false); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if config.ValidateLibraryName(body.Name) != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	refresh, ok := p2RefreshLibrary(w, r.URL.Query())
	if !ok {
		return
	}
	rawPaths := make([]string, 0, 2)
	if body.Path != "" {
		rawPaths = append(rawPaths, body.Path)
	}
	if body.PathInfo != nil {
		rawPaths = append(rawPaths, body.PathInfo.Path)
	}
	if len(rawPaths) == 0 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	paths, err := h.p2NormalizePaths(rawPaths, true)
	if err != nil || len(paths) == 0 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	prefix := paths[0]
	if body.PathInfo != nil {
		prefix = paths[len(paths)-1]
	}
	if err := h.p2MutateLibraries(func() error { return h.cfg.SetLibraryPrefix(body.Name, prefix) }); err != nil {
		writeP2LibraryError(w, err)
		return
	}
	p2TriggerLibraryRefresh(h, refresh)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP2RemoveMediaPath(w http.ResponseWriter, r *http.Request) {
	if !p2RequireLibraryAdmin(w, r) || !h.p2Ready(w) {
		return
	}
	q := r.URL.Query()
	name := strings.TrimSpace(queryAny(q, "name", "Name"))
	rawPath := strings.TrimSpace(queryAny(q, "path", "Path"))
	if config.ValidateLibraryName(name) != nil || rawPath == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	refresh, ok := p2RefreshLibrary(w, q)
	if !ok {
		return
	}
	paths, err := h.p2NormalizePaths([]string{rawPath}, true)
	if err != nil || len(paths) != 1 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	lib, ok := h.cfg.FindLibrary(name)
	if !ok {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if strings.Trim(lib.Prefix, "/") != paths[0] {
		// Removing an already absent location is idempotent.
		p2TriggerLibraryRefresh(h, refresh)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := h.p2MutateLibraries(func() error { return h.cfg.ClearLibraryPrefix(name) }); err != nil {
		writeP2LibraryError(w, err)
		return
	}
	p2TriggerLibraryRefresh(h, refresh)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleP2UpdateMediaPath(w http.ResponseWriter, r *http.Request) {
	if !p2RequireLibraryAdmin(w, r) || !h.p2Ready(w) {
		return
	}
	var body p2UpdateMediaPathRequestDTO
	if err := decodeP2LibraryBody(r, &body, false); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if config.ValidateLibraryName(body.Name) != nil || body.PathInfo == nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	paths, err := h.p2NormalizePaths([]string{body.PathInfo.Path}, true)
	if err != nil || len(paths) != 1 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if err := h.p2MutateLibraries(func() error { return h.cfg.SetLibraryPrefix(body.Name, paths[0]) }); err != nil {
		writeP2LibraryError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func p2RequireLibraryAdmin(w http.ResponseWriter, r *http.Request) bool {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return false
	}
	return true
}

func (h *Handler) p2Ready(w http.ResponseWriter) bool {
	if h == nil || h.cfg == nil || h.store == nil {
		writeWireException(w, wireExceptionInternal)
		return false
	}
	return true
}

func decodeP2LibraryBody(r *http.Request, dst any, optional bool) error {
	if r.Body == nil {
		if optional {
			return nil
		}
		return errP2LibraryBody
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxP2LibraryBodyBytes+1))
	if err != nil || int64(len(raw)) > maxP2LibraryBodyBytes {
		return errP2LibraryBody
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if optional {
			return nil
		}
		return errP2LibraryBody
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return errP2LibraryBody
	}
	return nil
}

func p2RefreshLibrary(w http.ResponseWriter, q map[string][]string) (bool, bool) {
	raw := queryAny(q, "refreshLibrary", "RefreshLibrary")
	if raw == "" {
		return false, true
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return false, false
	}
	return value, true
}

func (h *Handler) p2QueryPaths(q map[string][]string) ([]string, error) {
	keys := make([]string, 0, len(q))
	for key := range q {
		if key != "paths" && strings.EqualFold(key, "paths") {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	keys = append([]string{"paths"}, keys...)
	var raw []string
	for _, key := range keys {
		raw = append(raw, q[key]...)
	}
	return h.p2NormalizePaths(raw, false)
}

func p2PathInfoStrings(infos []p2MediaPathInfoDTO) []string {
	raw := make([]string, len(infos))
	for i := range infos {
		raw[i] = infos[i].Path
	}
	return raw
}

func (h *Handler) p2NormalizePaths(rawPaths []string, required bool) ([]string, error) {
	out := make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		if strings.TrimSpace(raw) == "" && !required {
			continue
		}
		normalized, err := config.NormalizeLibraryPath(raw, h.cfg.GetMediaDir())
		if err != nil {
			return nil, err
		}
		out = append(out, normalized)
	}
	return out, nil
}

// p2MutateLibraries serializes the config write and store sync. If the store
// rejects the new snapshot, the prior config snapshot is restored and synced
// back before the error is returned.
func (h *Handler) p2MutateLibraries(mutate func() error) error {
	if h == nil || h.cfg == nil || h.store == nil {
		return errors.New("library dependencies are not configured")
	}
	p2LibraryMutationMu.Lock()
	defer p2LibraryMutationMu.Unlock()

	before := h.cfg.GetLibraries()
	if err := mutate(); err != nil {
		return err
	}
	if err := h.syncP2Libraries(); err != nil {
		_ = h.cfg.ReplaceLibraries(before)
		_ = h.syncP2Libraries()
		return err
	}
	return nil
}

func (h *Handler) syncP2Libraries() error {
	configured := h.cfg.GetLibraries()
	libraries := make([]store.Library, 0, len(configured))
	for _, lib := range configured {
		libraries = append(libraries, store.Library{
			ID:             store.DeterministicID("library:" + lib.Prefix),
			Name:           lib.Name,
			CollectionType: lib.CollectionType,
			Prefix:         lib.Prefix,
			IsAnime:        lib.IsAnime,
		})
	}
	return h.store.SyncLibraries(libraries)
}

func p2TriggerLibraryRefresh(h *Handler, refresh bool) {
	if refresh && h.scanner != nil {
		h.scanner.TriggerAsync(false)
	}
}

func writeP2LibraryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, config.ErrLibraryNotFound), errors.Is(err, store.ErrNotFound):
		writeWireException(w, wireExceptionResourceNotFound)
	case errors.Is(err, config.ErrLibraryExists), errors.Is(err, config.ErrInvalidLibraryName), errors.Is(err, config.ErrInvalidLibraryPath):
		writeWireException(w, wireExceptionArgument)
	default:
		writeWireException(w, wireExceptionInternal)
	}
}
