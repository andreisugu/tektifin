package jellyfin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// AuthenticationInfo mirrors Jellyfin's AuthenticationInfo DTO for /Auth/Keys.
// AccessToken is only populated on create; listings omit it.
// Id is the stable opaque TokenID (16-char hex of SHA-256(token)), never a raw
// token and never a sequential position, so it survives reorder/new keys and
// is accepted directly by DELETE /Auth/Keys/{id}.
type AuthenticationInfo struct {
	Id               string  `json:"Id"`
	UserId           string  `json:"UserId"`
	UserName         *string `json:"UserName,omitempty"`
	AppName          *string `json:"AppName,omitempty"`
	AppVersion       *string `json:"AppVersion,omitempty"`
	DeviceId         *string `json:"DeviceId,omitempty"`
	DeviceName       *string `json:"DeviceName,omitempty"`
	DateCreated      string  `json:"DateCreated"`
	DateLastActivity string  `json:"DateLastActivity"`
	DateRevoked      *string `json:"DateRevoked,omitempty"`
	IsActive         bool    `json:"IsActive"`
	AccessToken      *string `json:"AccessToken,omitempty"`
}

// AuthenticationInfoQueryResult mirrors Jellyfin's AuthenticationInfoQueryResult.
type AuthenticationInfoQueryResult struct {
	Items            []AuthenticationInfo `json:"Items"`
	StartIndex       int                  `json:"StartIndex"`
	TotalRecordCount int                  `json:"TotalRecordCount"`
}

// SpecialViewOptionDto mirrors Jellyfin's SpecialViewOptionDto for grouping options.
type SpecialViewOptionDto struct {
	Id   *string `json:"Id,omitempty"`
	Name *string `json:"Name,omitempty"`
}

// QueryFiltersResponse mirrors Jellyfin's QueryFilters DTO for /Items/Filters2.
type QueryFiltersResponse struct {
	Genres []store.NameGuidPair `json:"Genres"`
	Tags   []string             `json:"Tags"`
}

// p16DateFormat matches the .NET round-trip date format used by Jellyfin.
const p16DateFormat = "2006-01-02T15:04:05.0000000Z"

func p16FormatUnix(ts int64) string {
	return time.Unix(ts, 0).UTC().Format(p16DateFormat)
}

func p16StrPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// handleFilters2 serves GET /Items/Filters2 with the official QueryFilters shape:
// Genres as NameGuidPair[] with deterministic IDs, Tags as string[].
// Honors userId (ACL + library scoping), parentId (library), includeItemTypes
// (kind filter), and the boolean/recursive query params where the existing data
// supports them.
//
// PROBE-NEEDED: The boolean query params (e.g. isFavorite, isPlayed, hasOverview,
// etc.) accepted by official Jellyfin /Items/Filters2 are currently ignored;
// the official semantics for each have not been verified against a live server.
func (h *Handler) handleFilters2(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	q := r.URL.Query()

	parentID := queryAny(q, "parentId", "ParentId")
	includeTypes := splitMulti(queryAny(q, "includeItemTypes", "IncludeItemTypes"))

	// Resolve the target user for ACL and library scoping.
	// Default: the current user. If userId is specified, admins may impersonate.
	targetUserID := ""
	if u != nil {
		targetUserID = u.ID
	}
	if uid := queryAny(q, "userId", "UserId"); uid != "" {
		target := store.NormalizeID(uid)
		if u != nil && target != store.NormalizeID(u.ID) && !u.IsAdmin {
			writeAuthorizationDenied(w)
			return
		}
		targetUserID = target
	}

	qf, err := h.store.GetQueryFilters(targetUserID, parentID, includeTypes)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if qf == nil {
		qf = &store.QueryFilters{Genres: []store.NameGuidPair{}, Tags: []string{}}
	}
	writeJSON(w, http.StatusOK, QueryFiltersResponse{
		Genres: qf.Genres,
		Tags:   qf.Tags,
	})
}

