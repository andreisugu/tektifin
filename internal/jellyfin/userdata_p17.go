package jellyfin

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/andreisugu/tektifin/internal/store"
)

const maxUserDataBodyP17Bytes = 16 * 1024

var errP17InvalidBody = errors.New("invalid P1-7 request body")

// userDataBodyP17 is the writable UserItemDataDto subset accepted by the
// official UserData endpoint. ItemId and Key are decoded for type validation
// only; the path item identity remains authoritative.
type userDataBodyP17 struct {
	PlaybackPositionTicks *int64   `json:"PlaybackPositionTicks"`
	Played                *bool    `json:"Played"`
	IsFavorite            *bool    `json:"IsFavorite"`
	PlayCount             *int     `json:"PlayCount"`
	LastPlayedDate        *string  `json:"LastPlayedDate"`
	Likes                 *bool    `json:"Likes"`
	Rating                *float64 `json:"Rating"`
	ItemID                string   `json:"ItemId"`
	Key                   string   `json:"Key"`
}

// readP17BoundedBody reads at most maxBytes+1 so oversized input is rejected
// instead of being silently truncated into a different valid JSON value.
func readP17BoundedBody(r *http.Request, maxBytes int64) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, errP17InvalidBody
	}
	return raw, nil
}

// decodeP17StrictBody rejects empty input, literal null, malformed JSON, wrong
// field types, and trailing values. JSON null for an individual nullable field
// still decodes as nil and retains the endpoint's no-op semantics.
func decodeP17StrictBody(r *http.Request, maxBytes int64, dst any) error {
	raw, err := readP17BoundedBody(r, maxBytes)
	if err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errP17InvalidBody
	}
	return json.Unmarshal(trimmed, dst)
}

// resolveUserDataTargetP17 applies the official self/admin target rule to both
// path and query userId forms. Unknown targets use the controller's 404
// ProblemDetails rather than the exception middleware's text response.
func (h *Handler) resolveUserDataTargetP17(w http.ResponseWriter, r *http.Request, pathUserID string) (*store.User, bool) {
	caller := currentUser(r)
	rawTarget := pathUserID
	if rawTarget == "" {
		rawTarget = queryAny(r.URL.Query(), "userId", "UserId")
	}
	targetID := store.NormalizeID(rawTarget)
	if targetID == "" || targetID == caller.ID {
		return caller, true
	}
	if !caller.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return nil, false
	}
	target, err := h.store.GetUserByID(targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeWireNotFoundProblem(w)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return nil, false
	}
	return target, true
}
