package jellyfin

import (
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

func p17VirtualRenameTV(t *testing.T, e *batch1Env) {
	t.Helper()
	if err := e.st.SyncLibraries([]store.Library{
		{ID: e.showsLibID, Name: "TV", CollectionType: "tvshows", Prefix: "TV"},
		{ID: e.movieLibID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("rename Shows to TV: %v", err)
	}
}

func p17VirtualPlaylist(t *testing.T, e *batch1Env, ownerID, name string, openAccess bool, shares ...store.PlaylistShare) store.Playlist {
	t.Helper()
	pl, err := e.st.CreatePlaylistWithOptions(store.PlaylistCreationOptions{
		UserID: ownerID, Name: name, MediaType: "Video", OpenAccess: openAccess, Shares: shares,
	})
	if err != nil {
		t.Fatalf("create playlist %q: %v", name, err)
	}
	return *pl
}

func p17VirtualView(t *testing.T, wire p17ClientQueryWire, name string) map[string]any {
	t.Helper()
	for _, item := range wire.Items {
		if item["Name"] == name {
			return item
		}
	}
	t.Fatalf("view %q missing from %+v", name, wire.Items)
	return nil
}

func p17VirtualViewID(t *testing.T, wire p17ClientQueryWire, name string) string {
	t.Helper()
	id, _ := p17VirtualView(t, wire, name)["Id"].(string)
	if id == "" {
		t.Fatalf("view %q has no ID: %+v", name, wire.Items)
	}
	return id
}

func p17VirtualNames(t *testing.T, wire p17ClientQueryWire, want ...string) {
	t.Helper()
	if got := p17ClientNames(wire); !reflect.DeepEqual(got, want) {
		t.Fatalf("view names = %v, want %v; response=%+v", got, want, wire)
	}
}

func TestP17ViewsAccumulatedVirtualViewsAndTargetScope(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17VirtualRenameTV(t, e)
	if _, err := e.st.CreateCollectionWithOptions("Box Set", "", []string{e.movieID}, false); err != nil {
		t.Fatalf("create collection: %v", err)
	}
	p17VirtualPlaylist(t, e, e.admin.ID, "Admin public", true)

	adminViews := p17ClientQuery(t, e, "/UserViews", e.adminTok)
	p17VirtualNames(t, adminViews, "Collections", "Movies", "Playlists", "TV")
	playlists := p17VirtualView(t, adminViews, "Playlists")
	if playlists["Type"] != "UserView" || playlists["CollectionType"] != "playlists" {
		t.Fatalf("Playlists view shape = %+v, want UserView/playlists", playlists)
	}
	adminPlaylistsID := p17VirtualViewID(t, adminViews, "Playlists")
	if again := p17VirtualViewID(t, p17ClientQuery(t, e, "/UserViews", e.adminTok), "Playlists"); again != adminPlaylistsID {
		t.Fatalf("Playlists ID changed between identical requests: %q != %q", again, adminPlaylistsID)
	}

	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	targetViews := p17ClientQuery(t, e, "/UserViews?userId="+e.viewer.ID, e.adminTok)
	p17VirtualNames(t, targetViews, "Movies", "Playlists")
	targetPlaylistsID := p17VirtualViewID(t, targetViews, "Playlists")
	if targetPlaylistsID == adminPlaylistsID {
		t.Fatalf("admin and target viewer received the same user-specific Playlists ID %q", targetPlaylistsID)
	}
	if again := p17VirtualViewID(t, p17ClientQuery(t, e, "/UserViews?userId="+e.viewer.ID, e.adminTok), "Playlists"); again != targetPlaylistsID {
		t.Fatalf("target Playlists ID changed between identical requests: %q != %q", again, targetPlaylistsID)
	}
}

func TestP17PlaylistsViewParentContentsAndTargetACL(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17VirtualPlaylist(t, e, e.admin.ID, "Admin private", false)
	p17VirtualPlaylist(t, e, e.admin.ID, "Admin public", true)
	p17VirtualPlaylist(t, e, e.viewer.ID, "Viewer private", false)
	p17VirtualPlaylist(t, e, e.friend.ID, "Shared with viewer", false, store.PlaylistShare{UserID: e.viewer.ID})
	p17VirtualPlaylist(t, e, e.friend.ID, "Friend secret", false)

	adminViews := p17ClientQuery(t, e, "/UserViews", e.adminTok)
	adminViewID := p17VirtualViewID(t, adminViews, "Playlists")
	targetViews := p17ClientQuery(t, e, "/UserViews?userId="+e.viewer.ID, e.adminTok)
	targetViewID := p17VirtualViewID(t, targetViews, "Playlists")

	adminItems := p17ClientQuery(t, e, "/Items?parentId="+adminViewID, e.adminTok)
	p17VirtualNames(t, adminItems, "Admin private", "Admin public")
	viewerWant := []string{"Admin public", "Shared with viewer", "Viewer private"}
	for _, path := range []string{
		"/Items?parentId=" + targetViewID + "&userId=" + e.viewer.ID,
		"/Items?parentId=" + adminViewID + "&userId=" + e.viewer.ID,
	} {
		items := p17ClientQuery(t, e, path, e.adminTok)
		p17VirtualNames(t, items, viewerWant...)
		if items.TotalRecordCount != len(viewerWant) {
			t.Fatalf("GET %s total = %d, want %d", path, items.TotalRecordCount, len(viewerWant))
		}
	}
	viewerItems := p17ClientQuery(t, e, "/Items?parentId="+targetViewID, e.viewerTok)
	p17VirtualNames(t, viewerItems, viewerWant...)

	rec := e.do(http.MethodGet, "/Items?parentId="+targetViewID+"&userId="+e.admin.ID, e.viewerTok, nil)
	assertProductionError(t, rec, http.StatusForbidden)
}

func TestP17ViewsOrderedViewsExclusionsAndLegacyScope(t *testing.T) {
	t.Parallel()
	e := newBatch1Env(t)
	p17VirtualRenameTV(t, e)
	if _, err := e.st.CreateCollectionWithOptions("Box Set", "", []string{e.movieID}, false); err != nil {
		t.Fatalf("create collection: %v", err)
	}
	p17VirtualPlaylist(t, e, e.admin.ID, "Admin public", true)
	baseline := p17ClientQuery(t, e, "/UserViews", e.adminTok)
	collectionsID := p17VirtualViewID(t, baseline, "Collections")
	playlistsID := p17VirtualViewID(t, baseline, "Playlists")

	configuration := fmt.Sprintf(`{"OrderedViews":[%q,%q]}`, playlistsID, e.showsLibID)
	if rec := e.do(http.MethodPost, "/Users/"+e.admin.ID+"/Configuration", e.adminTok, []byte(configuration)); rec.Code != http.StatusNoContent {
		t.Fatalf("set OrderedViews = %d body=%s", rec.Code, rec.Body.String())
	}
	ordered := p17ClientQuery(t, e, "/UserViews", e.adminTok)
	p17VirtualNames(t, ordered, "Playlists", "TV", "Collections", "Movies")

	configuration = fmt.Sprintf(`{"OrderedViews":[],"MyMediaExcludes":[%q,%q]}`, collectionsID, playlistsID)
	if rec := e.do(http.MethodPost, "/Users/"+e.admin.ID+"/Configuration", e.adminTok, []byte(configuration)); rec.Code != http.StatusNoContent {
		t.Fatalf("set MyMediaExcludes = %d body=%s", rec.Code, rec.Body.String())
	}
	p17VirtualNames(t, p17ClientQuery(t, e, "/UserViews", e.adminTok), "Movies", "TV")
	p17VirtualNames(t, p17ClientQuery(t, e, "/UserViews?includeHidden=true", e.adminTok), "Collections", "Movies", "Playlists", "TV")

	if err := e.st.UpdateUserPermissions(e.viewer.ID, []string{e.movieLibID}, 0); err != nil {
		t.Fatalf("restrict viewer: %v", err)
	}
	legacy := p17ClientQuery(t, e, "/library/mediafolders", e.adminTok)
	p17VirtualNames(t, legacy, "Movies", "TV")
	legacyTargeted := p17ClientQuery(t, e, "/library/mediafolders?userId="+e.viewer.ID, e.adminTok)
	if !reflect.DeepEqual(legacyTargeted, legacy) {
		t.Fatalf("legacy mediafolders changed with target: got %+v want %+v", legacyTargeted, legacy)
	}
	for _, item := range legacy.Items {
		if name, _ := item["Name"].(string); name == "Collections" || name == "Playlists" {
			t.Fatalf("legacy mediafolders leaked virtual view: %+v", item)
		}
	}
}
