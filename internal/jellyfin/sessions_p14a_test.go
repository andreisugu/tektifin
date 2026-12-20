package jellyfin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andreisugu/tektifin/internal/store"
)

// p14aCall invokes a slice handler directly with proper auth context, bypassing
// the main router (which the integrator wires). This tests the handler logic in
// isolation.
func p14aCall(
	e *authzEnv,
	method, path, token, body string,
	fn func(w http.ResponseWriter, r *http.Request),
) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if body != "" {
		reader = bytes.NewReader([]byte(body))
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = "127.0.0.1:12345"

	// Resolve the session and user from the token.
	cm := ParseMediaBrowserAuth(req)
	if token != "" {
		cm.Token = token
	}
	sess, u, err := e.st.LookupSession(cm.Token)
	if err != nil {
		// Return a 401-like response.
		rec := httptest.NewRecorder()
		writeAuthChallenge(rec)
		return rec
	}
	req = withAuth(req, u, sess, cm)

	rec := httptest.NewRecorder()
	fn(rec, req)
	return rec
}

func p14aDecodeDeviceInfo(t *testing.T, body []byte) DeviceInfoDto {
	t.Helper()
	var dto DeviceInfoDto
	if err := json.Unmarshal(body, &dto); err != nil {
		t.Fatalf("decode DeviceInfoDto: %v (body=%s)", err, body)
	}
	return dto
}

func p14aDecodeDeviceList(t *testing.T, body []byte) DeviceInfoDtoQueryResult {
	t.Helper()
	var dto DeviceInfoDtoQueryResult
	if err := json.Unmarshal(body, &dto); err != nil {
		t.Fatalf("decode DeviceInfoDtoQueryResult: %v (body=%s)", err, body)
	}
	return dto
}

func TestP14aSessionsCapabilitiesQuery(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	// Ensure migration is called (integrator would call this at startup).
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	path := "/Sessions/Capabilities?playableMediaTypes=Video,Audio&supportedCommands=MoveUp,Select,Back&supportsMediaControl=true&supportsPersistentIdentifier=true"
	rec := p14aCall(e, http.MethodPost, path, e.viewerTo, "", e.h.handleSessionsCapabilitiesP14a)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("capabilities query = %d body=%q", rec.Code, rec.Body.String())
	}

	// Verify via the store directly.
	caps, err := e.st.GetSessionCapabilities(e.viewerTo)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if caps == nil {
		t.Fatal("expected capabilities, got nil")
	}
	if len(caps.PlayableMediaTypes) != 2 || caps.PlayableMediaTypes[0] != "Video" {
		t.Fatalf("PlayableMediaTypes = %+v", caps.PlayableMediaTypes)
	}
	if len(caps.SupportedCommands) != 3 {
		t.Fatalf("SupportedCommands = %+v", caps.SupportedCommands)
	}
	if !caps.SupportsMediaControl || !caps.SupportsPersistentIdentifier {
		t.Fatalf("bools = %+v", caps)
	}
}

func TestP14aSessionsCapabilitiesFull(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	body := `{
		"PlayableMediaTypes": ["Video"],
		"SupportedCommands": ["PlayState", "Play", "DisplayMessage"],
		"SupportsMediaControl": true,
		"SupportsPersistentIdentifier": false,
		"IconUrl": "/icon.png"
	}`
	rec := p14aCall(e, http.MethodPost, "/Sessions/Capabilities/Full", e.adminTok, body, e.h.handleSessionsCapabilitiesFullP14a)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("capabilities full = %d body=%q", rec.Code, rec.Body.String())
	}

	caps, err := e.st.GetSessionCapabilities(e.adminTok)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if caps == nil {
		t.Fatal("expected capabilities, got nil")
	}
	if len(caps.PlayableMediaTypes) != 1 || caps.PlayableMediaTypes[0] != "Video" {
		t.Fatalf("PlayableMediaTypes = %+v", caps.PlayableMediaTypes)
	}
	if len(caps.SupportedCommands) != 3 {
		t.Fatalf("SupportedCommands = %+v", caps.SupportedCommands)
	}
	if !caps.SupportsMediaControl {
		t.Fatal("SupportsMediaControl = false")
	}
	if caps.SupportsPersistentIdentifier {
		t.Fatal("SupportsPersistentIdentifier = true, want false")
	}
	if caps.IconUrl != "/icon.png" {
		t.Fatalf("IconUrl = %q", caps.IconUrl)
	}
}

