package jellyfin

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

const (
	maxPlaybackBodyP17Bytes = 32 * 1024
	// maxPlaybackQueueP17Items bounds per-session queue memory; the official
	// queue-length limit has not been probed.
	maxPlaybackQueueP17Items = 256
)

type playbackOperationP17 uint8

const (
	playbackStartP17 playbackOperationP17 = iota
	playbackProgressP17
	playbackStopP17
)

// playbackBodyP17 covers the PlaybackStartInfo/PlaybackProgressInfo fields used
// by the session projection and the PlaybackStopInfo fields used by the stop
// pipeline. SessionId is decoded but never used for targeting.
type playbackBodyP17 struct {
	ItemID              string      `json:"ItemId"`
	SessionID           string      `json:"SessionId"`
	MediaSourceID       string      `json:"MediaSourceId"`
	LiveStreamID        string      `json:"LiveStreamId"`
	PlaySessionID       string      `json:"PlaySessionId"`
	PositionTicks       *int64      `json:"PositionTicks"`
	CanSeek             bool        `json:"CanSeek"`
	IsPaused            bool        `json:"IsPaused"`
	IsMuted             bool        `json:"IsMuted"`
	VolumeLevel         *int        `json:"VolumeLevel"`
	PlayMethod          string      `json:"PlayMethod"`
	PlaybackOrder       string      `json:"PlaybackOrder"`
	RepeatMode          string      `json:"RepeatMode"`
	AudioStreamIndex    *int        `json:"AudioStreamIndex"`
	SubtitleStreamIndex *int        `json:"SubtitleStreamIndex"`
	PlaylistItemID      string      `json:"PlaylistItemId"`
	NowPlayingQueue     []QueueItem `json:"NowPlayingQueue"`
	Failed              bool        `json:"Failed"`
}

func p17PositionValue(position *int64) int64 {
	if position == nil {
		return 0
	}
	return *position
}

func p17MediaSourceID(itemID, mediaSourceID string) string {
	if id := store.NormalizeID(mediaSourceID); id != "" {
		return id
	}
	if id := store.NormalizeID(itemID); id != "" {
		return id
	}
	return strings.Repeat("0", 32)
}

func p17PlayMethod(value string) string {
	if value == "" {
		return "DirectPlay"
	}
	return value
}

func p17RepeatMode(value string) string {
	if value == "" {
		return "RepeatNone"
	}
	return value
}

func p17PlaybackOrder(value string) string {
	if value == "" {
		return "Default"
	}
	return value
}

func p17NormalizeQueue(queue []QueueItem) ([]QueueItem, []string) {
	if queue == nil {
		return nil, nil
	}
	normalized := make([]QueueItem, len(queue))
	ids := make([]string, 0, len(queue))
	for i, item := range queue {
		item.Id = store.NormalizeID(item.Id)
		normalized[i] = item
		if item.Id != "" {
			ids = append(ids, item.Id)
		}
	}
	return normalized, ids
}

func (h *Handler) mutatePlaybackUserDataP17(op playbackOperationP17, userID string, it *store.Item, body *playbackBodyP17) (*store.UserData, error) {
	if op == playbackStopP17 && body.Failed {
		return it.UserData, nil
	}
	var ud *store.UserData
	var err error
	switch op {
	case playbackStartP17:
		ud, err = h.store.StartPlaybackP17(userID, it.ID, 0)
	case playbackProgressP17:
		ud, err = h.store.ProgressPlaybackP17(userID, it.ID, body.PositionTicks)
	case playbackStopP17:
		ud, err = h.store.StopPlaybackP17(userID, it.ID, body.PositionTicks, body.Failed)
	}
	if errors.Is(err, store.ErrPlaybackP17UnsupportedKind) {
		// Other item kinds retain the pre-P1-7 mapping until official semantics
		// are captured; Movie and Episode never use this fallback.
		ud, err = h.store.UpdateProgress(userID, it.ID, p17PositionValue(body.PositionTicks), op == playbackStopP17)
	}
	return ud, err
}

func (h *Handler) rememberPlaybackSeriesPrefP17(userID string, it *store.Item, body *playbackBodyP17) {
	if it.SeriesID == "" || (body.AudioStreamIndex == nil && body.SubtitleStreamIndex == nil) {
		return
	}
	var audioLang, subLang string
	subOff := false
	if body.AudioStreamIndex != nil {
		for _, stream := range it.Streams {
			if stream.StreamType == "Audio" && stream.StreamIndex == *body.AudioStreamIndex {
				audioLang = stream.Language
				break
			}
		}
	}
	if body.SubtitleStreamIndex != nil {
		if *body.SubtitleStreamIndex < 0 {
			subOff = true
		} else {
			for _, stream := range it.Streams {
				if stream.StreamType == "Subtitle" && stream.StreamIndex == *body.SubtitleStreamIndex {
					subLang = stream.Language
					break
				}
			}
		}
	}
	if audioLang != "" || subLang != "" || subOff {
		_ = h.store.SetSeriesPref(userID, it.SeriesID, audioLang, subLang, subOff)
	}
}

