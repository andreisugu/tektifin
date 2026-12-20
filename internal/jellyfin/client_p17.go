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

// requestWithUserIDP17 makes a path user ID authoritative over any query value
// before the shared self/admin target resolver runs.
func requestWithUserIDP17(r *http.Request, userID string) *http.Request {
	clone := r.Clone(r.Context())
	query := clone.URL.Query()
	query.Set("userId", userID)
	clone.URL.RawQuery = query.Encode()
	return clone
}