func TestP14aSessionsCapabilitiesRepeatedQueryCommands(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	path := "/Sessions/Capabilities?playableMediaTypes=Video&supportedCommands=PlayState&supportedCommands=Play&supportsMediaControl=true&supportsPersistentIdentifier=true"
	rec := p14aCall(e, http.MethodPost, path, e.viewerTo, "", e.h.handleSessionsCapabilitiesP14a)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("repeated capabilities query = %d body=%q", rec.Code, rec.Body.String())
	}
	caps, err := e.st.GetSessionCapabilities(e.viewerTo)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if len(caps.SupportedCommands) != 2 || caps.SupportedCommands[0] != "PlayState" || caps.SupportedCommands[1] != "Play" {
		t.Fatalf("SupportedCommands = %+v, want [PlayState Play]", caps.SupportedCommands)
	}
}

func TestP14aSessionsCapabilitiesRejectsInvalidCommand(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	body := `{"PlayableMediaTypes":["Video"],"SupportedCommands":["PlayPause"],"SupportsMediaControl":true,"SupportsPersistentIdentifier":true}`
	rec := p14aCall(e, http.MethodPost, "/Sessions/Capabilities/Full", e.adminTok, body, e.h.handleSessionsCapabilitiesFullP14a)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid command status = %d body=%q, want 400", rec.Code, rec.Body.String())
	}
	var problem wireValidationProblem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode validation problem: %v", err)
	}
	if problem.Errors["capabilities"] == nil || problem.Errors["$[0]"] == nil {
		t.Fatalf("validation errors = %+v, want capabilities and $[0]", problem.Errors)
	}
	caps, err := e.st.GetSessionCapabilities(e.adminTok)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if caps != nil {
		t.Fatalf("invalid command persisted capabilities: %+v", caps)
	}
}

func TestP14aSessionsCapabilitiesCrossSessionDenied(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Viewer tries to update a different session id: now rejected with 400
	// (cross-session target lookup is not supported in this slice).
	path := "/Sessions/Capabilities?id=00000000000000000000000000000000&playableMediaTypes=Video"
	rec := p14aCall(e, http.MethodPost, path, e.viewerTo, "", e.h.handleSessionsCapabilitiesP14a)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-session capabilities = %d body=%q, want 400", rec.Code, rec.Body.String())
	}
}

func TestP14aSessionsCapabilitiesCrossSessionAdminRejected(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Admin also cannot update another session: the handler always writes to
	// the current token. Cross-session target lookup is not supported.
	path := "/Sessions/Capabilities?id=00000000000000000000000000000000&playableMediaTypes=Video"
	rec := p14aCall(e, http.MethodPost, path, e.adminTok, "", e.h.handleSessionsCapabilitiesP14a)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("admin cross-session capabilities = %d body=%q, want 400", rec.Code, rec.Body.String())
	}
}

func TestP14aSessionsViewing(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Create a test library and item in the store.
	libID := store.DeterministicID("library:Movies")
	if err := e.st.SyncLibraries([]store.Library{
		{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	itemID := store.DeterministicID("item:test-movie")
	if err := e.st.UpsertItem(&store.Item{
		ID:        itemID,
		LibraryID: libID,
		Kind:      "Movie",
		Name:      "Test Movie",
		RelPath:   "test.mp4",
		Container: "mp4",
	}); err != nil {
		t.Fatalf("upsert item: %v", err)
	}

	path := "/Sessions/Viewing?itemId=" + itemID
	rec := p14aCall(e, http.MethodPost, path, e.viewerTo, "", e.h.handleSessionsViewingP14a)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("viewing = %d body=%q", rec.Code, rec.Body.String())
	}

	viewing, err := e.st.GetSessionViewing(e.viewerTo)
	if err != nil {
		t.Fatalf("get viewing: %v", err)
	}
	if viewing != itemID {
		t.Fatalf("viewing = %q, want %q", viewing, itemID)
	}
}

func TestP14aSessionsViewingMissingItemID(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	rec := p14aCall(e, http.MethodPost, "/Sessions/Viewing", e.viewerTo, "", e.h.handleSessionsViewingP14a)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("viewing without itemId = %d, want 400", rec.Code)
	}
}

func TestP14aSessionsViewingUnknownItem(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	rec := p14aCall(e, http.MethodPost, "/Sessions/Viewing?itemId=nonexistent-item-id", e.viewerTo, "", e.h.handleSessionsViewingP14a)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("viewing unknown item = %d, want 404", rec.Code)
	}
}

