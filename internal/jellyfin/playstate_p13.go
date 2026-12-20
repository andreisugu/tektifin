package jellyfin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

// playstateBodyFromQuery builds the JSON body that handlePlaybackProgress
// expects, mapping the PlayingItems query parameters onto body fields. The
// existing pipeline reads ItemId/MediaSourceId/PositionTicks/IsPaused/
// AudioStreamIndex/SubtitleStreamIndex from the body; PlayingItems aliases
// carry them as query parameters instead.
func playstateBodyFromQuery(itemID string, q map[string][]string) []byte {
	body := map[string]any{"ItemId": itemID}
	if v := queryAny(q, "mediaSourceId", "MediaSourceId"); v != "" {
		body["MediaSourceId"] = v
	}
	if v := queryAny(q, "playSessionId", "PlaySessionId"); v != "" {
		body["PlaySessionId"] = v
	}
	if v := queryAny(q, "playMethod", "PlayMethod"); v != "" {
		body["PlayMethod"] = v
	}
	if v := queryAny(q, "positionTicks", "PositionTicks"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			body["PositionTicks"] = n
		}
	}
	if v := queryTriBool(q, "isPaused", "IsPaused"); v != nil {
		body["IsPaused"] = *v
	}
	if v := queryTriBool(q, "isMuted", "IsMuted"); v != nil {
		body["IsMuted"] = *v
	}
	if v := queryTriBool(q, "canSeek", "CanSeek"); v != nil {
		body["CanSeek"] = *v
	}
	if v := queryAny(q, "audioStreamIndex", "AudioStreamIndex"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			body["AudioStreamIndex"] = n
		}
	}
	if v := queryAny(q, "subtitleStreamIndex", "SubtitleStreamIndex"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			body["SubtitleStreamIndex"] = n
		}
	}
	raw, _ := json.Marshal(body)
	return raw
}

// playstateForward re-issues the request with a synthetic JSON body so the
// existing handlePlaybackProgress pipeline (store.UpdateProgress, active
// session tracking, watch history, scrobble, UserDataChanged) is reused
// unchanged. isStopped maps DELETE /PlayingItems/{id} to the stopped path.
func (h *Handler) playstateForward(w http.ResponseWriter, r *http.Request, itemID string, isStopped bool) {
	body := playstateBodyFromQuery(itemID, r.URL.Query())
	clone := r.Clone(r.Context())
	clone.Body = io.NopCloser(bytes.NewReader(body))
	clone.ContentLength = int64(len(body))
	clone.Header.Set("Content-Type", "application/json")
	h.handlePlaybackProgress(w, clone, isStopped)
}

// handlePlayingItemsStart serves POST /PlayingItems/{itemId} (OnPlaybackStart).
func (h *Handler) handlePlayingItemsStart(w http.ResponseWriter, r *http.Request, itemID string) {
	h.playstateForward(w, r, itemID, false)
}

// handlePlayingItemsStopped serves DELETE /PlayingItems/{itemId} (OnPlaybackStopped).
func (h *Handler) handlePlayingItemsStopped(w http.ResponseWriter, r *http.Request, itemID string) {
	h.playstateForward(w, r, itemID, true)
}

// handlePlayingItemsProgress serves POST /PlayingItems/{itemId}/Progress (OnPlaybackProgress).
func (h *Handler) handlePlayingItemsProgress(w http.ResponseWriter, r *http.Request, itemID string) {
	h.playstateForward(w, r, itemID, false)
}

// resolveRatingTarget validates that the caller may rate on behalf of targetUID.
// Self-rating is always allowed; admins may rate for any user.
func (h *Handler) resolveRatingTarget(w http.ResponseWriter, r *http.Request) (caller, target *store.User, ok bool) {
	caller = currentUser(r)
	targetUID := queryAny(r.URL.Query(), "userId", "UserId")
	if targetUID == "" {
		targetUID = caller.ID
	}
	targetUID = store.NormalizeID(targetUID)
	if targetUID == caller.ID {
		return caller, caller, true
	}
	if !caller.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return nil, nil, false
	}
	target, err := h.store.GetUserByID(targetUID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, "User not found")
		return nil, nil, false
	}
	return caller, target, true
}

