package jellyfin

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

type p2LibraryFixture struct {
	h             *Handler
	cfg           *config.Config
	st            *store.Store
	admin         *store.User
	viewer        *store.User
	adminSession  *store.Session
	viewerSession *store.Session
}

func newP2LibraryFixture(t *testing.T) *p2LibraryFixture {
	t.Helper()
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	root := t.TempDir()
	local, err := storage.NewLocalFS(root)
	if err != nil {
		t.Fatalf("local storage: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.MediaDir = root
	cfg.Libraries = []config.LibraryConfig{{Name: "Movies", CollectionType: "movies", Prefix: "Movies"}}
	serverID, err := st.GetOrCreateServerID()
	if err != nil {
		t.Fatalf("server id: %v", err)
	}
	h := NewHandler(cfg, st, local, nil, nil, serverID)
	t.Cleanup(h.Close)
	if err := st.SyncLibraries([]store.Library{{
		ID: store.DeterministicID("library:Movies"), Name: "Movies", CollectionType: "movies", Prefix: "Movies",
	}}); err != nil {
		t.Fatalf("seed libraries: %v", err)
	}

	admin, err := st.CreateUser("p2-admin", "secret", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	viewer, err := st.CreateUser("p2-viewer", "secret", false, "auto")
	if err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	adminSession, err := st.CreateSession(admin.ID, "Test", "Box", "p2-admin", "1.0", false, "")
	if err != nil {
		t.Fatalf("admin session: %v", err)
	}
	viewerSession, err := st.CreateSession(viewer.ID, "Test", "Box", "p2-viewer", "1.0", false, "")
	if err != nil {
		t.Fatalf("viewer session: %v", err)
	}
	return &p2LibraryFixture{
		h: h, cfg: cfg, st: st, admin: admin, viewer: viewer,
		adminSession: adminSession, viewerSession: viewerSession,
	}
}

func (f *p2LibraryFixture) call(method, target, body string, admin bool) (*httptest.ResponseRecorder, bool) {
	user, session := f.viewer, f.viewerSession
	if admin {
		user, session = f.admin, f.adminSession
	}
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req = withAuth(req, user, session, ClientMeta{Token: session.Token})
	rec := httptest.NewRecorder()
	trimmed := strings.TrimRight(req.URL.Path, "/")
	if trimmed == "" {
		trimmed = "/"
	}
	lower := strings.ToLower(trimmed)
	handled := f.h.routeP2LibraryStructure(rec, req, splitPath(trimmed), splitPath(lower), lower)
	return rec, handled
}

func (f *p2LibraryFixture) virtualFolders(t *testing.T) []map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/Library/VirtualFolders", nil)
	req = withAuth(req, f.admin, f.adminSession, ClientMeta{Token: f.adminSession.Token})
	rec := httptest.NewRecorder()
	f.h.handleVirtualFolders(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET virtual folders = %d: %s", rec.Code, rec.Body.String())
	}
	var out []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode virtual folders: %v", err)
	}
	return out
}

func TestP2_1RouteIsMethodAware(t *testing.T) {
	f := newP2LibraryFixture(t)
	rec, handled := f.call(http.MethodGet, "/Library/VirtualFolders", "", true)
	if handled {
		t.Fatal("GET /Library/VirtualFolders was hijacked")
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("GET hook wrote a response: %q", rec.Body.String())
	}

	rec, handled = f.call(http.MethodPost, "/Library/VirtualFolders?name=Shows&collectionType=tvshows&paths=Shows", "", true)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("POST add = handled %v, status %d: %s", handled, rec.Code, rec.Body.String())
	}
}