func TestP14aSessionsViewingCrossSessionRejected(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Create a test library and item.
	libID := store.DeterministicID("library:Movies")
	if err := e.st.SyncLibraries([]store.Library{
		{ID: libID, Name: "Movies", CollectionType: "movies", Prefix: "Movies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}
	itemID := store.DeterministicID("item:test-movie")
	if err := e.st.UpsertItem(&store.Item{
		ID:        itemID,
		LibraryID: libID,
		Kind:      "Movie",
		Name:      "Test Movie",
		RelPath:   "test.mp4",
		Container: "mp4",
	}); err != nil {
		t.Fatalf("upsert item: %v", err)
	}

	// Viewer tries to update viewing for a different session: now rejected with 400.
	path := "/Sessions/Viewing?itemId=" + itemID + "&sessionId=00000000000000000000000000000000"
	rec := p14aCall(e, http.MethodPost, path, e.viewerTo, "", e.h.handleSessionsViewingP14a)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-session viewing = %d body=%q, want 400", rec.Code, rec.Body.String())
	}
}

func TestP14aListDevices(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	rec := p14aCall(e, http.MethodGet, "/Devices", e.adminTok, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices = %d body=%q", rec.Code, rec.Body.String())
	}
	result := p14aDecodeDeviceList(t, rec.Body.Bytes())
	if result.TotalRecordCount != len(result.Items) {
		t.Fatalf("TotalRecordCount=%d Items=%d", result.TotalRecordCount, len(result.Items))
	}
	if result.StartIndex != 0 {
		t.Fatalf("StartIndex = %d", result.StartIndex)
	}
	// Admin should see both admin and viewer devices.
	if len(result.Items) < 2 {
		t.Fatalf("expected at least 2 devices, got %d", len(result.Items))
	}
}

func TestP14aListDevicesSeparatesUsersSharingDeviceID(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := e.st.CreateSession(e.viewer.ID, "Test", "Test", "admin-device", "1.0", false, ""); err != nil {
		t.Fatalf("create shared-device session: %v", err)
	}

	rec := p14aCall(e, http.MethodGet, "/Devices", e.adminTok, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices = %d body=%q", rec.Code, rec.Body.String())
	}
	result := p14aDecodeDeviceList(t, rec.Body.Bytes())
	users := map[string]bool{}
	for _, item := range result.Items {
		if item.Id == "admin-device" {
			users[item.LastUserId] = true
		}
	}
	if len(users) != 2 || !users[e.admin.ID] || !users[e.viewer.ID] {
		t.Fatalf("shared device ID was merged across users: %+v", result.Items)
	}
}

func TestP14aListDevicesNonAdmin(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	rec := p14aCall(e, http.MethodGet, "/Devices", e.viewerTo, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
		t.Fatalf("GET /Devices non-admin = %d body=%q, want empty 403", rec.Code, rec.Body.String())
	}
}

func TestP14aDeviceRoutesNonAdminDenied(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	tests := []struct {
		name   string
		method string
		path   string
		body   string
		fn     func(http.ResponseWriter, *http.Request)
	}{
		{"info", http.MethodGet, "/Devices/Info?id=viewer-device", "", e.h.handleGetDeviceInfoP14a},
		{"options get", http.MethodGet, "/Devices/Options?id=viewer-device", "", e.h.handleGetDeviceOptionsP14a},
		{"options post", http.MethodPost, "/Devices/Options?id=viewer-device", `{"CustomName":"Denied"}`, e.h.handleUpdateDeviceOptionsP14a},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rec := p14aCall(e, test.method, test.path, e.viewerTo, test.body, test.fn)
			if rec.Code != http.StatusForbidden || rec.Body.Len() != 0 {
				t.Fatalf("%s %s = %d body=%q, want empty 403", test.method, test.path, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestP14aListDevicesUserIDFilterIgnored(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Official 10.10.7 ignores userId for admins: filtered and unfiltered
	// lists both contain every device.
	rec := p14aCall(e, http.MethodGet, "/Devices?userId="+e.viewer.ID, e.adminTok, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices?userId=viewer = %d", rec.Code)
	}
	result := p14aDecodeDeviceList(t, rec.Body.Bytes())
	foundAdmin, foundViewer := false, false
	for _, item := range result.Items {
		foundAdmin = foundAdmin || item.LastUserId == e.admin.ID
		foundViewer = foundViewer || item.LastUserId == e.viewer.ID
	}
	if !foundAdmin || !foundViewer {
		t.Fatalf("admin userId filter changed devices: admin=%v viewer=%v items=%+v", foundAdmin, foundViewer, result.Items)
	}

	// Non-admin Devices access is denied before query filtering.
	rec = p14aCall(e, http.MethodGet, "/Devices?userId="+e.admin.ID, e.viewerTo, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer filter by admin id = %d, want 403", rec.Code)
	}
}

func TestP14aGetDeviceInfo(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Get device list first to find a device id.
	rec := p14aCall(e, http.MethodGet, "/Devices", e.adminTok, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices = %d", rec.Code)
	}
	result := p14aDecodeDeviceList(t, rec.Body.Bytes())
	if len(result.Items) == 0 {
		t.Fatal("expected at least one device")
	}
	deviceID := result.Items[0].Id

	rec = p14aCall(e, http.MethodGet, "/Devices/Info?id="+deviceID, e.adminTok, "", e.h.handleGetDeviceInfoP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices/Info = %d body=%q", rec.Code, rec.Body.String())
	}
	info := p14aDecodeDeviceInfo(t, rec.Body.Bytes())
	if info.Id != deviceID {
		t.Fatalf("Id = %q, want %q", info.Id, deviceID)
	}
	// AccessToken must never be present.
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw: %v", err)
	}
	if _, has := raw["AccessToken"]; has {
		t.Fatal("AccessToken must not be exposed")
	}
}

func TestP14aGetDeviceInfoMissingID(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	rec := p14aCall(e, http.MethodGet, "/Devices/Info", e.adminTok, "", e.h.handleGetDeviceInfoP14a)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("GET /Devices/Info without id = %d, want 400", rec.Code)
	}
}

func TestP14aGetDeviceInfoNotFound(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	rec := p14aCall(e, http.MethodGet, "/Devices/Info?id=nonexistent-device", e.adminTok, "", e.h.handleGetDeviceInfoP14a)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /Devices/Info unknown = %d, want 404", rec.Code)
	}
}

func TestP14aGetDeviceOptionsNotFound(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	rec := p14aCall(e, http.MethodGet, "/Devices/Options?id=nonexistent-device", e.adminTok, "", e.h.handleGetDeviceOptionsP14a)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /Devices/Options unknown = %d, want 404", rec.Code)
	}
	var problem struct {
		Title  string `json:"title"`
		Status int    `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("GET /Devices/Options 404 is not ProblemDetails: %v body=%q", err, rec.Body.String())
	}
	if problem.Title != "Not Found" || problem.Status != http.StatusNotFound {
		t.Fatalf("GET /Devices/Options problem = %+v", problem)
	}
}

func TestP14aUpdateDeviceOptions(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Get the viewer's device id.
	rec := p14aCall(e, http.MethodGet, "/Devices?userId="+e.viewer.ID, e.adminTok, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices = %d", rec.Code)
	}
	result := p14aDecodeDeviceList(t, rec.Body.Bytes())
	if len(result.Items) == 0 {
		t.Fatal("expected at least one device")
	}
	deviceID := result.Items[0].Id

	// Update custom name.
	body := `{"CustomName":"My Living Room TV"}`
	rec = p14aCall(e, http.MethodPost, "/Devices/Options?id="+deviceID, e.adminTok, body, e.h.handleUpdateDeviceOptionsP14a)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /Devices/Options = %d body=%q", rec.Code, rec.Body.String())
	}

	// Verify via GET /Devices/Options.
	rec = p14aCall(e, http.MethodGet, "/Devices/Options?id="+deviceID, e.adminTok, "", e.h.handleGetDeviceOptionsP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices/Options = %d body=%q", rec.Code, rec.Body.String())
	}
	var opts DeviceOptionsDto
	if err := json.Unmarshal(rec.Body.Bytes(), &opts); err != nil {
		t.Fatalf("decode options: %v", err)
	}
	if opts.CustomName != "My Living Room TV" {
		t.Fatalf("CustomName = %q", opts.CustomName)
	}
	if opts.DeviceId != deviceID {
		t.Fatalf("DeviceId = %q, want %q", opts.DeviceId, deviceID)
	}

	// Verify the custom name appears in the device list.
	rec = p14aCall(e, http.MethodGet, "/Devices?userId="+e.viewer.ID, e.adminTok, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices = %d", rec.Code)
	}
	result = p14aDecodeDeviceList(t, rec.Body.Bytes())
	for _, item := range result.Items {
		if item.Id == deviceID && item.CustomName != "My Living Room TV" {
			t.Fatalf("CustomName in list = %q", item.CustomName)
		}
	}
}

func TestP14aUpdateDeviceOptionsCrossUserDenied(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Get admin's device id.
	rec := p14aCall(e, http.MethodGet, "/Devices", e.adminTok, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices = %d", rec.Code)
	}
	result := p14aDecodeDeviceList(t, rec.Body.Bytes())
	var adminDeviceID string
	for _, item := range result.Items {
		if item.LastUserId == e.admin.ID {
			adminDeviceID = item.Id
			break
		}
	}
	if adminDeviceID == "" {
		t.Fatal("admin device not found")
	}

	// Viewer tries to update admin's device options.
	body := `{"CustomName":"Hacked"}`
	rec = p14aCall(e, http.MethodPost, "/Devices/Options?id="+adminDeviceID, e.viewerTo, body, e.h.handleUpdateDeviceOptionsP14a)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-user options update = %d body=%q, want 403", rec.Code, rec.Body.String())
	}
}

func TestP14aUpdateDeviceOptionsAdminCanUpdateAny(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Get viewer's device id.
	rec := p14aCall(e, http.MethodGet, "/Devices?userId="+e.viewer.ID, e.adminTok, "", e.h.handleListDevicesP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices = %d", rec.Code)
	}
	result := p14aDecodeDeviceList(t, rec.Body.Bytes())
	if len(result.Items) == 0 {
		t.Fatal("expected at least one device")
	}
	deviceID := result.Items[0].Id

	// Admin updates viewer's device options.
	body := `{"CustomName":"Admin Set Name"}`
	rec = p14aCall(e, http.MethodPost, "/Devices/Options?id="+deviceID, e.adminTok, body, e.h.handleUpdateDeviceOptionsP14a)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin update options = %d body=%q", rec.Code, rec.Body.String())
	}

	// Verify.
	rec = p14aCall(e, http.MethodGet, "/Devices/Options?id="+deviceID, e.adminTok, "", e.h.handleGetDeviceOptionsP14a)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /Devices/Options = %d", rec.Code)
	}
	var opts DeviceOptionsDto
	if err := json.Unmarshal(rec.Body.Bytes(), &opts); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if opts.CustomName != "Admin Set Name" {
		t.Fatalf("CustomName = %q", opts.CustomName)
	}
}

func TestP14aUpdateDeviceOptionsUnknownDevice(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	body := `{"CustomName":"Test"}`
	rec := p14aCall(e, http.MethodPost, "/Devices/Options?id=nonexistent-device", e.adminTok, body, e.h.handleUpdateDeviceOptionsP14a)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("update unknown device = %d, want 404", rec.Code)
	}
}

func TestP14aUpdateDeviceOptionsMissingID(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	body := `{"CustomName":"Test"}`
	rec := p14aCall(e, http.MethodPost, "/Devices/Options", e.adminTok, body, e.h.handleUpdateDeviceOptionsP14a)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("update without id = %d, want 400", rec.Code)
	}
}

func TestP14aCapabilitiesPayloadBound(t *testing.T) {
	t.Parallel()
	e := newAuthzEnv(t)
	if err := e.st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	// Build a body that passes the 8 KiB request limit but whose marshaled
	// capabilities JSON exceeds the 4 KiB storage cap.
	// ~200 elements x ~22 bytes each = ~4400 bytes raw, ~4400 bytes marshaled.
	bigList := make([]string, 200)
	for i := range bigList {
		bigList[i] = strings.Repeat("x", 20)
	}
	bodyMap := map[string]any{
		"PlayableMediaTypes": bigList,
	}
	raw, _ := json.Marshal(bodyMap)
	rec := p14aCall(e, http.MethodPost, "/Sessions/Capabilities/Full", e.viewerTo, string(raw), e.h.handleSessionsCapabilitiesFullP14a)
	// The store rejects oversized payloads with ErrPayloadTooLarge; the handler
	// maps this to a 400 validation problem with a specific body.
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized payload = %d, want 400; body=%q", rec.Code, rec.Body.String())
	}
	var problem wireValidationProblem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode validation problem: %v; body=%q", err, rec.Body.String())
	}
	if problem.Status != http.StatusBadRequest {
		t.Fatalf("problem.Status = %d, want 400", problem.Status)
	}
	if _, ok := problem.Errors["capabilities"]; !ok {
		t.Fatalf("expected 'capabilities' error field, got %+v", problem.Errors)
	}
}
