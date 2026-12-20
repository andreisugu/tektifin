package jellyfin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

// PlaylistUserPermissions matches Jellyfin.Model.Entities.PlaylistUserPermissions.
type PlaylistUserPermissions struct {
	UserId  string `json:"UserId"`
	CanEdit bool   `json:"CanEdit"`
}

// PlaylistDto matches Jellyfin.Model.Dto.PlaylistDto.
type PlaylistDto struct {
	OpenAccess bool                      `json:"OpenAccess"`
	Shares     []PlaylistUserPermissions `json:"Shares"`
	ItemIds    []string                  `json:"ItemIds"`
}

// PlaylistCreationResult matches Jellyfin.Model.Playlists.PlaylistCreationResult.
type PlaylistCreationResult struct {
	Id string `json:"Id"`
}

// CollectionCreationResult matches Jellyfin.Model.Collections.CollectionCreationResult.
type CollectionCreationResult struct {
	Id string `json:"Id"`
}

func parseGUIDParam(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if len(s) == 32 {
		for _, r := range s {
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return "", false
			}
		}
		return store.NormalizeID(s), true
	}
	if len(s) == 36 && s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-' {
		hexOnly := s[0:8] + s[9:13] + s[14:18] + s[19:23] + s[24:36]
		for _, r := range hexOnly {
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return "", false
			}
		}
		return store.NormalizeID(s), true
	}
	return "", false
}

// isZeroGUID reports whether id is the normalized all-zero (Guid.Empty) form.
// Jellyfin's LibraryManager rejects Guid.Empty lookups with an ArgumentException
// (400 production body), while unknown non-empty GUIDs generally return null.
func isZeroGUID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] != '0' {
			return false
		}
	}
	return true
}

func writePlaylistNotFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, "Playlist not found")
}

func writePlaylistUserNotFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, "User permissions not found")
}

func playlistSharesToDTO(shares []store.PlaylistShare) []PlaylistUserPermissions {
	out := make([]PlaylistUserPermissions, 0, len(shares))
	for _, share := range shares {
		out = append(out, PlaylistUserPermissions{UserId: share.UserID, CanEdit: share.CanEdit})
	}
	return out
}

func playlistSharesFromDTO(shares []PlaylistUserPermissions) ([]store.PlaylistShare, bool) {
	out := make([]store.PlaylistShare, 0, len(shares))
	for _, share := range shares {
		id, ok := parseGUIDParam(share.UserId)
		if !ok {
			return nil, false
		}
		out = append(out, store.PlaylistShare{UserID: id, CanEdit: share.CanEdit})
	}
	return out, true
}

func parseIDListRaw(raw json.RawMessage) ([]string, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, false, nil
	}
	var values []string
	if strings.HasPrefix(trimmed, "\"") {
		var csv string
		if err := json.Unmarshal(raw, &csv); err != nil {
			return nil, false, err
		}
		values = splitCSV(csv)
		if values == nil {
			values = []string{}
		}
	} else {
		if err := json.Unmarshal(raw, &values); err != nil {
			return nil, false, err
		}
		if values == nil {
			values = []string{}
		}
	}
	ids := make([]string, 0, len(values))
	for _, value := range values {
		id, ok := parseGUIDParam(value)
		if !ok {
			return nil, false, fmt.Errorf("invalid guid %q", value)
		}
		ids = append(ids, id)
	}
	return ids, true, nil
}

func parseMediaTypeValue(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "unknown":
		return "Unknown", true
	case "video":
		return "Video", true
	case "audio":
		return "Audio", true
	case "photo":
		return "Photo", true
	case "book":
		return "Book", true
	default:
		return "", false
	}
}

func (h *Handler) inferPlaylistMediaType(ids []string) string {
	for _, id := range ids {
		it, err := h.store.GetItem(id, "", false)
		if err != nil {
			continue
		}
		switch strings.ToLower(it.Kind) {
		case "audio", "song", "musicalbum", "musicartist", "audiobook":
			return "Audio"
		case "photo":
			return "Photo"
		case "book":
			return "Book"
		default:
			return "Video"
		}
	}
	// Jellyfin falls back to Audio when no item establishes a media type.
	return "Audio"
}