func (h *Handler) handlePlaybackLifecycleP17(w http.ResponseWriter, r *http.Request, op playbackOperationP17) {
	u := currentUser(r)
	sess := currentSession(r)
	var body playbackBodyP17
	if err := decodeP17StrictBody(r, maxPlaybackBodyP17Bytes, &body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if op == playbackStopP17 && body.PositionTicks != nil && *body.PositionTicks < 0 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if len(body.NowPlayingQueue) > maxPlaybackQueueP17Items {
		writeWireRequestValidationProblem(w)
		return
	}

	itemID := store.NormalizeID(body.ItemID)
	var it *store.Item
	if itemID != "" {
		var err error
		it, err = h.store.GetItem(itemID, u.ID, true)
		if err != nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !h.canAccessItem(u, it) {
			writeWireException(w, wireExceptionSecurity)
			return
		}
	}

	mediaSourceID := p17MediaSourceID(itemID, body.MediaSourceID)
	if op == playbackStopP17 {
		position := "nil"
		if body.PositionTicks != nil {
			position = strconv.FormatInt(*body.PositionTicks, 10)
		}
		signature := strings.Join([]string{itemID, mediaSourceID, body.PlaySessionID, position, fmt.Sprintf("%v", body.NowPlayingQueue), strconv.FormatBool(body.Failed)}, "\x00")
		done, duplicate := h.beginPlaystateStop(sess.Token, signature)
		if duplicate {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		defer done()
	} else {
		h.resetPlaystateStop(sess.Token)
	}

	wasPlayed := it != nil && it.UserData != nil && it.UserData.Played
	var ud *store.UserData
	if it != nil {
		if op != playbackStopP17 || !body.Failed {
			h.rememberPlaybackSeriesPrefP17(u.ID, it, &body)
		}
		var err error
		ud, err = h.mutatePlaybackUserDataP17(op, u.ID, it, &body)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrPlaybackP17NegativePosition):
				writeWireException(w, wireExceptionArgument)
			case errors.Is(err, store.ErrNotFound):
				writeWireException(w, wireExceptionResourceNotFound)
			default:
				writeWireException(w, wireExceptionInternal)
			}
			return
		}
	}
	justCompleted := it != nil && !wasPlayed && !body.Failed && ud != nil && ud.Played
	previous, hadPrevious := h.active.Get(sess.Token)

	if op == playbackStopP17 {
		if it != nil && !body.Failed {
			watchedSec := p17PositionValue(body.PositionTicks) / 10_000_000
			if hadPrevious && p17PositionValue(previous.PositionTicks)/10_000_000 > watchedSec {
				watchedSec = p17PositionValue(previous.PositionTicks) / 10_000_000
			}
			_ = h.store.RecordWatchHistory(u.ID, it.ID, it.Name, it.SeriesName, watchedSec, ud != nil && ud.Played)
		}
		idle := ActiveStream{
			SessionKey:                 sess.Token,
			UserID:                     u.ID,
			Username:                   u.Username,
			Client:                     sess.Client,
			Device:                     sess.Device,
			RepeatMode:                 "RepeatNone",
			PlaybackOrder:              "Default",
			PlaylistItemID:             body.PlaylistItemID,
			NowPlayingQueue:            previous.NowPlayingQueue,
			NowPlayingQueueFullItemIDs: previous.NowPlayingQueueFullItemIDs,
		}
		if body.NowPlayingQueue != nil {
			idle.NowPlayingQueue, _ = p17NormalizeQueue(body.NowPlayingQueue)
		}
		h.active.Update(idle)
	} else {
		canSeek := body.CanSeek
		stream := ActiveStream{
			SessionKey:                 sess.Token,
			UserID:                     u.ID,
			Username:                   u.Username,
			Client:                     sess.Client,
			Device:                     sess.Device,
			ItemID:                     itemID,
			PositionTicks:              body.PositionTicks,
			IsPaused:                   body.IsPaused,
			IsMuted:                    body.IsMuted,
			PlaySessionID:              body.PlaySessionID,
			PlayMethod:                 p17PlayMethod(body.PlayMethod),
			CanSeek:                    &canSeek,
			MediaSourceID:              mediaSourceID,
			LiveStreamID:               body.LiveStreamID,
			VolumeLevel:                body.VolumeLevel,
			RepeatMode:                 p17RepeatMode(body.RepeatMode),
			PlaybackOrder:              p17PlaybackOrder(body.PlaybackOrder),
			AudioStreamIndex:           body.AudioStreamIndex,
			SubtitleStreamIndex:        body.SubtitleStreamIndex,
			PlaylistItemID:             body.PlaylistItemID,
			NowPlayingQueue:            previous.NowPlayingQueue,
			NowPlayingQueueFullItemIDs: previous.NowPlayingQueueFullItemIDs,
		}
		if it != nil {
			stream.ItemName = it.Name
			stream.SeriesName = it.SeriesName
			stream.RuntimeTicks = it.RuntimeTicks
		}
		if body.IsPaused {
			stream.LastPausedDate = previous.LastPausedDate
			if stream.LastPausedDate == nil {
				now := time.Now().UTC().Unix()
				stream.LastPausedDate = &now
			}
		}
		if len(body.NowPlayingQueue) > 0 {
			stream.NowPlayingQueue, stream.NowPlayingQueueFullItemIDs = p17NormalizeQueue(body.NowPlayingQueue)
		}
		h.active.Update(stream)
	}

	if justCompleted {
		h.maybeScrobbleAniList(u, it)
	}
	if it != nil && ((op == playbackStopP17 && !body.Failed) || justCompleted) {
		h.pushUserDataChanged(u.ID, ud, it.ID, it.Kind)
	}
	w.WriteHeader(http.StatusNoContent)
}