func TestP2_1AllMutationsRequireAdmin(t *testing.T) {
	f := newP2LibraryFixture(t)
	libraryID := store.DeterministicID("library:Movies")
	tests := []struct {
		method string
		target string
		body   string
	}{
		{http.MethodPost, "/Library/VirtualFolders?name=Blocked&collectionType=movies&paths=Blocked", `{}`},
		{http.MethodDelete, "/Library/VirtualFolders?name=Movies", ""},
		{http.MethodPost, "/Library/VirtualFolders/LibraryOptions", fmt.Sprintf(`{"Id":%q,"LibraryOptions":{}}`, libraryID)},
		{http.MethodPost, "/Library/VirtualFolders/Name?name=Movies&newName=Films", ""},
		{http.MethodPost, "/Library/VirtualFolders/Paths", `{"Name":"Movies","PathInfo":{"Path":"Other"}}`},
		{http.MethodDelete, "/Library/VirtualFolders/Paths?name=Movies&path=Movies", ""},
		{http.MethodPost, "/Library/VirtualFolders/Paths/Update", `{"Name":"Movies","PathInfo":{"Path":"Other"}}`},
	}
	for _, tt := range tests {
		rec, handled := f.call(tt.method, tt.target, tt.body, false)
		if !handled || rec.Code != http.StatusForbidden {
			t.Errorf("%s %s = handled %v, status %d, want 403", tt.method, tt.target, handled, rec.Code)
		}
		if rec.Body.String() != wireProductionErrorBody {
			t.Errorf("%s %s body = %q, want production security error", tt.method, tt.target, rec.Body.String())
		}
	}
	if _, ok := f.cfg.FindLibrary("Blocked"); ok {
		t.Fatal("non-admin request added a library")
	}
}

func TestP2_1VirtualFolderRoundTrip(t *testing.T) {
	f := newP2LibraryFixture(t)
	rec, handled := f.call(http.MethodPost, "/Library/VirtualFolders?name=Shows&collectionType=tvshows&paths=Shows&refreshLibrary=false", `{"LibraryOptions":{"PathInfos":[{"Path":"Shows"}]}}`, true)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("add = handled %v, status %d: %s", handled, rec.Code, rec.Body.String())
	}
	if lib, ok := f.cfg.FindLibrary("Shows"); !ok || lib.Prefix != "Shows" {
		t.Fatalf("added config library = %+v, %v", lib, ok)
	}
	if _, err := f.st.GetLibrary(store.DeterministicID("library:Shows")); err != nil {
		t.Fatalf("added store library: %v", err)
	}

	folders := f.virtualFolders(t)
	found := false
	for _, folder := range folders {
		if folder["Name"] == "Shows" {
			found = true
			locations, _ := folder["Locations"].([]any)
			if len(locations) != 1 || locations[0] != "/Shows" {
				t.Fatalf("Shows locations = %#v", folder["Locations"])
			}
		}
	}
	if !found {
		t.Fatalf("GET did not return added folder: %#v", folders)
	}

	rec, handled = f.call(http.MethodPost, "/Library/VirtualFolders/Name?name=Shows&newName=Series&refreshLibrary=false", "", true)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("rename = handled %v, status %d: %s", handled, rec.Code, rec.Body.String())
	}
	if _, ok := f.cfg.FindLibrary("Shows"); ok {
		t.Fatal("old name remains after rename")
	}
	if lib, ok := f.cfg.FindLibrary("Series"); !ok || lib.Prefix != "Shows" {
		t.Fatalf("renamed config library = %+v, %v", lib, ok)
	}
	if lib, err := f.st.GetLibrary(store.DeterministicID("library:Shows")); err != nil || lib.Name != "Series" {
		t.Fatalf("renamed store library = %+v, %v", lib, err)
	}

	rec, handled = f.call(http.MethodDelete, "/Library/VirtualFolders?name=Series&refreshLibrary=false", "", true)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("remove = handled %v, status %d: %s", handled, rec.Code, rec.Body.String())
	}
	if _, ok := f.cfg.FindLibrary("Series"); ok {
		t.Fatal("removed library remains in config")
	}
	if _, err := f.st.GetLibrary(store.DeterministicID("library:Shows")); err == nil {
		t.Fatal("removed library remains in store")
	}
}

