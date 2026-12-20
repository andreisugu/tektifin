package jellyfin

import (
	"bytes"
	"context"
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
	"strconv"
	"strings"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// --- Collections (BoxSet) ---

func (h *Handler) handleCreateCollection(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if !canManageCollections(u) {
		writeAuthorizationDenied(w)
		return
	}
	q := r.URL.Query()
	name := queryAny(q, "name", "Name")
	idsRaw := splitCSV(queryAny(q, "ids", "Ids"))
	overview := ""
	isLocked := false
	if raw := queryAny(q, "isLocked", "IsLocked"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			writeWireValidationProblem(w, "isLocked", fmt.Sprintf("The value '%s' is not valid.", raw))
			return
		}
		isLocked = v
	}
	if raw := queryAny(q, "parentId", "ParentId"); raw != "" {
		if _, ok := parseGUIDParam(raw); !ok {
			writeWireValidationProblem(w, "parentId", fmt.Sprintf("The value '%s' is not valid.", raw))
			return
		}
		// Jellyfin 10.10.7 accepts ParentId but CollectionManager always creates
		// BoxSets under the Collections library folder, so the value is validated
		// and intentionally not used as a parent override.
	}
	// Keep a lenient JSON fallback for older Tektifin clients; the official
	// contract is query-only.
	if strings.TrimSpace(name) == "" {
		rawBody, _ := io.ReadAll(io.LimitReader(r.Body, 33*1024))
		if len(bytes.TrimSpace(rawBody)) > 0 {
			var body struct {
				Name     string   `json:"Name"`
				Overview string   `json:"Overview"`
				Ids      []string `json:"Ids"`
			}
			if err := json.Unmarshal(rawBody, &body); err != nil {
				writeWireRequestValidationProblem(w)
				return
			}
			if body.Name != "" {
				name = body.Name
			}
			if len(body.Ids) > 0 {
				idsRaw = body.Ids
			}
			overview = body.Overview
		}
	}
	if strings.TrimSpace(name) == "" {
		writeWireException(w, wireExceptionInternal)
		return
	}
	ids := make([]string, 0, len(idsRaw))
	for _, raw := range idsRaw {
		id, ok := parseGUIDParam(raw)
		if !ok {
			// FormatException in Jellyfin's new Guid(x) maps to a 500 production body.
			writeWireException(w, wireExceptionInternal)
			return
		}
		ids = append(ids, id)
	}
	for _, id := range ids {
		if _, err := h.store.GetItem(id, "", false); err != nil {
			writeWireException(w, wireExceptionArgument)
			return
		}
	}
	col, err := h.store.CreateCollectionWithOptions(name, overview, ids, isLocked)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, CollectionCreationResult{Id: col.ID})
}

func (h *Handler) handleListCollections(w http.ResponseWriter, r *http.Request) {
	cols, _ := h.store.ListCollections()
	dtos := make([]BaseItemDto, 0, len(cols))
	for _, c := range cols {
		dtos = append(dtos, toCollectionDto(c, h.serverID))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: len(dtos), StartIndex: 0})
}

func (h *Handler) handleCollectionItems(w http.ResponseWriter, r *http.Request, colID string) {
	u := currentUser(r)
	switch r.Method {
	case http.MethodGet:
		items, _ := h.store.GetCollectionItems(colID, u.ID)
		dtos := make([]BaseItemDto, 0, len(items))
		for _, it := range items {
			if !h.canAccessItem(u, it) {
				continue
			}
			dtos = append(dtos, toBaseItemDtoForUser(it, h.serverID, false, u, nil))
		}
		writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: len(dtos), StartIndex: 0})
	case http.MethodPost, http.MethodDelete:
		if !canManageCollections(u) {
			writeAuthorizationDenied(w)
			return
		}
		if _, err := h.store.GetCollection(colID); err != nil {
			writeWireException(w, wireExceptionArgument)
			return
		}
		// Jellyfin's comma-delimited GUID binder drops unparseable entries.
		idsRaw := splitCSV(queryAny(r.URL.Query(), "ids", "Ids"))
		ids := make([]string, 0, len(idsRaw))
		for _, raw := range idsRaw {
			if id, ok := parseGUIDParam(raw); ok {
				ids = append(ids, id)
			}
		}
		if r.Method == http.MethodPost {
			for _, id := range ids {
				if _, err := h.store.GetItem(id, "", false); err != nil {
					writeWireException(w, wireExceptionArgument)
					return
				}
			}
			_ = h.store.AddCollectionItems(colID, ids)
		} else {
			for _, id := range ids {
				if isZeroGUID(id) {
					writeWireException(w, wireExceptionArgument)
					return
				}
			}
			_ = h.store.RemoveCollectionItems(colID, ids)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		writeWireException(w, wireExceptionMethodNotAllowed)
	}
}

// --- HideFromResume (Dismiss from Continue Watching without marking played) ---