func (h *Handler) handleCreatePlaylist(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 64*1024+1))
	if err != nil || len(rawBody) > 64*1024 {
		writeWireRequestValidationProblem(w)
		return
	}
	bodyPresent := len(bytes.TrimSpace(rawBody)) > 0
	var body struct {
		Name      *string                   `json:"Name"`
		Ids       json.RawMessage           `json:"Ids"`
		UserId    *string                   `json:"UserId"`
		MediaType *string                   `json:"MediaType"`
		Users     []PlaylistUserPermissions `json:"Users"`
		IsPublic  *bool                     `json:"IsPublic"`
	}
	if bodyPresent {
		if err := json.Unmarshal(rawBody, &body); err != nil {
			writeWireRequestValidationProblem(w)
			return
		}
		if body.Name == nil {
			writeWireValidationProblem(w, "$", "JSON deserialization for type 'Jellyfin.Api.Models.PlaylistDtos.CreatePlaylistDto' was missing required properties, including the following: Name")
			return
		}
	}

	q := r.URL.Query()
	name := queryAny(q, "name", "Name")
	if name == "" {
		if bodyPresent {
			name = *body.Name
		} else {
			// Jellyfin throws on a null name when neither body nor query supplied it.
			writeWireException(w, wireExceptionInternal)
			return
		}
	}

	var ids []string
	bodyIDsProvided := false
	if bodyPresent {
		parsed, provided, err := parseIDListRaw(body.Ids)
		if err != nil {
			writeWireRequestValidationProblem(w)
			return
		}
		ids, bodyIDsProvided = parsed, provided
	}
	if queryIDs := splitCSV(queryAny(q, "ids", "Ids")); len(queryIDs) > 0 {
		ids = make([]string, 0, len(queryIDs))
		for _, rawID := range queryIDs {
			id, ok := parseGUIDParam(rawID)
			if !ok {
				writeWireValidationProblem(w, "ids", fmt.Sprintf("The value '%s' is not valid.", rawID))
				return
			}
			ids = append(ids, id)
		}
		bodyIDsProvided = true
	}
	if !bodyIDsProvided {
		ids = nil
	}

	mediaType := ""
	if rawMT := queryAny(q, "mediaType", "MediaType"); rawMT != "" {
		mt, ok := parseMediaTypeValue(rawMT)
		if !ok {
			writeWireValidationProblem(w, "mediaType", fmt.Sprintf("The value '%s' is not valid.", rawMT))
			return
		}
		mediaType = mt
	} else if body.MediaType != nil && strings.TrimSpace(*body.MediaType) != "" {
		mt, ok := parseMediaTypeValue(*body.MediaType)
		if !ok {
			writeWireValidationProblem(w, "$", "The JSON value could not be converted to Jellyfin.Data.Enums.MediaType.")
			return
		}
		mediaType = mt
	}
	if mediaType == "" || mediaType == "Unknown" {
		mediaType = h.inferPlaylistMediaType(ids)
	}

	targetUserID := ""
	if rawUser := queryAny(q, "userId", "UserId"); rawUser != "" {
		id, ok := parseGUIDParam(rawUser)
		if !ok {
			writeWireValidationProblem(w, "userId", fmt.Sprintf("The value '%s' is not valid.", rawUser))
			return
		}
		targetUserID = id
	} else if body.UserId != nil {
		id, ok := parseGUIDParam(*body.UserId)
		if !ok {
			writeWireValidationProblem(w, "UserId", fmt.Sprintf("The value '%s' is not valid.", *body.UserId))
			return
		}
		targetUserID = id
	}
	if targetUserID == "" {
		targetUserID = u.ID
	}
	if targetUserID != u.ID && !u.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}

	shares, ok := playlistSharesFromDTO(body.Users)
	if !ok {
		writeWireRequestValidationProblem(w)
		return
	}
	for _, id := range ids {
		if _, err := h.store.GetItem(id, "", false); err != nil {
			writeWireException(w, wireExceptionArgument)
			return
		}
	}
	openAccess := false
	if bodyPresent {
		openAccess = true
		if body.IsPublic != nil {
			openAccess = *body.IsPublic
		}
	}
	pl, err := h.store.CreatePlaylistWithOptions(store.PlaylistCreationOptions{
		UserID:     targetUserID,
		Name:       name,
		ItemIDs:    ids,
		MediaType:  mediaType,
		OpenAccess: openAccess,
		Shares:     shares,
	})
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	writeJSON(w, http.StatusOK, PlaylistCreationResult{Id: pl.ID})
}

