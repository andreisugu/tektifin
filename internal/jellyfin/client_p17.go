package jellyfin

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

func p17Int32ParamP17(w http.ResponseWriter, q map[string][]string, key string, defaultValue int) (int, bool) {
	raw := queryAny(q, key)
	if raw == "" {
		return defaultValue, true
	}
	value, err := strconv.ParseInt(raw, 10, 32)
	if err != nil {
		writeWireValidationProblem(w, key, fmt.Sprintf("The value '%s' is not valid.", raw))
		return 0, false
	}
	return int(value), true
}

func p17BoolParamP17(w http.ResponseWriter, q map[string][]string, key string) (*bool, bool) {
	raw := queryAny(q, key)
	if raw == "" {
		return nil, true
	}
	var value bool
	switch {
	case strings.EqualFold(raw, "true"):
		value = true
	case strings.EqualFold(raw, "false"):
		value = false
	default:
		writeWireValidationProblem(w, key, fmt.Sprintf("The value '%s' is not valid.", raw))
		return nil, false
	}
	return &value, true
}

func p17ClientDTOOptionsP17(enableUserData, enableImages *bool) dtoWireOptionsP17 {
	omitUserData := enableUserData != nil && !*enableUserData
	omitImages := enableImages != nil && !*enableImages
	// Official 10.10.7 emits ImageBlurHashes even when no hashes exist. With
	// enableImages=false it emits an empty object rather than the real hashes.
	return dtoWireOptionsP17{
		omitUserData:             omitUserData,
		omitImages:               omitImages,
		emitEmptyImageBlurHashes: true,
	}
}

func p17ClientItemDTOsP17(items []*store.Item, user *store.User, serverID string) []BaseItemDto {
	dtos := make([]BaseItemDto, 0, len(items))
	for _, item := range items {
		dtos = append(dtos, toBaseItemDtoForUser(item, serverID, false, user, nil))
	}
	return dtos
}

// upcomingDTOsP17 hydrates local episodes in one bounded batch. Remote-only
// schedule rows keep the virtual projection; local rows use the same BaseItemDto
// projection as NextUp and Resume while the schedule row retains its metadata.
func (h *Handler) upcomingDTOsP17(ups []store.UpcomingEpisode, user *store.User) ([]BaseItemDto, error) {
	ids := make([]string, 0, len(ups))
	for _, upcoming := range ups {
		if upcoming.ItemID != "" {
			ids = append(ids, upcoming.ItemID)
		}
	}
	byID := make(map[string]*store.Item, len(ids))
	if len(ids) > 0 {
		userID := ""
		if user != nil {
			userID = user.ID
		}
		items, _, err := h.store.QueryItems(store.ItemFilter{
			IncludeIDs: ids, UserID: userID, IncludeSeriesInfo: true,
			Limit: len(ids), SkipTotalCount: true,
		})
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			byID[item.ID] = item
		}
	}

	dtos := make([]BaseItemDto, 0, len(ups))
	for _, upcoming := range ups {
		item := byID[upcoming.ItemID]
		if item == nil {
			dtos = append(dtos, toUpcomingEpisodeDto(upcoming, h.serverID))
			continue
		}
		dto := toBaseItemDtoForUser(item, h.serverID, false, user, nil)
		schedule := toUpcomingEpisodeDto(upcoming, h.serverID)
		dto.Name = schedule.Name
		dto.Overview = schedule.Overview
		dto.PremiereDate = schedule.PremiereDate
		dto.ProductionYear = schedule.ProductionYear
		dtos = append(dtos, dto)
	}
	return dtos, nil
}

// requestWithUserIDP17 makes a path user ID authoritative over any query value
// before the shared self/admin target resolver runs.
func requestWithUserIDP17(r *http.Request, userID string) *http.Request {
	clone := r.Clone(r.Context())
	query := clone.URL.Query()
	query.Set("userId", userID)
	clone.URL.RawQuery = query.Encode()
	return clone
}
