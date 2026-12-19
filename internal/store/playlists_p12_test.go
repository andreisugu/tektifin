package store

import (
	"errors"
	"reflect"
	"testing"
)

func seedPlaylistMedia(t *testing.T, st *Store, ids ...string) {
	t.Helper()
	libID := DeterministicID("library:Movies")
	if err := st.SyncLibraries([]Library{{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	for i, id := range ids {
		if err := st.UpsertItem(&Item{
			ID: id, LibraryID: libID, ParentID: libID, Kind: "Movie",
			Name: "Movie " + string(rune('A'+i)),
		}); err != nil {
			t.Fatalf("upsert item %s: %v", id, err)
		}
	}
}

func TestPlaylistFullOptionsAndShares(t *testing.T) {
	st := openUserStore(t)
	owner, _ := st.CreateUser("owner", "pw", false, "auto")
	editor, _ := st.CreateUser("editor", "pw", false, "auto")
	viewer, _ := st.CreateUser("viewer", "pw", false, "auto")
	other, _ := st.CreateUser("other", "pw", false, "auto")
	admin, _ := st.CreateUser("admin", "pw", true, "auto")
	m1 := DeterministicID("movie:PlaylistFull/1")
	m2 := DeterministicID("movie:PlaylistFull/2")
	m3 := DeterministicID("movie:PlaylistFull/3")
	seedPlaylistMedia(t, st, m1, m2, m3)

	pl, err := st.CreatePlaylistWithOptions(PlaylistCreationOptions{
		UserID: owner.ID, Name: "  Full List  ", ItemIDs: []string{m1, m2},
		MediaType: "Audio", OpenAccess: false,
		Shares: []PlaylistShare{
			{UserID: editor.ID, CanEdit: true},
			{UserID: viewer.ID, CanEdit: false},
			{UserID: editor.ID, CanEdit: true}, // duplicate collapses
		},
	})
	if err != nil {
		t.Fatalf("create playlist: %v", err)
	}
	if pl.Name != "Full List" || pl.MediaType != "Audio" || pl.OpenAccess || pl.ItemCount != 2 || len(pl.Shares) != 2 {
		t.Fatalf("created playlist = %+v", pl)
	}
	if got, _ := st.GetPlaylistItemIDs(pl.ID); !reflect.DeepEqual(got, []string{m1, m2}) {
		t.Fatalf("playlist item order = %v", got)
	}
	if !pl.VisibleTo(owner.ID) || !pl.VisibleTo(editor.ID) || !pl.VisibleTo(viewer.ID) || pl.VisibleTo(other.ID) {
		t.Fatalf("private visibility mismatch: %+v", pl)
	}
	if !pl.EditableBy(owner.ID) || !pl.EditableBy(editor.ID) || pl.EditableBy(viewer.ID) || pl.EditableBy(admin.ID) {
		t.Fatalf("edit permission mismatch for private list")
	}
	if _, ok := pl.ShareFor(viewer.ID); !ok {
		t.Fatal("viewer share missing")
	}
	if got, err := st.ListPlaylists(owner.ID); err != nil || len(got) != 1 || got[0].ID != pl.ID {
		t.Fatalf("list owner playlists = %+v err=%v", got, err)
	}

	// Public visibility and opaque edit boundaries.
	open := true
	newName := "  Shared Name  "
	newIDs := []string{m3, m1}
	newShares := []PlaylistShare{{UserID: viewer.ID, CanEdit: true}}
	if err := st.UpdatePlaylistForUser(other.ID, pl.ID, PlaylistUpdateOptions{Name: &newName}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invisible update = %v, want ErrNotFound", err)
	}
	if err := st.UpdatePlaylistForUser(viewer.ID, pl.ID, PlaylistUpdateOptions{Name: &newName}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read-only viewer update = %v, want ErrForbidden", err)
	}
	if err := st.UpdatePlaylistForUser(editor.ID, pl.ID, PlaylistUpdateOptions{
		Name: &newName, ItemIDs: &newIDs, Shares: &newShares, OpenAccess: &open,
	}); err != nil {
		t.Fatalf("editor update: %v", err)
	}
	got, err := st.GetPlaylist(pl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Shared Name" || !got.OpenAccess || len(got.Shares) != 1 || got.Shares[0].UserID != viewer.ID || !got.Shares[0].CanEdit {
		t.Fatalf("updated playlist = %+v", got)
	}
	if ids, _ := st.GetPlaylistItemIDs(pl.ID); !reflect.DeepEqual(ids, []string{m3, m1}) {
		t.Fatalf("updated item order = %v", ids)
	}
	if !got.VisibleTo(other.ID) || !got.EditableBy(viewer.ID) {
		t.Fatalf("updated share/public visibility failed: %+v", got)
	}
	// Nil fields leave existing values intact; empty Ids clears items.
	empty := []string{}
	if err := st.UpdatePlaylistForUser(owner.ID, pl.ID, PlaylistUpdateOptions{ItemIDs: &empty}); err != nil {
		t.Fatalf("clear items: %v", err)
	}
	got, _ = st.GetPlaylist(pl.ID)
	if got.Name != "Shared Name" || len(got.Shares) != 1 || !got.OpenAccess {
		t.Fatalf("partial update lost fields: %+v", got)
	}
	if ids, _ := st.GetPlaylistItemIDs(pl.ID); len(ids) != 0 {
		t.Fatalf("items not cleared: %v", ids)
	}
}

func TestPlaylistShareAddReplaceRemove(t *testing.T) {
	st := openUserStore(t)
	owner, _ := st.CreateUser("owner", "pw", false, "auto")
	editor, _ := st.CreateUser("editor", "pw", false, "auto")
	target, _ := st.CreateUser("target", "pw", false, "auto")
	pl, err := st.CreatePlaylistWithOptions(PlaylistCreationOptions{
		UserID: owner.ID, Name: "Shares", MediaType: "Video",
		Shares: []PlaylistShare{{UserID: editor.ID, CanEdit: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Adding a share to a private playlist works (Jellyfin 10.10.7 has a null
	// lookup bug here; Tektifin keeps the owner-driven behavior functional).
	if err := st.AddPlaylistShare(owner.ID, pl.ID, target.ID, false); err != nil {
		t.Fatalf("owner add share on private playlist: %v", err)
	}
	if err := st.AddPlaylistShare(editor.ID, pl.ID, target.ID, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-owner add share = %v", err)
	}
	// Re-adding moves the share to the end and updates CanEdit.
	if err := st.AddPlaylistShare(owner.ID, pl.ID, editor.ID, false); err != nil {
		t.Fatalf("replace share: %v", err)
	}
	got, _ := st.GetPlaylist(pl.ID)
	if len(got.Shares) != 2 || got.Shares[0].UserID != target.ID || got.Shares[1].UserID != editor.ID || got.Shares[1].CanEdit {
		t.Fatalf("share add/replace order = %+v", got.Shares)
	}
	// Editor share no longer CanEdit, so removal is forbidden for editor.
	if err := st.RemovePlaylistShare(editor.ID, pl.ID, target.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read-only remove share = %v", err)
	}
	if err := st.RemovePlaylistShare(owner.ID, pl.ID, editor.ID); err != nil {
		t.Fatalf("owner remove share: %v", err)
	}
	got, _ = st.GetPlaylist(pl.ID)
	if len(got.Shares) != 1 || got.Shares[0].UserID != target.ID {
		t.Fatalf("shares after remove = %+v", got.Shares)
	}
	if err := st.RemovePlaylistShare(owner.ID, pl.ID, editor.ID); !errors.Is(err, ErrShareNotFound) {
		t.Fatalf("missing share remove = %v, want ErrShareNotFound", err)
	}
	// A CanEdit share can remove another share too.
	if err := st.AddPlaylistShare(owner.ID, pl.ID, editor.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := st.RemovePlaylistShare(editor.ID, pl.ID, target.ID); err != nil {
		t.Fatalf("editor remove share: %v", err)
	}
	got, _ = st.GetPlaylist(pl.ID)
	if len(got.Shares) != 1 || got.Shares[0].UserID != editor.ID {
		t.Fatalf("shares after editor remove = %+v", got.Shares)
	}
}

func TestCollectionLockedRoundTrip(t *testing.T) {
	st := openUserStore(t)
	col, err := st.CreateCollectionWithOptions(" Locked Set ", "overview", nil, true)
	if err != nil {
		t.Fatalf("create locked collection: %v", err)
	}
	if !col.IsLocked || col.Name != "Locked Set" {
		t.Fatalf("created collection = %+v", col)
	}
	again, err := st.CreateCollectionWithOptions("Locked Set", "updated", nil, false)
	if err != nil {
		t.Fatalf("recreate collection: %v", err)
	}
	if again.ID != col.ID || again.IsLocked {
		t.Fatalf("duplicate collection = %+v, want same id unlocked", again)
	}
	list, err := st.ListCollections()
	if err != nil || len(list) != 1 || list[0].IsLocked {
		t.Fatalf("list collections = %+v err=%v", list, err)
	}
	def, err := st.CreateCollection("Default Set", "", nil)
	if err != nil || def.IsLocked {
		t.Fatalf("default collection = %+v err=%v", def, err)
	}
	list, _ = st.ListCollections()
	if len(list) != 2 {
		t.Fatalf("collections = %+v", list)
	}
}