// attachNowPlaying projects the same bounded ActiveStream into HTTP and
// WebSocket session snapshots. FullItems use the official default SortName
// ordering and are hydrated with the store's batched query path.
func (h *Handler) attachNowPlaying(dto *SessionInfoDto, as ActiveStream) {
	dto.NowPlayingItem = nil
	dto.NowPlayingQueue = append([]QueueItem{}, as.NowPlayingQueue...)
	dto.NowPlayingQueueFullItems = []BaseItemDto{}
	dto.PlaylistItemId = as.PlaylistItemID
	dto.LastPausedDate = nil
	if as.LastPausedDate != nil {
		paused := formatISO(*as.LastPausedDate)
		dto.LastPausedDate = &paused
	}
	canSeek := false
	if as.CanSeek != nil {
		canSeek = *as.CanSeek
	}
	playMethod := as.PlayMethod
	if playMethod == "" && (as.ItemID != "" || isZeroGUID(as.MediaSourceID)) {
		playMethod = "DirectPlay"
	}
	dto.PlayState = &PlayerStateInfo{
		PositionTicks:       as.PositionTicks,
		CanSeek:             canSeek,
		IsPaused:            as.IsPaused,
		IsMuted:             as.IsMuted,
		LiveStreamId:        as.LiveStreamID,
		PlayMethod:          playMethod,
		PlaybackOrder:       p17PlaybackOrder(as.PlaybackOrder),
		RepeatMode:          p17RepeatMode(as.RepeatMode),
		VolumeLevel:         as.VolumeLevel,
		MediaSourceId:       as.MediaSourceID,
		AudioStreamIndex:    as.AudioStreamIndex,
		SubtitleStreamIndex: as.SubtitleStreamIndex,
	}

	ids := make([]string, 0, 1+len(as.NowPlayingQueueFullItemIDs))
	if as.ItemID != "" {
		ids = append(ids, as.ItemID)
	}
	fullIDs := make(map[string]bool, len(as.NowPlayingQueueFullItemIDs))
	for _, id := range as.NowPlayingQueueFullItemIDs {
		id = store.NormalizeID(id)
		if id == "" {
			continue
		}
		fullIDs[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return
	}
	owner, err := h.store.GetUserByID(as.UserID)
	if err != nil {
		return
	}
	items, _, err := h.store.QueryItems(store.ItemFilter{
		UserID:            owner.ID,
		IncludeIDs:        ids,
		AllowedLibraryIDs: owner.EffectiveLibraryIDs(),
		MaxParentalRating: owner.MaxParentalRating,
		SortBy:            "SortName",
		SortOrder:         "Ascending",
		Limit:             len(ids),
		SkipTotalCount:    true,
		IncludeStreams:    true,
		IncludeSeriesInfo: true,
	})
	if err != nil {
		return
	}
	for _, it := range items {
		if it.ID == as.ItemID {
			item := toBaseItemDtoForUser(it, h.serverID, false, owner, nil)
			dto.NowPlayingItem = &item
		}
		if fullIDs[it.ID] {
			dto.NowPlayingQueueFullItems = append(dto.NowPlayingQueueFullItems, toBaseItemDtoForUser(it, h.serverID, false, owner, nil))
		}
	}
}