func (h *Handler) handleUpdatePlaylist(w http.ResponseWriter, r *http.Request, rawPlaylistID string) {
	u := currentUser(r)
	playlistID, ok := parseGUIDParam(rawPlaylistID)
	if !ok {
		writeWireValidationProblem(w, "playlistId", fmt.Sprintf("The value '%s' is not valid.", rawPlaylistID))
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 32*1024+1))
	if err != nil || len(rawBody) > 32*1024 || len(bytes.TrimSpace(rawBody)) == 0 {
		writeWireRequestValidationProblem(w)
		return
	}
	if strings.TrimSpace(string(rawBody)) == "null" {
		writeWireRequestValidationProblem(w)
		return
	}
	var body struct {
		Name     *string                    `json:"Name"`
		Ids      json.RawMessage            `json:"Ids"`
		Users    *[]PlaylistUserPermissions `json:"Users"`
		IsPublic *bool                      `json:"IsPublic"`
	}
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	opts := store.PlaylistUpdateOptions{
		Name:       body.Name,
		OpenAccess: body.IsPublic,
	}
	if ids, provided, err := parseIDListRaw(body.Ids); err != nil {
		writeWireRequestValidationProblem(w)
		return
	} else if provided {
		opts.ItemIDs = &ids
	}
	if body.Users != nil {
		shares, ok := playlistSharesFromDTO(*body.Users)
		if !ok {
			writeWireRequestValidationProblem(w)
			return
		}
		opts.Shares = &shares
	}
	switch err := h.store.UpdatePlaylistForUser(u.ID, playlistID, opts); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrNotFound):
		writePlaylistNotFound(w)
	case errors.Is(err, store.ErrForbidden):
		writeAuthorizationDenied(w)
	default:
		writeWireException(w, wireExceptionInternal)
	}
}