func (h *Handler) handleHideFromResume(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	hide := !strings.EqualFold(queryAny(r.URL.Query(), "hide", "Hide"), "false")
	if err := h.store.SetHideFromResume(u.ID, itemID, hide); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if it, err := h.store.GetItem(itemID, u.ID, false); err == nil {
		h.pushUserDataChanged(u.ID, it.UserData, it.ID, it.Kind)
		writeJSON(w, http.StatusOK, toUserDataDto(it))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Self-Service User Password Change ---

func (h *Handler) handleChangePassword(w http.ResponseWriter, r *http.Request, targetUID string, explicitTarget bool) {
	caller := currentUser(r)
	target, err := h.store.GetUserByID(targetUID)
	if err != nil {
		writeRouteNotFound(w)
		return
	}
	if !canUpdateUser(caller, target, true) {
		writeJSON(w, http.StatusForbidden, "User is not allowed to update the password.")
		return
	}
	var body struct {
		CurrentPw     string `json:"CurrentPw"`
		NewPw         string `json:"NewPw"`
		ResetPassword bool   `json:"ResetPassword"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if body.ResetPassword {
		if target.IsAdmin {
			writeWireException(w, wireExceptionArgument)
			return
		}
		if err := h.store.UpdateUserPassword(target.ID, ""); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !caller.IsAdmin || (explicitTarget && target.ID == caller.ID) {
		ok, err := h.store.VerifyUserPassword(target.ID, body.CurrentPw)
		if err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		if !ok {
			writeJSON(w, http.StatusForbidden, "Invalid user or password entered.")
			return
		}
	}
	if target.IsAdmin && strings.TrimSpace(body.NewPw) == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if err := h.store.UpdateUserPassword(target.ID, body.NewPw); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	currentToken := ""
	if sess := currentSession(r); sess != nil {
		currentToken = sess.Token
	}
	if err := h.store.RevokeUserSessions(target.ID, currentToken); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Admin User Management (POST /Users/New, DELETE /Users/{uid}, POST /Users/{uid}/Policy) ---

// handleCreateUser provisions an account from Jellyfin's native "add user" wizard.
func (h *Handler) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	var body struct {
		Name     string  `json:"Name"`
		Password *string `json:"Password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeWireValidationProblem(w, "Name", "The Name field is required.")
		return
	}
	if !store.ValidUsername(name) {
		writeWireException(w, wireExceptionArgument)
		return
	}
	password := ""
	if body.Password != nil {
		password = *body.Password
	}
	created, err := h.store.CreateUser(name, password, false, h.cfg.GetDefaultStreamMode())
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	writeJSON(w, http.StatusOK, h.userDto(created))
}

func (h *Handler) handleDeleteUser(w http.ResponseWriter, r *http.Request, targetUID string) {
	u := currentUser(r)
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	// Deleting the calling account would end the admin's own session mid-request,
	// so Jellyfin refuses it too.
	if store.NormalizeID(targetUID) == u.ID {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if err := h.store.DeleteUser(targetUID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeWireException(w, wireExceptionResourceNotFound)
			return
		}
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleUpdateUserPolicy applies Jellyfin's UserPolicy payload: the admin flag,
// folder access and parental rating. Playback policy fields are inert because
// Tektifin never transcodes.
func (h *Handler) handleUpdateUserPolicy(w http.ResponseWriter, r *http.Request, targetUID string) {
	caller := currentUser(r)
	if !caller.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	target, err := h.store.GetUserByID(targetUID)
	if err != nil {
		writeRouteNotFound(w)
		return
	}
	var patch userPolicyPatch
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&patch); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if field, message, ok := patch.validate(); !ok {
		writeWireValidationProblem(w, field, message)
		return
	}
	values := applyUserPolicyPatch(target, &patch)
	if target.IsAdmin && !values.IsAdministrator {
		users, err := h.store.ListUsers()
		if err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
		admins := 0
		for i := range users {
			if users[i].IsAdmin {
				admins++
			}
		}
		if admins <= 1 {
			writeJSON(w, http.StatusForbidden, "There must be at least one user in the system with administrative access.")
			return
		}
	}
	if values.IsDisabled {
		if target.IsAdmin {
			writeJSON(w, http.StatusForbidden, "Administrators cannot be disabled.")
			return
		}
		if !target.IsDisabled {
			users, err := h.store.ListUsers()
			if err != nil {
				writeWireException(w, wireExceptionInternal)
				return
			}
			enabled := 0
			for i := range users {
				if !users[i].IsDisabled {
					enabled++
				}
			}
			if enabled <= 1 {
				writeJSON(w, http.StatusForbidden, "There must be at least one enabled user in the system.")
				return
			}
		}
	}
	if err := h.store.UpdateUserPolicyValues(target.ID, values); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	if values.IsDisabled && !target.IsDisabled {
		currentToken := ""
		if sess := currentSession(r); sess != nil {
			currentToken = sess.Token
		}
		if err := h.store.RevokeUserSessions(target.ID, currentToken); err != nil {
			writeWireException(w, wireExceptionInternal)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Custom User Avatars (GET / POST / DELETE /Users/{uid}/Images/Primary) ---

func (h *Handler) handleGetUserImage(w http.ResponseWriter, r *http.Request, uid string) {
	if h.fetcher == nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	p := h.fetcher.ImageFilePath("user_"+store.NormalizeID(uid), "Primary")
	if p == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	ct := "image/jpeg"
	if strings.HasSuffix(p, ".png") {
		ct = "image/png"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, path.Base(p), fi.ModTime(), f)
}

func (h *Handler) handleUploadUserImage(w http.ResponseWriter, r *http.Request, targetUID string) {
	caller := currentUser(r)
	targetUID = store.NormalizeID(targetUID)
	if targetUID != caller.ID && !caller.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	if h.fetcher == nil {
		writeWireStatus(w, http.StatusServiceUnavailable)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil || len(raw) < 32 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	// Jellyfin clients send either raw bytes or a base64 payload.
	// User avatars live outside the items table, so the dimensions are discarded.
	tag, _, _, _, err := h.fetcher.CacheImageBytes("user_"+targetUID, "Primary", decodeImageUpload(raw))
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	_ = h.store.SetUserAvatarTag(targetUID, tag)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleDeleteUserImage(w http.ResponseWriter, r *http.Request, targetUID string) {
	caller := currentUser(r)
	targetUID = store.NormalizeID(targetUID)
	if targetUID != caller.ID && !caller.IsAdmin {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	if h.fetcher != nil {
		h.fetcher.DeleteImage("user_"+targetUID, "Primary")
	}
	_ = h.store.SetUserAvatarTag(targetUID, "")
	w.WriteHeader(http.StatusNoContent)
}

// --- Logged-In Devices Manager (/Devices) ---

func (h *Handler) handleListDevices(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	devs, _ := h.store.ListDevices(u.ID, u.IsAdmin)
	items := make([]map[string]any, 0, len(devs))
	for _, d := range devs {
		did := d.DeviceID
		if did == "" {
			did = d.Token[:minInt(16, len(d.Token))]
		}
		name := d.Device
		if name == "" {
			name = "Unknown Device"
		}
		app := d.Client
		if app == "" {
			app = "Jellyfin Client"
		}
		items = append(items, map[string]any{
			"Id":               did,
			"Name":             name,
			"AppName":          app,
			"AppVersion":       d.Version,
			"LastUserName":     d.Username,
			"LastUserId":       d.UserID,
			"DateLastActivity": formatISO(d.LastSeenAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"Items": items, "TotalRecordCount": len(items), "StartIndex": 0})
}

func (h *Handler) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	id := queryAny(r.URL.Query(), "id", "Id")
	if err := h.store.DeleteDevice(id, u.ID, u.IsAdmin); err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- In-App Metadata Edit, Single-Item Refresh & Remote "Identify" ---

func (h *Handler) handleUpdateItemMetadata(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	var body struct {
		Name            string            `json:"Name"`
		OriginalTitle   string            `json:"OriginalTitle"`
		SortName        string            `json:"SortName"`
		Overview        string            `json:"Overview"`
		Taglines        []string          `json:"Taglines"`
		ProductionYear  *int              `json:"ProductionYear"`
		CommunityRating *float64          `json:"CommunityRating"`
		OfficialRating  string            `json:"OfficialRating"`
		Genres          []string          `json:"Genres"`
		Tags            []string          `json:"Tags"`
		ProviderIds     map[string]string `json:"ProviderIds"`
	}
	raw, err := readP17BoundedBody(r, 64*1024)
	if err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		writeWireRequestValidationProblem(w)
		return
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if len(fields) == 0 {
		// Official 10.10.7 returns 400 for {} and then corrupts subsequent GETs.
		// Return the same error without reproducing that destructive divergence.
		writeWireException(w, wireExceptionArgument)
		return
	}
	if err := json.Unmarshal(trimmed, &body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if strings.TrimSpace(body.Name) != "" {
		it.Name = strings.TrimSpace(body.Name)
		it.SortName = store.SortName(it.Name)
	}
	if body.SortName != "" {
		it.SortName = body.SortName
	}
	if body.OriginalTitle != "" {
		it.OriginalTitle = body.OriginalTitle
	}
	if body.Overview != "" {
		it.Overview = body.Overview
	}
	if len(body.Taglines) > 0 {
		it.Tagline = body.Taglines[0]
	}
	if body.ProductionYear != nil {
		it.Year = *body.ProductionYear
	}
	if body.CommunityRating != nil {
		it.Rating = *body.CommunityRating
	}
	if body.OfficialRating != "" {
		it.OfficialRating = body.OfficialRating
	}
	if body.Genres != nil {
		it.Genres = body.Genres
	}
	if body.Tags != nil {
		it.Tags = body.Tags
	}
	if body.ProviderIds != nil {
		it.ProviderIDs = body.ProviderIds
	}
	if err := h.store.UpsertItem(it); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	// Editing a Series' rating must reach the Seasons and Episodes already cached,
	// or the parental cap keeps gating them on the old level.
	if it.Kind == "Series" && body.OfficialRating != "" {
		_ = h.store.PropagateSeriesParentalRating(it.ID, it.OfficialRating)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleRefreshItem(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	if !u.IsAdmin || h.scanner == nil {
		writeAuthorizationDenied(w)
		return
	}
	h.runBackground(2*time.Minute, func(ctx context.Context) {
		_ = h.scanner.RefreshSingleItem(ctx, itemID, true, true)
		// New artwork or metadata changes the tile sets, so drop the memo.
		h.trickplayCacheInvalidate(itemID)
		// The refreshed metadata and artwork are only visible to clients that
		// refetch, so announce the item once the scan finishes.
		h.ws.BroadcastLibraryChanged([]string{}, []string{itemID}, []string{})
	})
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleRemoteSearch(w http.ResponseWriter, r *http.Request, kind string) {
	if h.fetcher == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	var body struct {
		SearchInfo struct {
			Name string `json:"Name"`
			Year int    `json:"Year"`
		} `json:"SearchInfo"`
		ItemId string `json:"ItemId"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	q := strings.TrimSpace(body.SearchInfo.Name)
	isAnime := false
	if body.ItemId != "" {
		if it, err := h.store.GetItem(body.ItemId, "", false); err == nil {
			if q == "" {
				q = it.Name
			}
			if lib, err := h.store.GetLibrary(it.LibraryID); err == nil {
				isAnime = lib.IsAnime
			}
		}
	}
	if kind == "movie" {
		res, _ := h.fetcher.SearchRemoteMovies(r.Context(), q, body.SearchInfo.Year)
		writeJSON(w, http.StatusOK, res)
		return
	}
	res, _ := h.fetcher.SearchRemoteSeries(r.Context(), q, isAnime)
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) handleRemoteSearchApply(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	var body struct {
		Name           string            `json:"Name"`
		ProductionYear int               `json:"ProductionYear"`
		Overview       string            `json:"Overview"`
		ImageUrl       string            `json:"ImageUrl"`
		ProviderIds    map[string]string `json:"ProviderIds"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}
	if body.Name != "" {
		it.Name = body.Name
		it.SortName = store.SortName(body.Name)
	}
	if body.ProductionYear > 0 {
		it.Year = body.ProductionYear
	}
	if body.Overview != "" {
		it.Overview = body.Overview
	}
	for k, v := range body.ProviderIds {
		if v != "" {
			it.ProviderIDs[k] = v
		}
	}
	if body.ImageUrl != "" && h.fetcher != nil {
		if tag, bh, width, height, err := h.fetcher.CacheImage(r.Context(), it.ID, "Primary", body.ImageUrl); err == nil && tag != "" {
			it.PrimaryImageTag = tag
			it.PrimaryImageWidth = width
			it.PrimaryImageHeight = height
			if bh != "" {
				it.PrimaryBlurHash = bh
			}
		}
	}
	it.MetadataFetched = true
	_ = h.store.UpsertItem(it)

	// Trigger full background metadata enrichment under the newly identified name!
	if h.scanner != nil {
		itemID := it.ID
		h.runBackground(30*time.Second, func(ctx context.Context) {
			_ = h.scanner.RefreshSingleItem(ctx, itemID, true, false)
			h.trickplayCacheInvalidate(itemID)
		})
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Ancestors, Upcoming Calendar, Media/Updated Webhook & Clean Offline Download ---

func (h *Handler) handleAncestors(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	chain, lib, err := h.store.GetAncestors(itemID)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	// The chain walks up from the item, so it inherits the item's own restriction;
	// the library row would otherwise name a library the caller cannot see.
	if len(chain) > 0 && !h.canAccessItem(u, chain[0]) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	if lib != nil && !u.CanAccessLibrary(lib.ID) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	out := make([]BaseItemDto, 0, len(chain)+1)
	for _, it := range chain {
		out = append(out, toBaseItemDtoForUser(it, h.serverID, false, u, nil))
	}
	if lib != nil {
		out = append(out, toLibraryDto(*lib, h.serverID))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleUpcoming(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	startIndex, ok := p17Int32ParamP17(w, q, "startIndex", 0)
	if !ok {
		return
	}
	limit, ok := p17Int32ParamP17(w, q, "limit", 30)
	if !ok {
		return
	}
	if limit > store.MaxClientPageP17 {
		limit = store.MaxClientPageP17
	}
	if _, ok := p17BoolParamP17(w, q, "enableTotalRecordCount"); !ok {
		return
	}
	enableUserData, ok := p17BoolParamP17(w, q, "enableUserData")
	if !ok {
		return
	}
	enableImages, ok := p17BoolParamP17(w, q, "enableImages")
	if !ok {
		return
	}
	// PROBE-NEEDED: Upcoming's unknown-user wire shape is not captured; the
	// shared resolver currently uses the proven UserData ProblemDetails shape.
	u, ok := h.resolveUserDataTargetP17(w, r, "")
	if !ok {
		return
	}
	ups, err := h.store.ListUpcomingEpisodesPagedP17(u.EffectiveLibraryIDs(), u.MaxParentalRating, startIndex, limit)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos, err := h.upcomingDTOsP17(ups, u)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	writeJSON(w, http.StatusOK, newQueryResultWireP17(dtos, len(dtos), startIndex, p17ClientDTOOptionsP17(enableUserData, enableImages)))
}

func (h *Handler) handleMediaUpdated(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	// Sonarr and Radarr send the changed files as {"Updates":[{"Path":...}]}. The
	// body is advisory: a legacy caller sends nothing, a container-mapped path may
	// not exist here, and neither is worth failing a webhook that will fire again.
	var body struct {
		Updates []struct {
			Path       string `json:"Path"`
			UpdateType string `json:"UpdateType"`
		} `json:"Updates"`
	}
	if r.Body != nil {
		if raw, err := io.ReadAll(io.LimitReader(r.Body, 256*1024)); err == nil {
			_ = json.Unmarshal(raw, &body)
		}
	}
	paths := make([]string, 0, len(body.Updates))
	for _, up := range body.Updates {
		if p := strings.TrimSpace(up.Path); p != "" {
			paths = append(paths, p)
		}
	}

	if h.scanner != nil && len(paths) > 0 {
		// Each path is resolved on its own: one mapped movie must not be discarded
		// because the same batch also names a path this server does not own.
		valid := make([]string, 0, len(paths))
		for _, p := range paths {
			if targets, err := h.scanner.ResolvePaths([]string{p}); err == nil && len(targets) > 0 {
				valid = append(valid, p)
			}
		}
		if len(valid) > 0 {
			if started, err := h.scanner.TriggerPathsAsync(valid, false, false); err == nil && started {
				// The scan's change hook broadcasts LibraryChanged with the concrete
				// added/updated/removed IDs once it finishes, so nothing is announced
				// here; a second bare event would only double the client work.
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
	}
	// No usable path (a legacy or container-mapped webhook): fall back to the full
	// scan plus the bare LibraryChanged those callers have always received.
	if h.scanner != nil {
		h.scanner.TriggerAsync(false)
	}
	// Tell connected clients to refetch: the scan runs async, so there are no item
	// IDs to report yet, but a bare LibraryChanged is what makes Jellyfin apps
	// refresh their grids without a manual reload.
	h.ws.BroadcastLibraryChanged([]string{}, []string{}, []string{})
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleDownload(w http.ResponseWriter, r *http.Request, itemID string) {
	u := currentUser(r)
	it, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil || it.RelPath == "" {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(u, it) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	filename := path.Base(it.RelPath)
	// Native clients (Fladder/Findroid) support 302 direct download from the WebDAV edge OR Range proxy with Content-Disposition
	if h.resolveStreamMode(r, u) == "redirect" && h.dav.CanSignStream() && r.URL.Query().Get("attachment") != "1" {
		baseURL := h.cfg.StreamBaseURL
		if h.shouldUseLANRedirect(r, u) {
			if lan := h.cfg.GetLANStreamBaseURL(); lan != "" {
				baseURL = lan
			}
		}
		if signedURL, err := h.dav.SignStreamURLWithBase(baseURL, it.RelPath, time.Now().UTC()); err == nil {
			w.Header().Set("Location", signedURL)
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusFound)
			return
		}
	}
	safeName := strings.ReplaceAll(filename, `"`, "'")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safeName))
	_ = h.dav.ProxyStream(w, r, it.RelPath, mimeForContainer(it.Container))
}

// --- Item UserData (pre-10.9 and current Jellyfin shapes) ---

// isUserDataRoute matches the three route shapes Jellyfin clients use to read
// one item's playback state for one user.
func isUserDataRoute(lowSegs []string) bool {
	switch {
	case len(lowSegs) == 2 && lowSegs[0] == "useritems" && lowSegs[1] == "itemuserdata":
		return true
	case len(lowSegs) == 3 && lowSegs[0] == "useritems" && lowSegs[2] == "userdata":
		return true
	case len(lowSegs) == 5 && lowSegs[0] == "users" && lowSegs[2] == "items" && lowSegs[4] == "userdata":
		return true
	}
	return false
}

// handleItemUserData serves /UserItems/ItemUserData?itemId=, /UserItems/{id}/UserData
// and /Users/{uid}/Items/{id}/UserData.
func (h *Handler) handleItemUserData(w http.ResponseWriter, r *http.Request, segs, lowSegs []string) {
	pathUserID := ""
	itemID := ""
	switch {
	case len(lowSegs) == 5:
		pathUserID = segs[1]
		itemID = segs[3]
	case len(lowSegs) == 3:
		itemID = segs[1]
	default:
		itemID = queryAny(r.URL.Query(), "itemId", "ItemId")
	}
	target, ok := h.resolveUserDataTargetP17(w, r, pathUserID)
	if !ok {
		return
	}
	if itemID == "" {
		writeWireException(w, wireExceptionResourceNotFound)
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
	writeJSON(w, http.StatusOK, toUserDataDto(it))
}

// handleUpdateUserData serves POST /UserItems/{itemId}/UserData and
// POST /Users/{userId}/Items/{itemId}/UserData for clients that push playback
// state (Trakt scrobblers, Infuse, Kodi) instead of using /Sessions/Playing.
func (h *Handler) handleUpdateUserData(w http.ResponseWriter, r *http.Request, userID, itemID string) {
	target, ok := h.resolveUserDataTargetP17(w, r, userID)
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

	var body userDataBodyP17
	if err := decodeP17StrictBody(r, maxUserDataBodyP17Bytes, &body); err != nil {
		writeWireRequestValidationProblem(w)
		return
	}

	var lastPlayed *int64
	if body.LastPlayedDate != nil && strings.TrimSpace(*body.LastPlayedDate) != "" {
		if ts, ok := parseUserDataDate(strings.TrimSpace(*body.LastPlayedDate)); ok {
			lastPlayed = &ts
		}
	}

	ud, err := h.store.UpdateUserDataP17(target.ID, it.ID, store.UserDataUpdateP17{
		PlaybackPositionTicks: body.PlaybackPositionTicks,
		Played:                body.Played,
		IsFavorite:            body.IsFavorite,
		PlayCount:             body.PlayCount,
		LastPlayedAt:          lastPlayed,
		Likes:                 body.Likes,
		Rating:                body.Rating,
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrInvalidRatingP17):
			writeWireException(w, wireExceptionArgument)
		case errors.Is(err, store.ErrNotFound):
			writeWireException(w, wireExceptionResourceNotFound)
		default:
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	h.pushUserDataChanged(target.ID, ud, it.ID, it.Kind)
	writeJSON(w, http.StatusOK, toUserDataDto(&store.Item{ID: it.ID, Kind: it.Kind, UserData: ud}))
}

// parseUserDataDate accepts the RFC3339 shapes clients send for LastPlayedDate
// and converts them to Unix seconds.
func parseUserDataDate(v string) (int64, bool) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04:05.9999999Z07:00"} {
		if ts, err := time.Parse(layout, v); err == nil {
			return ts.Unix(), true
		}
	}
	return 0, false
}

// --- Item Images Inventory + Admin Upload/Delete ---

// ImageInfoDto matches Jellyfin 10.10 ImageInfo. ImageIndex is emitted only on
// indexed image types (Backdrop gets 0; Primary/Logo/Thumb are single-image slots
// and omit the key), and Height/Width only when the stored dimensions are known
// (digest-pinned P9 capture: Primary carries no ImageIndex key, Backdrop carries
// ImageIndex 0; both carry Height/Width).
type ImageInfoDto struct {
	ImageType  string `json:"ImageType"`
	ImageIndex *int   `json:"ImageIndex,omitempty"`
	ImageTag   string `json:"ImageTag"`
	Path       string `json:"Path"`
	BlurHash   string `json:"BlurHash,omitempty"`
	Height     *int   `json:"Height,omitempty"`
	Width      *int   `json:"Width,omitempty"`
	Size       int64  `json:"Size"`
}

func (h *Handler) handleItemImages(w http.ResponseWriter, r *http.Request, itemID string) {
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
	out := make([]ImageInfoDto, 0, 3)
	appendImage := func(kind, tag, blurHash string, width, height int) {
		if tag == "" {
			return
		}
		info := ImageInfoDto{ImageType: kind, ImageTag: tag, BlurHash: blurHash}
		if kind == "Backdrop" {
			// The legacy items-table Backdrop slot is index 0; single-image
			// slots (Primary/Logo/Thumb) omit ImageIndex entirely.
			idx := 0
			info.ImageIndex = &idx
		}
		if width > 0 {
			info.Width = &width
		}
		if height > 0 {
			info.Height = &height
		}
		if h.fetcher != nil {
			if p := h.fetcher.ImageFilePath(it.ID, kind); p != "" {
				info.Path = p
				if fi, statErr := os.Stat(p); statErr == nil {
					info.Size = fi.Size()
				}
			}
		}
		out = append(out, info)
	}
	appendImage("Primary", it.PrimaryImageTag, it.PrimaryBlurHash, it.PrimaryImageWidth, it.PrimaryImageHeight)
	appendImage("Backdrop", it.BackdropImageTag, it.BackdropBlurHash, it.BackdropImageWidth, it.BackdropImageHeight)
	appendImage("Logo", it.LogoImageTag, "", 0, 0)
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) handleUploadItemImage(w http.ResponseWriter, r *http.Request, itemID, imgType string) {
	u := currentUser(r)
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	if h.fetcher == nil {
		writeWireStatus(w, http.StatusServiceUnavailable)
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil || len(raw) < 32 {
		writeWireException(w, wireExceptionArgument)
		return
	}
	kind := canonicalImageKind(imgType)
	tag, blurHash, width, height, err := h.fetcher.CacheImageBytes(it.ID, kind, decodeImageUpload(raw))
	if err != nil {
		writeWireException(w, wireExceptionArgument)
		return
	}
	applyItemImageTag(it, kind, tag, blurHash, width, height)
	if err := h.store.UpsertItem(it); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleDeleteItemImage(w http.ResponseWriter, r *http.Request, itemID, imgType string) {
	u := currentUser(r)
	if !u.IsAdmin {
		writeAuthorizationDenied(w)
		return
	}
	it, err := h.store.GetItem(itemID, "", false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	kind := canonicalImageKind(imgType)
	if h.fetcher != nil {
		h.fetcher.DeleteImage(it.ID, kind)
	}
	applyItemImageTag(it, kind, "", "", 0, 0)
	if err := h.store.UpsertItem(it); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// applyItemImageTag mirrors one image slot on the item so DTOs and the public
// image route agree on what exists. width/height are the dimensions captured at
// cache time; callers that never decoded the image (deletes, indexed uploads)
// pass 0 so no stale dimensions survive onto a different image.
func applyItemImageTag(it *store.Item, kind, tag, blurHash string, width, height int) {
	switch kind {
	case "Backdrop":
		it.BackdropImageTag = tag
		it.BackdropBlurHash = blurHash
		it.BackdropImageWidth = width
		it.BackdropImageHeight = height
	case "Logo":
		it.LogoImageTag = tag
	case "Thumb":
		it.ThumbImageTag = tag
	default:
		it.PrimaryImageTag = tag
		it.PrimaryBlurHash = blurHash
		it.PrimaryImageWidth = width
		it.PrimaryImageHeight = height
	}
}

// decodeImageUpload accepts raw JPEG/PNG bytes or the base64 payload Jellyfin
// clients send for image uploads.
func decodeImageUpload(raw []byte) []byte {
	isRaw := (len(raw) >= 3 && raw[0] == 0xFF && raw[1] == 0xD8 && raw[2] == 0xFF) ||
		(len(raw) >= 4 && raw[0] == 0x89 && raw[1] == 'P' && raw[2] == 'N' && raw[3] == 'G')
	if isRaw {
		return raw
	}
	trimmed := bytes.TrimSpace(raw)
	if idx := bytes.Index(trimmed, []byte("base64,")); idx != -1 {
		trimmed = trimmed[idx+7:]
	}
	if decoded, err := base64.StdEncoding.DecodeString(string(trimmed)); err == nil && len(decoded) >= 32 {
		return decoded
	}
	return raw
}

// --- External Id Infos ---

// ExternalIdInfo matches Jellyfin 10.10 ExternalIdInfo.
type ExternalIdInfo struct {
	Name            string `json:"Name"`
	Key             string `json:"Key"`
	Type            string `json:"Type"`
	UrlFormatString string `json:"UrlFormatString,omitempty"`
}

var externalIDProviderNames = map[string]string{
	"Imdb":        "IMDb",
	"Tmdb":        "TheMovieDb",
	"Tvdb":        "TheTVDB",
	"AniList":     "AniList",
	"MyAnimeList": "MyAnimeList",
}

func (h *Handler) handleExternalIDInfos(w http.ResponseWriter, r *http.Request, itemID string) {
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
	tmdbHost := "https://www.themoviedb.org/movie/{0}"
	if it.Kind == "Series" || it.Kind == "Season" || it.Kind == "Episode" {
		tmdbHost = "https://www.themoviedb.org/tv/{0}"
	}
	urlFormats := map[string]string{
		"Imdb":        "https://www.imdb.com/title/{0}",
		"Tmdb":        tmdbHost,
		"Tvdb":        "https://thetvdb.com/dereferrer/series/{0}",
		"AniList":     "https://anilist.co/anime/{0}",
		"MyAnimeList": "https://myanimelist.net/anime/{0}",
	}
	out := make([]ExternalIdInfo, 0, len(urlFormats))
	for _, key := range []string{"Imdb", "Tmdb", "Tvdb", "AniList", "MyAnimeList"} {
		if it.ProviderIDs[key] == "" {
			continue
		}
		out = append(out, ExternalIdInfo{
			Name:            externalIDProviderNames[key],
			Key:             key,
			Type:            it.Kind,
			UrlFormatString: urlFormats[key],
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// --- Genres, Studios, Persons by id or name ---

func (h *Handler) handleGetGenre(w http.ResponseWriter, r *http.Request, segment string) {
	name := pathUnescape(segment)
	if isHexUUID(name) {
		if resolved := h.store.FindGenreByID(name); resolved != "" {
			name = resolved
		}
	}
	id := store.DeterministicID("genre:" + strings.ToLower(name))
	writeJSON(w, http.StatusOK, BaseItemDto{
		Name:              name,
		ServerId:          h.serverID,
		Id:                id,
		SortName:          strings.ToLower(name),
		Type:              "Genre",
		LocationType:      "Virtual",
		Genres:            []string{},
		ProviderIds:       map[string]string{},
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		UserData:          UserItemDataDto{Key: id, ItemId: id},
	})
}

func (h *Handler) handleGetStudio(w http.ResponseWriter, r *http.Request, segment string) {
	name := pathUnescape(segment)
	if isHexUUID(name) {
		if resolved := h.store.FindStudioByID(name); resolved != "" {
			name = resolved
		}
	}
	id := store.DeterministicID("studio:" + strings.ToLower(name))
	writeJSON(w, http.StatusOK, BaseItemDto{
		Name:              name,
		ServerId:          h.serverID,
		Id:                id,
		SortName:          strings.ToLower(name),
		Type:              "Studio",
		LocationType:      "Virtual",
		Genres:            []string{},
		ProviderIds:       map[string]string{},
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		UserData:          UserItemDataDto{Key: id, ItemId: id},
	})
}

// pathUnescape decodes a single path segment, falling back to the raw text.
func pathUnescape(segment string) string {
	if unescaped, err := url.PathUnescape(segment); err == nil {
		return unescaped
	}
	return segment
}

// isHexUUID reports whether s is a 32-hex or 8-4-4-4-12 dashed Jellyfin item id.
func isHexUUID(s string) bool {
	if len(s) == 32 {
		for i := 0; i < len(s); i++ {
			if !isHexDigit(s[i]) {
				return false
			}
		}
		return true
	}
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if s[i] != '-' {
				return false
			}
			continue
		}
		if !isHexDigit(s[i]) {
			return false
		}
	}
	return true
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// --- Suggestions & Virtual Root ---

func (h *Handler) handleSuggestions(w http.ResponseWriter, r *http.Request) {
	u := currentUser(r)
	q := r.URL.Query()
	kinds := splitCSV(queryAny(q, "type", "Type", "includeItemTypes", "IncludeItemTypes"))
	if len(kinds) == 0 {
		kinds = []string{"Series", "Movie"}
	}
	limit := queryInt(q, 12, "limit", "Limit")
	startIndex := queryInt(q, 0, "startIndex", "StartIndex")
	filter := func(unplayed *bool) store.ItemFilter {
		return store.ItemFilter{
			UserID:            u.ID,
			IncludeKinds:      kinds,
			IsUnplayed:        unplayed,
			AllowedLibraryIDs: u.EnabledLibraries,
			MaxParentalRating: u.MaxParentalRating,
			SortBy:            "Random",
			Limit:             limit,
			StartIndex:        startIndex,
			IncludeSeriesInfo: true,
		}
	}
	unplayed := true
	items, total, err := h.store.QueryItems(filter(&unplayed))
	if err == nil && len(items) == 0 {
		// A user who watched everything still deserves suggestions.
		items, total, err = h.store.QueryItems(filter(nil))
	}
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	dtos := make([]BaseItemDto, 0, len(items))
	for _, it := range items {
		dtos = append(dtos, toBaseItemDtoForUser(it, h.serverID, false, u, nil))
	}
	writeJSON(w, http.StatusOK, QueryResult{Items: dtos, TotalRecordCount: total, StartIndex: startIndex})
}

// handleRootFolder serves the virtual AggregateFolder both /Items/Root and
// /Users/{uid}/Items/Root return.
func (h *Handler) handleRootFolder(w http.ResponseWriter, r *http.Request) {
	id := store.DeterministicID("virtual:root")
	writeJSON(w, http.StatusOK, BaseItemDto{
		Name:              "Media Folders",
		ServerId:          h.serverID,
		Id:                id,
		SortName:          "media folders",
		Type:              "AggregateFolder",
		IsFolder:          true,
		LocationType:      "FileSystem",
		Genres:            []string{},
		ProviderIds:       map[string]string{},
		ImageTags:         map[string]string{},
		BackdropImageTags: []string{},
		UserData:          UserItemDataDto{Key: id, ItemId: id},
	})
}

// --- Plugins, Scheduled Tasks & Storage Info ---

func (h *Handler) handleScheduledTasks(w http.ResponseWriter, r *http.Request) {
	state := "Idle"
	if h.scanner != nil && h.scanner.Status().Running {
		state = "Running"
	}
	id := store.DeterministicID("task:library-scan")
	writeJSON(w, http.StatusOK, []map[string]any{{
		"Name":        "Scan Media Library",
		"State":       state,
		"Id":          id,
		"Key":         "RefreshLibrary",
		"Description": "Scans all libraries for new and updated media.",
		"Category":    "Library",
		"IsHidden":    false,
		"IsEnabled":   true,
		"Triggers": []map[string]any{{
			"Type":          "IntervalTrigger",
			"IntervalTicks": int64(h.cfg.ScanIntervalMin) * 60 * 10_000_000,
		}},
	}})
}

func (h *Handler) handleSystemInfoStorage(w http.ResponseWriter, r *http.Request) {
	base := h.cfg.DataDir
	writeJSON(w, http.StatusOK, map[string]any{
		"ProgramDataFolder":      base,
		"WebFolder":              filepath.Join(base, "web"),
		"ImageCacheFolder":       h.cfg.ImagesDir(),
		"CacheFolder":            filepath.Join(base, "cache"),
		"LogFolder":              filepath.Join(base, "logs"),
		"InternalMetadataFolder": filepath.Join(base, "metadata"),
		"TranscodingTempFolder":  filepath.Join(base, "transcoding"),
	})
}

// --- LocalTrailers & SpecialFeatures (GET /Items/{id}/LocalTrailers, /SpecialFeatures) ---

// handleItemExtras serves the trailers or extras that live beside a media item.
// Jellyfin answers both routes with a bare BaseItemDto array, not a QueryResult.
func (h *Handler) handleItemExtras(w http.ResponseWriter, r *http.Request, itemID, route string) {
	u := currentUser(r)
	parent, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(u, parent) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	kind, limit := "Trailer", 50
	if route == "specialfeatures" {
		kind, limit = "Extra", 100
	}
	items, _, err := h.store.QueryItems(store.ItemFilter{
		UserID:         u.ID,
		ParentID:       itemID,
		IncludeKinds:   []string{kind},
		IncludeStreams: true,
		Limit:          limit,
		SkipTotalCount: true,
	})
	if err != nil {
		writeJSON(w, http.StatusOK, []BaseItemDto{})
		return
	}
	out := make([]BaseItemDto, 0, len(items))
	for _, it := range items {
		if !h.canAccessItem(u, it) {
			continue
		}
		out = append(out, toBaseItemDtoForUser(it, h.serverID, true, u, nil))
	}
	writeJSON(w, http.StatusOK, out)
}

// --- ThemeMedia (GET /Items/{id}/ThemeMedia, /ThemeSongs, /ThemeVideos) ---

// handleItemThemes serves an item's theme songs. Only ThemeSong rows are queried:
// one SQLite round trip answers all three routes, and theme videos are not
// scanned by Tektifin yet.
func (h *Handler) handleItemThemes(w http.ResponseWriter, r *http.Request, itemID, route string) {
	u := currentUser(r)
	parent, err := h.store.GetItem(itemID, u.ID, false)
	if err != nil {
		writeWireException(w, wireExceptionResourceNotFound)
		return
	}
	if !h.canAccessItem(u, parent) {
		writeWireException(w, wireExceptionSecurity)
		return
	}
	empty := QueryResult{Items: []BaseItemDto{}}
	songs := empty
	if items, _, qErr := h.store.QueryItems(store.ItemFilter{
		UserID:         u.ID,
		ParentID:       itemID,
		IncludeKinds:   []string{"ThemeSong"},
		Limit:          20,
		SkipTotalCount: true,
	}); qErr == nil {
		dtos := make([]BaseItemDto, 0, len(items))
		for _, it := range items {
			if !h.canAccessItem(u, it) {
				continue
			}
			dtos = append(dtos, toBaseItemDtoForUser(it, h.serverID, true, u, nil))
		}
		songs = QueryResult{Items: dtos, TotalRecordCount: len(dtos)}
	}
	if route == "thememedia" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ThemeVideosResult":     empty,
			"ThemeSongsResult":      songs,
			"SoundtrackSongsResult": empty,
		})
		return
	}
	if route == "themevideos" {
		writeJSON(w, http.StatusOK, empty)
		return
	}
	writeJSON(w, http.StatusOK, songs)
}