func TestP2_1LibraryOptionsAndPathMutations(t *testing.T) {
	f := newP2LibraryFixture(t)
	libraryID := store.DeterministicID("library:Movies")
	body := fmt.Sprintf(`{"Id":%q,"LibraryOptions":{"PathInfos":[{"Path":"Films"}]}}`, libraryID)
	rec, handled := f.call(http.MethodPost, "/Library/VirtualFolders/LibraryOptions", body, true)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("options = handled %v, status %d: %s", handled, rec.Code, rec.Body.String())
	}
	if lib, _ := f.cfg.FindLibrary("Movies"); lib.Prefix != "Films" {
		t.Fatalf("options prefix = %q, want Films", lib.Prefix)
	}

	rec, handled = f.call(http.MethodPost, "/Library/VirtualFolders/LibraryOptions", `{"Id":"unknown","LibraryOptions":{}}`, true)
	if !handled || rec.Code != http.StatusNotFound {
		t.Fatalf("unknown options ID = handled %v, status %d", handled, rec.Code)
	}

	rec, handled = f.call(http.MethodPost, "/Library/VirtualFolders/Paths?refreshLibrary=false", `{"Name":"Movies","Path":"Archive"}`, true)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("add path = handled %v, status %d: %s", handled, rec.Code, rec.Body.String())
	}
	if lib, _ := f.cfg.FindLibrary("Movies"); lib.Prefix != "Archive" {
		t.Fatalf("add path prefix = %q, want Archive", lib.Prefix)
	}

	rec, handled = f.call(http.MethodPost, "/Library/VirtualFolders/Paths/Update", `{"Name":"Movies","PathInfo":{"Path":"Movies/Updated"}}`, true)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("update path = handled %v, status %d: %s", handled, rec.Code, rec.Body.String())
	}
	if lib, _ := f.cfg.FindLibrary("Movies"); lib.Prefix != "Movies/Updated" {
		t.Fatalf("updated prefix = %q", lib.Prefix)
	}

	rec, handled = f.call(http.MethodDelete, "/Library/VirtualFolders/Paths?name=Movies&path="+url.QueryEscape("Movies/Updated")+"&refreshLibrary=false", "", true)
	if !handled || rec.Code != http.StatusNoContent {
		t.Fatalf("remove path = handled %v, status %d: %s", handled, rec.Code, rec.Body.String())
	}
	if lib, _ := f.cfg.FindLibrary("Movies"); lib.Prefix != "" {
		t.Fatalf("cleared prefix = %q, want empty", lib.Prefix)
	}
}

func TestP2_1RejectsUnsafePathsAndDuplicateNames(t *testing.T) {
	f := newP2LibraryFixture(t)
	before := f.cfg.GetLibraries()
	for _, raw := range []string{"../escape", "safe/../../escape", `..\\escape`} {
		rec, handled := f.call(http.MethodPost, "/Library/VirtualFolders?name=Bad&collectionType=movies&paths="+url.QueryEscape(raw), `{}`, true)
		if !handled || rec.Code != http.StatusBadRequest {
			t.Errorf("unsafe add path %q = handled %v, status %d", raw, handled, rec.Code)
		}
	}
	rec, handled := f.call(http.MethodPost, "/Library/VirtualFolders/Paths/Update", `{"Name":"Movies","PathInfo":{"Path":"../escape"}}`, true)
	if !handled || rec.Code != http.StatusBadRequest {
		t.Fatalf("unsafe update = handled %v, status %d", handled, rec.Code)
	}
	rec, handled = f.call(http.MethodPost, "/Library/VirtualFolders?name=movies&collectionType=movies&paths=Other", `{}`, true)
	if !handled || rec.Code != http.StatusBadRequest {
		t.Fatalf("duplicate add = handled %v, status %d", handled, rec.Code)
	}
	rec, handled = f.call(http.MethodPost, "/Library/VirtualFolders/Name?name=Movies&newName=", "", true)
	if !handled || rec.Code != http.StatusBadRequest {
		t.Fatalf("empty rename = handled %v, status %d", handled, rec.Code)
	}
	if !reflect.DeepEqual(before, f.cfg.GetLibraries()) {
		t.Fatalf("failed mutations changed config: before %+v after %+v", before, f.cfg.GetLibraries())
	}
}

func TestP2_1ConcurrentMutationsAreSafe(t *testing.T) {
	f := newP2LibraryFixture(t)
	const count = 8
	var wg sync.WaitGroup
	errs := make(chan error, count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("Concurrent-%d", i)
			rec, handled := f.call(http.MethodPost, "/Library/VirtualFolders?name="+name+"&collectionType=movies&paths="+name, `{}`, true)
			if !handled {
				errs <- fmt.Errorf("request %d was not handled", i)
				return
			}
			if rec.Code != http.StatusNoContent {
				errs <- fmt.Errorf("request %d status = %d: %s", i, rec.Code, rec.Body.String())
				return
			}
			errs <- nil
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := len(f.cfg.GetLibraries()); got != count+1 {
		t.Fatalf("library count = %d, want %d", got, count+1)
	}
}