func (h *Handler) handleGetPlaylist(w http.ResponseWriter, r *http.Request, rawPlaylistID string) {
	u := currentUser(r)
	playlistID, ok := parseGUIDParam(rawPlaylistID)
	if !ok {
		writeWireValidationProblem(w, "playlistId", fmt.Sprintf("The value '%s' is not valid.", rawPlaylistID))
		return
	}
	pl, err := h.store.GetPlaylist(playlistID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writePlaylistNotFound(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	if !pl.VisibleTo(u.ID) {
		writePlaylistNotFound(w)
		return
	}
	itemIDs, err := h.store.GetPlaylistItemIDs(pl.ID)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, PlaylistDto{
		OpenAccess: pl.OpenAccess,
		Shares:     playlistSharesToDTO(pl.Shares),
		ItemIds:    itemIDs,
	})
}

func (h *Handler) handleGetPlaylistUsers(w http.ResponseWriter, r *http.Request, rawPlaylistID string) {
	u := currentUser(r)
	playlistID, ok := parseGUIDParam(rawPlaylistID)
	if !ok {
		writeWireValidationProblem(w, "playlistId", fmt.Sprintf("The value '%s' is not valid.", rawPlaylistID))
		return
	}
	pl, err := h.store.GetPlaylist(playlistID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writePlaylistNotFound(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	if !pl.VisibleTo(u.ID) {
		writePlaylistNotFound(w)
		return
	}
	if pl.UserID != u.ID {
		writeAuthorizationDenied(w)
		return
	}
	writeJSON(w, http.StatusOK, playlistSharesToDTO(pl.Shares))
}

func (h *Handler) handleGetPlaylistUser(w http.ResponseWriter, r *http.Request, rawPlaylistID, rawUserID string) {
	u := currentUser(r)
	playlistID, ok := parseGUIDParam(rawPlaylistID)
	if !ok {
		writeWireValidationProblem(w, "playlistId", fmt.Sprintf("The value '%s' is not valid.", rawPlaylistID))
		return
	}
	targetID, ok := parseGUIDParam(rawUserID)
	if !ok {
		writeWireValidationProblem(w, "userId", fmt.Sprintf("The value '%s' is not valid.", rawUserID))
		return
	}
	pl, err := h.store.GetPlaylist(playlistID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writePlaylistNotFound(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	if !pl.VisibleTo(u.ID) {
		writePlaylistNotFound(w)
		return
	}
	if pl.UserID == u.ID {
		// Jellyfin's owner branch returns the calling owner's own permissions
		// regardless of the path userId.
		writeJSON(w, http.StatusOK, PlaylistUserPermissions{UserId: u.ID, CanEdit: true})
		return
	}
	callerShare, hasCallerShare := pl.ShareFor(u.ID)
	permitted := (hasCallerShare && callerShare.CanEdit) || targetID == u.ID
	if !permitted {
		writeAuthorizationDenied(w)
		return
	}
	share, exists := pl.ShareFor(targetID)
	if !exists {
		writePlaylistUserNotFound(w)
		return
	}
	writeJSON(w, http.StatusOK, PlaylistUserPermissions{UserId: share.UserID, CanEdit: share.CanEdit})
}

func (h *Handler) handleUpdatePlaylistUser(w http.ResponseWriter, r *http.Request, rawPlaylistID, rawUserID string) {
	u := currentUser(r)
	playlistID, ok := parseGUIDParam(rawPlaylistID)
	if !ok {
		writeWireValidationProblem(w, "playlistId", fmt.Sprintf("The value '%s' is not valid.", rawPlaylistID))
		return
	}
	targetID, ok := parseGUIDParam(rawUserID)
	if !ok {
		writeWireValidationProblem(w, "userId", fmt.Sprintf("The value '%s' is not valid.", rawUserID))
		return
	}
	pl, err := h.store.GetPlaylist(playlistID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writePlaylistNotFound(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	if !pl.VisibleTo(u.ID) {
		writePlaylistNotFound(w)
		return
	}
	if pl.UserID != u.ID {
		writeAuthorizationDenied(w)
		return
	}
	canEdit := false
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 16*1024+1))
	if err != nil || len(rawBody) > 16*1024 {
		writeWireRequestValidationProblem(w)
		return
	}
	if len(bytes.TrimSpace(rawBody)) > 0 {
		var body struct {
			CanEdit *bool `json:"CanEdit"`
		}
		if err := json.Unmarshal(rawBody, &body); err != nil {
			writeWireRequestValidationProblem(w)
			return
		}
		if body.CanEdit != nil {
			canEdit = *body.CanEdit
		}
	}
	switch err := h.store.AddPlaylistShare(u.ID, pl.ID, targetID, canEdit); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrNotFound):
		writePlaylistNotFound(w)
	case errors.Is(err, store.ErrForbidden):
		writeAuthorizationDenied(w)
	default:
		writeWireException(w, wireExceptionInternal)
	}
}

func (h *Handler) handleRemovePlaylistUser(w http.ResponseWriter, r *http.Request, rawPlaylistID, rawUserID string) {
	u := currentUser(r)
	playlistID, ok := parseGUIDParam(rawPlaylistID)
	if !ok {
		writeWireValidationProblem(w, "playlistId", fmt.Sprintf("The value '%s' is not valid.", rawPlaylistID))
		return
	}
	targetID, ok := parseGUIDParam(rawUserID)
	if !ok {
		writeWireValidationProblem(w, "userId", fmt.Sprintf("The value '%s' is not valid.", rawUserID))
		return
	}
	pl, err := h.store.GetPlaylist(playlistID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writePlaylistNotFound(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	if !pl.VisibleTo(u.ID) {
		writePlaylistNotFound(w)
		return
	}
	if !pl.EditableBy(u.ID) {
		writeAuthorizationDenied(w)
		return
	}
	// Jellyfin 10.10.7's RemoveUserFromShares builds `share` from the
	// controller lookup and removes it from a freshly loaded list by reference,
	// so the removal never matches and the unchanged playlist is re-saved (a
	// 204 no-op). Shares are replaced or cleared through update instead.
	if _, exists := pl.ShareFor(targetID); !exists {
		writePlaylistUserNotFound(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) playlistQueryUserID(r *http.Request, caller *store.User, requireAdminForOther bool) (string, bool) {
	raw := queryAny(r.URL.Query(), "userId", "UserId")
	if raw == "" {
		return caller.ID, true
	}
	id, ok := parseGUIDParam(raw)
	if !ok {
		return "", false
	}
	if requireAdminForOther && id != caller.ID && !caller.IsAdmin {
		return "", false
	}
	return id, true
}

func (h *Handler) handlePlaylistItems(w http.ResponseWriter, r *http.Request, rawPlaylistID string) {
	u := currentUser(r)
	playlistID, ok := parseGUIDParam(rawPlaylistID)
	if !ok {
		writeWireValidationProblem(w, "playlistId", fmt.Sprintf("The value '%s' is not valid.", rawPlaylistID))
		return
	}
	pl, err := h.store.GetPlaylist(playlistID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writePlaylistNotFound(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	switch r.Method {
	case http.MethodGet:
		targetID := u.ID
		if raw := queryAny(r.URL.Query(), "userId", "UserId"); raw != "" {
			id, ok := parseGUIDParam(raw)
			if !ok {
				writeWireValidationProblem(w, "userId", fmt.Sprintf("The value '%s' is not valid.", raw))
				return
			}
			if id != u.ID && !u.IsAdmin {
				writeAuthorizationDenied(w)
				return
			}
			targetID = id
		}
		if !pl.VisibleTo(targetID) {
			writePlaylistNotFound(w)
			return
		}
		targetUser := u
		if targetID != u.ID {
			if tu, err := h.store.GetUserByID(targetID); err == nil {
				targetUser = tu
			}
		}
		items, _ := h.store.GetPlaylistItems(pl.ID, targetID)
		dtos := make([]BaseItemDto, 0, len(items))
		for _, it := range items {
			if !h.canAccessItem(targetUser, it) {
				continue
			}
			dto := toBaseItemDtoForUser(it, h.serverID, false, targetUser, nil)
			dto.PlaylistItemId = it.ID
			dtos = append(dtos, dto)
		}
		writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: len(dtos), StartIndex: 0})
	case http.MethodPost:
		targetID, ok := h.playlistQueryUserID(r, u, true)
		if !ok {
			writeWireException(w, wireExceptionSecurity)
			return
		}
		if !pl.VisibleTo(targetID) {
			writePlaylistNotFound(w)
			return
		}
		if !pl.EditableBy(targetID) {
			writeAuthorizationDenied(w)
			return
		}
		ids := splitCSV(queryAny(r.URL.Query(), "ids", "Ids"))
		normalized := make([]string, 0, len(ids))
		for _, rawID := range ids {
			if id, ok := parseGUIDParam(rawID); ok {
				if isZeroGUID(id) {
					// GetItemById(Guid.Empty) throws in Jellyfin's LibraryManager.
					writeWireException(w, wireExceptionArgument)
					return
				}
				normalized = append(normalized, id)
			}
		}
		_ = h.store.AddPlaylistItems(pl.ID, normalized)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		if !pl.VisibleTo(u.ID) {
			writePlaylistNotFound(w)
			return
		}
		if !pl.EditableBy(u.ID) {
			writeAuthorizationDenied(w)
			return
		}
		ids := splitCSV(queryAny(r.URL.Query(), "entryIds", "EntryIds", "ids", "Ids"))
		_ = h.store.RemovePlaylistItems(pl.ID, ids)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeWireException(w, wireExceptionMethodNotAllowed)
	}
}

func (h *Handler) handleMovePlaylistItem(w http.ResponseWriter, r *http.Request, rawPlaylistID, itemID, rawIndex string) {
	u := currentUser(r)
	newIndex, err := strconv.Atoi(rawIndex)
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	playlistID, ok := parseGUIDParam(rawPlaylistID)
	if !ok {
		writeWireValidationProblem(w, "playlistId", fmt.Sprintf("The value '%s' is not valid.", rawPlaylistID))
		return
	}
	pl, err := h.store.GetPlaylist(playlistID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writePlaylistNotFound(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	if !pl.VisibleTo(u.ID) {
		writePlaylistNotFound(w)
		return
	}
	if !pl.EditableBy(u.ID) {
		writeAuthorizationDenied(w)
		return
	}
	switch err := h.store.MovePlaylistItem(u.ID, pl.ID, itemID, newIndex, true); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, store.ErrNotFound):
		writeWireException(w, wireExceptionResourceNotFound)
	case errors.Is(err, store.ErrForbidden):
		writeAuthorizationDenied(w)
	default:
		writeWireException(w, wireExceptionArgument)
	}
}

func canManageCollections(u *store.User) bool {
	return u != nil && (u.IsAdmin || u.Policy.EnableCollectionManagement)
}

// handleListPlaylists serves the custom Tektifin GET /Playlists convenience
// route (the official 10.10.7 OpenAPI surface has no playlist-list GET).
func (h *Handler) handleListPlaylists(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	pls, _ := h.store.ListPlaylists(u.ID)
	dtos := make([]BaseItemDto, 0, len(pls))
	for _, pl := range pls {
		dtos = append(dtos, toPlaylistDto(pl, h.serverID))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: len(dtos), StartIndex: 0})
}

// legacyPlaylistsViewID is accepted as a parent and preference alias. Emitted
// views use playlistsViewID so each user's named view has a stable distinct ID.
func legacyPlaylistsViewID() string {
	return store.DeterministicID("virtual:playlists")
}

func playlistsViewID(userID string) string {
	return store.DeterministicID("virtual:playlists:user:" + store.NormalizeID(userID))
}

func playlistsViewPreferenceIDs(userID string) []string {
	return []string{playlistsViewID(userID), legacyPlaylistsViewID()}
}

func (h *Handler) newPlaylistsViewDto(userID string) BaseItemDto {
	id := playlistsViewID(userID)
	return BaseItemDto{
		Name:              "Playlists",
		ServerId:          h.serverID,
		Id:                id,
		SortName:          "playlists",
		Type:              "UserView",
		CollectionType:    "playlists",
		IsFolder:          true,
		LocationType:      "FileSystem",
		Genres:            []string{},
		ProviderIds:       map[string]string{},
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		UserData:          UserItemDataDto{Key: id, ItemId: id},
	}
}

// playlistPathUserID returns the user segment from /Users/{userID}/Items,
// including the /jellyfin and /emby aliases. Other item routes return empty.
func playlistPathUserID(r *http.Request) string {
	segs := splitPath(r.URL.Path)
	if len(segs) >= 3 && strings.EqualFold(segs[len(segs)-3], "users") && strings.EqualFold(segs[len(segs)-1], "items") {
		return segs[len(segs)-2]
	}
	return ""
}

func (h *Handler) isPlaylistsViewParent(r *http.Request, parentID string) bool {
	id := store.NormalizeID(parentID)
	if id == "" {
		return false
	}
	if id == legacyPlaylistsViewID() {
		return true
	}
	candidateIDs := []string{queryAny(r.URL.Query(), "userId", "UserId"), playlistPathUserID(r)}
	if caller := currentUser(r); caller != nil {
		candidateIDs = append(candidateIDs, caller.ID)
	}
	for _, userID := range candidateIDs {
		if userID != "" && id == playlistsViewID(userID) {
			return true
		}
	}
	return false
}

// scanVisiblePlaylists walks the store's existing owner index and applies the
// playlist share ACL. firstOnly implements the UserViews existence check without
// retaining every visible playlist; parent queries request the complete visible set.
func (h *Handler) scanVisiblePlaylists(userID string, firstOnly bool) ([]store.Playlist, error) {
	targetID := store.NormalizeID(userID)
	out := make([]store.Playlist, 0)
	if targetID == "" {
		return out, nil
	}
	users, err := h.store.ListUsers()
	if err != nil {
		return nil, err
	}
	for i := range users {
		playlists, err := h.store.ListPlaylists(users[i].ID)
		if err != nil {
			return nil, err
		}
		for _, pl := range playlists {
			visible := pl.OpenAccess || pl.UserID == targetID
			if !visible {
				full, err := h.store.GetPlaylist(pl.ID)
				if err != nil {
					return nil, err
				}
				pl = *full
				visible = pl.VisibleTo(targetID)
			}
			if !visible {
				continue
			}
			out = append(out, pl)
			if firstOnly {
				return out, nil
			}
		}
	}
	if !firstOnly {
		sort.Slice(out, func(i, j int) bool {
			left, right := store.SortName(out[i].Name), store.SortName(out[j].Name)
			if left != right {
				return left < right
			}
			leftName, rightName := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
			if leftName != rightName {
				return leftName < rightName
			}
			return out[i].ID < out[j].ID
		})
	}
	return out, nil
}

func (h *Handler) handlePlaylistViewItems(w http.ResponseWriter, r *http.Request) {
	u, ok := h.resolveUserDataTargetP17(w, r, playlistPathUserID(r))
	if !ok {
		return
	}
	playlists, err := h.scanVisiblePlaylists(u.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos := make([]BaseItemDto, 0, len(playlists))
	for _, pl := range playlists {
		dtos = append(dtos, toPlaylistDto(pl, h.serverID))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: len(dtos), StartIndex: 0})
}