// playstateRatingDTO builds the response from the same hydrated user data used
// by every other item response, including nullable likes and rating.
func (h *Handler) playstateRatingDTO(target *store.User, itemID string) UserItemDataDto {
	it, err := h.store.GetItem(itemID, target.ID, false)
	if err != nil {
		return UserItemDataDto{Key: itemID, ItemId: itemID}
	}
	return toUserDataDto(it)
}

// handleUpdateRating serves POST /UserItems/{itemId}/Rating (UpdateUserItemRating).
// Query params: userId (optional, defaults to caller), likes (true|false).
func (h *Handler) handleUpdateRating(w http.ResponseWriter, r *http.Request, itemID string) {
	_, target, ok := h.resolveRatingTarget(w, r)
	if !ok {
		return
	}
	it, err := h.store.GetItem(itemID, target.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(target, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	likesRaw := queryAny(r.URL.Query(), "likes", "Likes")
	if likesRaw == "" {
		// Official 10.10.7 treats an omitted nullable likes value as clearing
		// both Likes and Rating; the unofficial rating query parameter is ignored.
		if err := h.store.ClearPlaystateRating(target.ID, itemID); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
	} else {
		var likes bool
		switch {
		case strings.EqualFold(likesRaw, "true"):
			likes = true
		case strings.EqualFold(likesRaw, "false"):
			likes = false
		default:
			writeWireValidationProblem(w, "likes", fmt.Sprintf("The value '%s' is not valid.", likesRaw))
			return
		}
		rating := 1.0
		if likes {
			rating = 10.0
		}
		if err := h.store.SetPlaystateRating(target.ID, itemID, &likes, &rating); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
	}
	writeJSON(w, http.StatusOK, h.playstateRatingDTO(target, itemID))
}

// handleDeleteRating serves DELETE /UserItems/{itemId}/Rating (DeleteUserItemRating).
// Clears only the rating/likes; all other user data is preserved.
func (h *Handler) handleDeleteRating(w http.ResponseWriter, r *http.Request, itemID string) {
	_, target, ok := h.resolveRatingTarget(w, r)
	if !ok {
		return
	}
	it, err := h.store.GetItem(itemID, target.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(target, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	if err := h.store.ClearPlaystateRating(target.ID, itemID); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, h.playstateRatingDTO(target, itemID))
}

// handleItemIntros serves GET /Items/{itemId}/Intros (GetIntros) and its
// /Users/{userId}/Items/{itemId}/Intros alias. Returns intro segments already
// stored on the item (MKV chapters or AniSkip) as BaseItemDto entries in a
// QueryResult. Items without intro segments return an empty QueryResult.
func (h *Handler) handleItemIntros(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	it, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	dtos := make([]BaseItemDto, 0, len(it.Segments))
	for i, seg := range it.Segments {
		if !strings.EqualFold(seg.Type, "Intro") {
			continue
		}
		segID := store.DeterministicID(fmt.Sprintf("intro:%s:%d", it.ID, i))
		runtime := seg.EndTicks - seg.StartTicks
		name := "Intro"
		if len(it.Segments) > 1 {
			name = fmt.Sprintf("Intro #%d", i+1)
		}
		dtos = append(dtos, BaseItemDto{
			Name:              name,
			ServerId:          h.serverID,
			Id:                segID,
			SortName:          strings.ToLower(name),
			Type:              "Video",
			ExtraType:         "Intro",
			MediaType:         "Video",
			IsFolder:          false,
			LocationType:      "Virtual",
			RunTimeTicks:      &runtime,
			Genres:            []string{},
			ProviderIds:       map[string]string{},
			ImageTags:         map[string]string{},
			BackdropImageTags: []string{},
			UserData:          UserItemDataDto{Key: segID, ItemId: segID},
		})
	}
	writeJSON(w, http.StatusOK, QueryResult{
		Items:            dtos,
		TotalRecordCount: len(dtos),
		StartIndex:       0,
	})
}
