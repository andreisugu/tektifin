package jellyfin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

type p12Env struct {
	*authzEnv
	editor     *store.User
	outsider   *store.User
	editorTok  string
	outsiderTo string
	m1, m2, m3 string
}

func newP12Env(t *testing.T) *p12Env {
	t.Helper()
	base := newAuthzEnv(t)
	editor, err := base.st.CreateUser("editor", "editor-pass", false, "auto")
	if err != nil {
		t.Fatalf("create editor: %v", err)
	}
	outsider, err := base.st.CreateUser("outsider", "outsider-pass", false, "auto")
	if err != nil {
		t.Fatalf("create outsider: %v", err)
	}
	editorSess, err := base.st.CreateSession(editor.ID, "Test", "Test", "editor-device", "1.0", false, "")
	if err != nil {
		t.Fatalf("editor session: %v", err)
	}
	outsiderSess, err := base.st.CreateSession(outsider.ID, "Test", "Test", "outsider-device", "1.0", false, "")
	if err != nil {
		t.Fatalf("outsider session: %v", err)
	}
	libID := store.DeterministicID("library:Movies")
	if err := base.st.SyncLibraries([]store.Library{{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	ids := []string{
		store.DeterministicID("movie:P12/A"),
		store.DeterministicID("movie:P12/B"),
		store.DeterministicID("movie:P12/C"),
	}
	for i, id := range ids {
		if err := base.st.UpsertItem(&store.Item{
			ID: id, LibraryID: libID, ParentID: libID, Kind: "Movie",
			Name: "P12 Movie " + string(rune('A'+i)),
		}); err != nil {
			t.Fatalf("upsert item %s: %v", id, err)
		}
	}
	return &p12Env{
		authzEnv: base, editor: editor, outsider: outsider,
		editorTok: editorSess.Token, outsiderTo: outsiderSess.Token,
		m1: ids[0], m2: ids[1], m3: ids[2],
	}
}

func p12DecodePlaylist(t *testing.T, recBody []byte) PlaylistDto {
	t.Helper()
	var dto PlaylistDto
	if err := json.Unmarshal(recBody, &dto); err != nil {
		t.Fatalf("decode PlaylistDto: %v (body=%s)", err, recBody)
	}
	return dto
}

func TestP12PlaylistCreateGetAndVisibility(t *testing.T) {
	t.Parallel()
	e := newP12Env(t)
	body := map[string]any{
		"Name": "Shared List",
		"Ids":  []string{e.m1, e.m2},
		"Users": []map[string]any{
			{"UserId": e.editor.ID, "CanEdit": true},
			{"UserId": e.viewer.ID, "CanEdit": false},
		},
		"IsPublic":  false,
		"MediaType": "Video",
	}
	rec := e.request(http.MethodPost, "/Playlists", e.adminTok, p11JSON(t, body), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("create playlist = %d body=%q", rec.Code, rec.Body.String())
	}
	var created PlaylistCreationResult
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Id == "" {
		t.Fatalf("creation result = %+v err=%v body=%s", created, err, rec.Body.String())
	}
	plID := created.Id
	stored, err := e.st.GetPlaylist(plID)
	if err != nil {
		t.Fatalf("stored playlist: %v", err)
	}
	if stored.UserID != e.admin.ID || stored.Name != "Shared List" || stored.OpenAccess || stored.MediaType != "Video" ||
		len(stored.Shares) != 2 || stored.Shares[0].UserID != e.editor.ID || !stored.Shares[0].CanEdit ||
		stored.Shares[1].UserID != e.viewer.ID || stored.Shares[1].CanEdit {
		t.Fatalf("stored playlist = %+v", stored)
	}

	for name, tok := range map[string]string{"admin": e.adminTok, "editor": e.editorTok, "viewer": e.viewerTo} {
		rec = e.request(http.MethodGet, "/Playlists/"+plID, tok, "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET playlist as %s = %d body=%q", name, rec.Code, rec.Body.String())
		}
		dto := p12DecodePlaylist(t, rec.Body.Bytes())
		if dto.OpenAccess || len(dto.Shares) != 2 || len(dto.ItemIds) != 2 || dto.ItemIds[0] != e.m1 || dto.ItemIds[1] != e.m2 {
			t.Fatalf("playlist DTO as %s = %+v", name, dto)
		}
	}
	rec = e.request(http.MethodGet, "/Playlists/"+plID, e.outsiderTo, "", "")
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `"Playlist not found"` {
		t.Fatalf("outsider GET playlist = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Playlists/ffffffffffffffffffffffffffffffff", e.adminTok, "", "")
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `"Playlist not found"` {
		t.Fatalf("missing GET playlist = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Playlists/not-a-guid", e.adminTok, "", "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("malformed playlist id = %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}

	// Shared users can read items; the unshared outsider cannot.
	for name, tok := range map[string]string{"owner": e.adminTok, "editor": e.editorTok, "viewer": e.viewerTo} {
		rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Items", tok, "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET playlist items as %s = %d body=%q", name, rec.Code, rec.Body.String())
		}
	}
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Items", e.outsiderTo, "", "")
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `"Playlist not found"` {
		t.Fatalf("outsider GET playlist items = %d body=%q", rec.Code, rec.Body.String())
	}

	// Creation defaults and precedence: query ids/name override body, body
	// IsPublic defaults true, query-only is private.
	rec = e.request(http.MethodPost, "/Playlists?name=QueryName&ids="+e.m2, e.adminTok,
		p11JSON(t, map[string]any{"Name": "BodyName", "Ids": []string{e.m1}, "MediaType": "Video"}), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("precedence create = %d body=%q", rec.Code, rec.Body.String())
	}
	var precedence PlaylistCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &precedence)
	precedenceDTO := p12DecodePlaylist(t, e.request(http.MethodGet, "/Playlists/"+precedence.Id, e.adminTok, "", "").Body.Bytes())
	if !precedenceDTO.OpenAccess || len(precedenceDTO.ItemIds) != 1 || precedenceDTO.ItemIds[0] != e.m2 {
		t.Fatalf("precedence playlist = %+v", precedenceDTO)
	}
	stored, _ = e.st.GetPlaylist(precedence.Id)
	if stored.Name != "QueryName" {
		t.Fatalf("precedence name = %q, want QueryName", stored.Name)
	}
	rec = e.request(http.MethodPost, "/Playlists", e.adminTok, `{"Name":"BodyDefault"}`, "")
	var bodyDefault PlaylistCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &bodyDefault)
	if rec.Code != http.StatusOK || !p12DecodePlaylist(t, e.request(http.MethodGet, "/Playlists/"+bodyDefault.Id, e.adminTok, "", "").Body.Bytes()).OpenAccess {
		t.Fatalf("body default OpenAccess = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists?name=QueryOnly", e.adminTok, "", "")
	var queryOnly PlaylistCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &queryOnly)
	if rec.Code != http.StatusOK || p12DecodePlaylist(t, e.request(http.MethodGet, "/Playlists/"+queryOnly.Id, e.adminTok, "", "").Body.Bytes()).OpenAccess {
		t.Fatalf("query-only OpenAccess = %d body=%q", rec.Code, rec.Body.String())
	}

	// Admin may target another owner; non-admin targeting another is 403.
	rec = e.request(http.MethodPost, "/Playlists", e.adminTok,
		p11JSON(t, map[string]any{"Name": "For Viewer", "UserId": e.viewer.ID, "IsPublic": false}), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin create for viewer = %d body=%q", rec.Code, rec.Body.String())
	}
	var forViewer PlaylistCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &forViewer)
	if rec := e.request(http.MethodGet, "/Playlists/"+forViewer.Id, e.adminTok, "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("private playlist visible to non-owner admin: %d", rec.Code)
	}
	if rec := e.request(http.MethodGet, "/Playlists/"+forViewer.Id, e.viewerTo, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("viewer-owned playlist = %d", rec.Code)
	}
	rec = e.request(http.MethodPost, "/Playlists", e.viewerTo,
		p11JSON(t, map[string]any{"Name": "Hijack", "UserId": e.admin.ID}), "")
	if rec.Code != http.StatusForbidden || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("viewer targeting admin = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}

	// Validation edges.
	rec = e.request(http.MethodPost, "/Playlists", e.adminTok, `{}`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("missing Name = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = e.request(http.MethodPost, "/Playlists", e.adminTok, "", "")
	if rec.Code != http.StatusInternalServerError || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("empty body no query = %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists", e.adminTok, `{"Name":"BadMedia","MediaType":"Bogus"}`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("invalid MediaType = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = e.request(http.MethodPost, "/Playlists", e.adminTok, `{"Name":"BadItem","Ids":["ffffffffffffffffffffffffffffffff"]}`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("unknown item = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestP12PlaylistUpdateAndUserShares(t *testing.T) {
	t.Parallel()
	e := newP12Env(t)
	body := map[string]any{
		"Name": "Shares List", "Ids": []string{e.m1, e.m2}, "IsPublic": false,
		"Users": []map[string]any{
			{"UserId": e.editor.ID, "CanEdit": true},
			{"UserId": e.viewer.ID, "CanEdit": false},
		},
	}
	rec := e.request(http.MethodPost, "/Playlists", e.adminTok, p11JSON(t, body), "")
	var created PlaylistCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	plID := created.Id

	// GET /Users is owner-only (shared users get empty 403; invisible 404).
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users", e.adminTok, "", "")
	var users []PlaylistUserPermissions
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &users) != nil || len(users) != 2 {
		t.Fatalf("owner users = %d body=%q", rec.Code, rec.Body.String())
	}
	for name, tok := range map[string]string{"editor": e.editorTok, "viewer": e.viewerTo} {
		rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users", tok, "", "")
		if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
			t.Fatalf("%s GET users = %d body=%q", name, rec.Code, rec.Body.String())
		}
	}
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users", e.outsiderTo, "", "")
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `"Playlist not found"` {
		t.Fatalf("outsider GET users = %d body=%q", rec.Code, rec.Body.String())
	}

	// GET /Users/{id}: owner branch returns owner; editors can inspect shares;
	// read-only shares can only inspect themselves.
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users/"+e.viewer.ID, e.adminTok, "", "")
	var perm PlaylistUserPermissions
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &perm) != nil || perm.UserId != e.admin.ID || !perm.CanEdit {
		t.Fatalf("owner user lookup = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users/"+e.viewer.ID, e.editorTok, "", "")
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &perm) != nil || perm.UserId != e.viewer.ID || perm.CanEdit {
		t.Fatalf("editor lookup viewer = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users/"+e.viewer.ID, e.viewerTo, "", "")
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &perm) != nil || perm.UserId != e.viewer.ID {
		t.Fatalf("viewer self lookup = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users/"+e.editor.ID, e.viewerTo, "", "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("viewer lookup other = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users/"+e.admin.ID, e.editorTok, "", "")
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `"User permissions not found"` {
		t.Fatalf("editor lookup owner share = %d body=%q", rec.Code, rec.Body.String())
	}

	// POST /Users/{id}: owner only. Works on private playlists in Tektifin
	// (official 10.10.7 returns 500 when the target is not yet visible).
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Users/"+e.outsider.ID, e.adminTok, `{"CanEdit":true}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("owner add outsider share = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Users/"+e.editor.ID, e.editorTok, `{"CanEdit":true}`, "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("non-owner update share = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Users/"+e.viewer.ID, e.adminTok, `{}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("null CanEdit update = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users", e.adminTok, "", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &users)
	if len(users) != 3 || users[0].UserId != e.editor.ID || users[1].UserId != e.outsider.ID || users[2].UserId != e.viewer.ID || users[2].CanEdit {
		t.Fatalf("shares after update = %+v", users)
	}

	// POST /Playlists/{id}: visibility and edit ACL, full fields, null no-op.
	rec = e.request(http.MethodPost, "/Playlists/"+plID, e.viewerTo, `{"Name":"Viewer Edit"}`, "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("read-only viewer update = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID, e.editorTok, `{"Name":"Editor Rename"}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("editor update = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID, e.adminTok, `{}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("empty object update = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID, e.adminTok, "", "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("empty body update = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID, e.adminTok, `{"Name":`, "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("malformed update = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	full := map[string]any{
		"Name": "Owner Rename", "Ids": []string{e.m3},
		"Users": []map[string]any{{"UserId": e.editor.ID, "CanEdit": true}}, "IsPublic": true,
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID, e.adminTok, p11JSON(t, full), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("owner full update = %d body=%q", rec.Code, rec.Body.String())
	}
	dto := p12DecodePlaylist(t, e.request(http.MethodGet, "/Playlists/"+plID, e.viewerTo, "", "").Body.Bytes())
	if !dto.OpenAccess || len(dto.Shares) != 1 || dto.Shares[0].UserId != e.editor.ID || !dto.Shares[0].CanEdit ||
		len(dto.ItemIds) != 1 || dto.ItemIds[0] != e.m3 {
		t.Fatalf("updated PlaylistDto = %+v", dto)
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID, e.viewerTo, `{"Name":"Hijack"}`, "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("public viewer edit = %d body=%q", rec.Code, rec.Body.String())
	}
	// Clearing Ids/Users/IsPublic persists empty arrays and private visibility.
	rec = e.request(http.MethodPost, "/Playlists/"+plID, e.adminTok, `{"Ids":[],"Users":[],"IsPublic":false}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("clear fields = %d body=%q", rec.Code, rec.Body.String())
	}
	dto = p12DecodePlaylist(t, e.request(http.MethodGet, "/Playlists/"+plID, e.adminTok, "", "").Body.Bytes())
	if dto.OpenAccess || len(dto.Shares) != 0 || len(dto.ItemIds) != 0 {
		t.Fatalf("cleared PlaylistDto = %+v", dto)
	}
	// An administrator who is not the owner cannot edit an open playlist.
	rec = e.request(http.MethodPost, "/Playlists", e.viewerTo, `{"Name":"Viewer Own"}`, "")
	var viewerOwn PlaylistCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &viewerOwn)
	rec = e.request(http.MethodPost, "/Playlists/"+viewerOwn.Id, e.adminTok, `{"Name":"Admin Hijack"}`, "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("admin non-owner edit = %d body=%q", rec.Code, rec.Body.String())
	}

	// DELETE /Users/{id}: Jellyfin 10.10.7 validates the share and edit ACL
	// but its reference-equality removal leaves the share in place (204 no-op).
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Users/"+e.editor.ID, e.adminTok, `{"CanEdit":true}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("re-add editor = %d", rec.Code)
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Users/"+e.viewer.ID, e.adminTok, `{"CanEdit":false}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("add viewer = %d", rec.Code)
	}
	rec = e.request(http.MethodDelete, "/Playlists/"+plID+"/Users/"+e.viewer.ID, e.outsiderTo, "", "")
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `"Playlist not found"` {
		t.Fatalf("outsider remove share = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodDelete, "/Playlists/"+plID+"/Users/"+e.viewer.ID, e.viewerTo, "", "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("read-only viewer remove share = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodDelete, "/Playlists/"+plID+"/Users/"+e.viewer.ID, e.editorTok, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("editor remove share = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodDelete, "/Playlists/"+plID+"/Users/"+e.viewer.ID, e.adminTok, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("repeat owner remove share = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodGet, "/Playlists/"+plID+"/Users", e.adminTok, "", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &users)
	if len(users) != 2 || users[0].UserId != e.editor.ID || users[1].UserId != e.viewer.ID {
		t.Fatalf("shares after delete no-op = %+v", users)
	}
	rec = e.request(http.MethodDelete, "/Playlists/"+plID+"/Users/"+e.outsider.ID, e.adminTok, "", "")
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `"User permissions not found"` {
		t.Fatalf("missing share delete = %d body=%q", rec.Code, rec.Body.String())
	}
}

func TestP12PlaylistItemMutationsUseShareACL(t *testing.T) {
	t.Parallel()
	e := newP12Env(t)
	rec := e.request(http.MethodPost, "/Playlists", e.adminTok,
		`{"Name":"Edit ACL","MediaType":"Video","IsPublic":false,"Users":[{"UserId":"`+e.editor.ID+`","CanEdit":true},{"UserId":"`+e.viewer.ID+`","CanEdit":false}]}`, "")
	var created PlaylistCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	plID := created.Id

	// Editor share can add/remove/move; read-only and outsider cannot.
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Items?ids="+e.m1, e.editorTok, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("editor add item = %d body=%q", rec.Code, rec.Body.String())
	}
	// Guid.Empty lookups throw in Jellyfin's LibraryManager (400 text/plain);
	// unknown non-empty GUIDs are filtered out and remain a 204 no-op.
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Items?ids=00000000000000000000000000000000", e.editorTok, "", "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("editor add Guid.Empty item = %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Items?ids=ffffffffffffffffffffffffffffffff", e.editorTok, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("editor add unknown non-empty item = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Items?ids="+e.m2, e.viewerTo, "", "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("read-only viewer add item = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Items?ids="+e.m2, e.outsiderTo, "", "")
	if rec.Code != http.StatusNotFound || strings.TrimSpace(rec.Body.String()) != `"Playlist not found"` {
		t.Fatalf("outsider add item = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Playlists/"+plID+"/Items/"+e.m1+"/Move/0", e.editorTok, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("editor move item = %d", rec.Code)
	}
	rec = e.request(http.MethodDelete, "/Playlists/"+plID+"/Items?entryIds="+e.m1, e.viewerTo, "", "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("read-only viewer remove item = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodDelete, "/Playlists/"+plID+"/Items?entryIds="+e.m1, e.editorTok, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("editor remove item = %d", rec.Code)
	}
}

func TestP12CollectionsPolicyAndFields(t *testing.T) {
	t.Parallel()
	e := newP12Env(t)
	// Non-admin without EnableCollectionManagement is denied by policy.
	rec := e.request(http.MethodPost, "/Collections?name=Denied", e.viewerTo, "", "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("viewer collection denied = %d body=%q", rec.Code, rec.Body.String())
	}
	// Admin can manage despite default policy false (admin bypass).
	parentID := store.DeterministicID("library:Movies")
	rec = e.request(http.MethodPost, "/Collections?name=Locked+Set&ids="+e.m1+","+e.m2+"&isLocked=true&parentId="+parentID, e.adminTok, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("admin create collection = %d body=%q", rec.Code, rec.Body.String())
	}
	var created CollectionCreationResult
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.Id == "" {
		t.Fatalf("collection result = %+v err=%v", created, err)
	}
	col, err := e.st.GetCollection(created.Id)
	if err != nil || !col.IsLocked || col.Name != "Locked Set" || col.ItemCount != 2 {
		t.Fatalf("stored collection = %+v err=%v", col, err)
	}
	// Duplicate name resolves to same ID and updates lock flag.
	rec = e.request(http.MethodPost, "/Collections?name=Locked+Set&isLocked=false", e.adminTok, "", "")
	var again CollectionCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &again)
	if rec.Code != http.StatusOK || again.Id != created.Id {
		t.Fatalf("duplicate collection = %d %q body=%q", rec.Code, again.Id, rec.Body.String())
	}
	col, _ = e.st.GetCollection(created.Id)
	if col.IsLocked {
		t.Fatal("duplicate collection did not update isLocked")
	}
	// Locked flag is surfaced on the collection DTO (LockData).
	rec = e.request(http.MethodPost, "/Collections?name=LockVisible&isLocked=true", e.adminTok, "", "")
	var lockVisible CollectionCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &lockVisible)
	rec = e.request(http.MethodGet, "/Users/"+e.admin.ID+"/Items/"+lockVisible.Id, e.adminTok, "", "")
	var dto BaseItemDto
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &dto) != nil || !dto.LockData || dto.Type != "BoxSet" || dto.ParentId == "" {
		t.Fatalf("locked collection DTO = %d body=%q dto=%+v", rec.Code, rec.Body.String(), dto)
	}

	// Grant viewer EnableCollectionManagement via policy endpoint; now all
	// collection mutations work (create/add/remove), while outsider stays 403.
	rec = e.request(http.MethodPost, "/Users/"+e.viewer.ID+"/Policy", e.adminTok, `{"EnableCollectionManagement":true}`, "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("enable collection management = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Collections?name=Viewer+Set&ids="+e.m1, e.viewerTo, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer create collection with policy = %d body=%q", rec.Code, rec.Body.String())
	}
	var viewerCol CollectionCreationResult
	_ = json.Unmarshal(rec.Body.Bytes(), &viewerCol)
	rec = e.request(http.MethodPost, "/Collections/"+viewerCol.Id+"/Items?ids="+e.m2, e.viewerTo, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("viewer add collection item = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodDelete, "/Collections/"+viewerCol.Id+"/Items?ids="+e.m2, e.outsiderTo, "", "")
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("outsider remove collection item = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodDelete, "/Collections/"+viewerCol.Id+"/Items?ids="+e.m2, e.viewerTo, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("viewer remove collection item = %d body=%q", rec.Code, rec.Body.String())
	}
	// Invalid query field values and missing ids.
	rec = e.request(http.MethodPost, "/Collections?name=BadLock&isLocked=yes", e.adminTok, "", "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("invalid isLocked = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = e.request(http.MethodPost, "/Collections?name=BadParent&parentId=not-a-guid", e.adminTok, "", "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "application/json" {
		t.Fatalf("invalid parentId = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = e.request(http.MethodPost, "/Collections", e.adminTok, "", "")
	if rec.Code != http.StatusInternalServerError || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("missing collection name = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	// Missing ids is a 204 no-op when the collection exists (official
	// CollectionManager loops over an empty query list); unknown collection is
	// still the controller's 400 text/plain argument error above.
	rec = e.request(http.MethodPost, "/Collections/"+viewerCol.Id+"/Items", e.viewerTo, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("missing collection ids = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodDelete, "/Collections/"+viewerCol.Id+"/Items", e.viewerTo, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("missing collection remove ids = %d body=%q", rec.Code, rec.Body.String())
	}
	// Guid.Empty lookups throw in Jellyfin's LibraryManager; unknown
	// non-empty IDs are ignored by removal but rejected by addition.
	rec = e.request(http.MethodDelete, "/Collections/"+viewerCol.Id+"/Items?ids=00000000000000000000000000000000", e.viewerTo, "", "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("collection remove Guid.Empty id = %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = e.request(http.MethodDelete, "/Collections/"+viewerCol.Id+"/Items?ids=ffffffffffffffffffffffffffffffff", e.viewerTo, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("collection remove unknown non-empty id = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Collections/"+viewerCol.Id+"/Items?ids=ffffffffffffffffffffffffffffffff", e.viewerTo, "", "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("collection add unknown non-empty id = %d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = e.request(http.MethodDelete, "/Collections/"+viewerCol.Id+"/Items?ids=not-a-guid", e.viewerTo, "", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("collection remove unparseable id = %d body=%q", rec.Code, rec.Body.String())
	}
	rec = e.request(http.MethodPost, "/Collections/ffffffffffffffffffffffffffffffff/Items", e.adminTok, "", "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("missing unknown collection ids = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	rec = e.request(http.MethodPost, "/Collections?name=UnknownItem&ids=ffffffffffffffffffffffffffffffff", e.adminTok, "", "")
	if rec.Code != http.StatusBadRequest || tier1MediaType(rec.Header().Get("Content-Type")) != "text/plain" {
		t.Fatalf("unknown collection item = %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
}