// handleGroupingOptions serves GET /UserViews/GroupingOptions and the legacy
// alias GET /Users/{userId}/GroupingOptions. Returns real grouping options
// derived from the user's accessible library collection types.
//
// PROBE-NEEDED: The exact set of grouping options returned by official Jellyfin
// for each collection type has not been verified against a live server.
func (h *Handler) handleGroupingOptions(w http.ResponseWriter, r *http.Request, userID string) {
	u := currentUser(r)

	// Determine target user: path param wins, then query param, then caller.
	targetID := userID
	if targetID == "" {
		targetID = queryAny(r.URL.Query(), "userId", "UserId")
	}
	if targetID == "" && u != nil {
		targetID = u.ID
	}
	if targetID == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	targetID = store.NormalizeID(targetID)

	// ACL: non-admins can only query their own grouping options.
	if u != nil && targetID != store.NormalizeID(u.ID) && !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}

	// Verify the target user exists.
	targetUser, err := h.store.GetUserByID(targetID)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}

	opts, err := h.store.GetGroupingOptions(targetUser.ID)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	out := make([]SpecialViewOptionDto, 0, len(opts))
	for _, o := range opts {
		out = append(out, SpecialViewOptionDto{Id: p16StrPtr(o.Id), Name: p16StrPtr(o.Name)})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAuthKeys serves GET /Auth/Keys (admin-only list) and POST /Auth/Keys
// (admin-only create). Listings never expose raw tokens; create returns the
// raw secret exactly once. Id is the stable TokenID accepted by revoke.
func (h *Handler) handleAuthKeys(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}

	switch r.Method {
	case http.MethodGet:
		h.p16ListAuthKeys(w, r)
	case http.MethodPost:
		h.p16CreateAuthKey(w, r)
	default:
		writeRouteNotFound(w)
	}
}

func (h *Handler) p16ListAuthKeys(w http.ResponseWriter, r *http.Request) {
	infos, err := h.store.ListAPIKeysJoined()
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	items := make([]AuthenticationInfo, 0, len(infos))
	for _, info := range infos {
		items = append(items, AuthenticationInfo{
			Id:               info.TokenID,
			UserId:           info.UserID,
			UserName:         p16StrPtr(info.UserName),
			AppName:          p16StrPtr(info.AppName),
			AppVersion:       p16StrPtr(info.AppVersion),
			DeviceId:         p16StrPtr(info.DeviceID),
			DeviceName:       p16StrPtr(info.DeviceName),
			DateCreated:      p16FormatUnix(info.DateCreated),
			DateLastActivity: p16FormatUnix(info.DateLastActivity),
			IsActive:         info.IsActive,
			// AccessToken intentionally omitted from listings.
		})
	}
	writeJSON(w, http.StatusOK, AuthenticationInfoQueryResult{
		Items:            items,
		StartIndex:       0,
		TotalRecordCount: len(items),
	})
}

func (h *Handler) p16CreateAuthKey(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)

	// The app query param is required by the official contract.
	app := queryAny(r.URL.Query(), "app", "App")
	if app == "" {
		writeWireValidationProblem(w, "app", "The app field is required.")
		return
	}

	// Optional label from JSON body (bounded by store layer).
	label := ""
	if r.Body != nil {
		var body struct {
			Label string `json:"Label"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
		if err := dec.Decode(&body); err == nil {
			label = body.Label
		}
	}

	sess, err := h.store.CreateAPIKey(u.ID, app, label)
	if err != nil {
		if errors.Is(err, store.ErrAppTooLong) {
			writeWireValidationProblem(w, "app", "The app name exceeds the maximum length of 128 characters.")
			return
		}
		if errors.Is(err, store.ErrLabelTooLong) {
			writeWireValidationProblem(w, "Label", "The label exceeds the maximum length of 128 characters.")
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}

	// Return the full AuthenticationInfo including the raw AccessToken (only on create).
	// Id is the stable TokenID that revoke accepts.
	info := AuthenticationInfo{
		Id:               store.TokenID(sess.Token),
		UserId:           sess.UserID,
		UserName:         p16StrPtr(u.Username),
		AppName:          p16StrPtr(sess.Client),
		AppVersion:       p16StrPtr(sess.Version),
		DeviceId:         p16StrPtr(sess.DeviceID),
		DeviceName:       p16StrPtr(sess.Device),
		DateCreated:      p16FormatUnix(sess.CreatedAt),
		DateLastActivity: p16FormatUnix(sess.LastSeenAt),
		IsActive:         true,
		AccessToken:      &sess.Token,
	}
	writeJSON(w, http.StatusOK, info)
}

// handleAuthKeyRevoke serves DELETE /Auth/Keys/{key} (admin-only revoke).
// The {key} path parameter accepts the stable TokenID (16-char hex) published
// in listings and returned on create, or the raw token for backward compatibility.
func (h *Handler) handleAuthKeyRevoke(w http.ResponseWriter, r *http.Request, keyID string) {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	if r.Method != http.MethodDelete {
		writeRouteNotFound(w)
		return
	}
	keyID = strings.TrimSpace(keyID)
	if keyID == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if err := h.store.DeleteAPIKeyByID(keyID); err != nil {
		if err == store.ErrNotFound {
			writeWireException(w, wireExceptionResourceNotFound)
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
