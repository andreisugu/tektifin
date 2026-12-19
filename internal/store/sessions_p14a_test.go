package store

import (
	"strings"
	"testing"
)

func openP14aTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

func TestP14aMigrateIdempotent(t *testing.T) {
	st := openP14aTestStore(t)
	// Second call must be a no-op.
	if err := st.MigrateSessionsP14a(); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

func TestP14aSessionCapabilitiesRoundTrip(t *testing.T) {
	st := openP14aTestStore(t)
	user, err := st.CreateUser("testuser", "pass", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	sess, err := st.CreateSession(user.ID, "TestApp", "TestDevice", "dev-1", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	token := sess.Token
	caps := &SessionCapabilities{
		PlayableMediaTypes:           []string{"Video", "Audio"},
		SupportedCommands:            []string{"MoveUp", "Select", "Back"},
		SupportsMediaControl:         true,
		SupportsPersistentIdentifier: true,
		IconUrl:                      "/icon.png",
	}
	if err := st.SetSessionCapabilities(token, caps); err != nil {
		t.Fatalf("set caps: %v", err)
	}
	got, err := st.GetSessionCapabilities(token)
	if err != nil {
		t.Fatalf("get caps: %v", err)
	}
	if got == nil {
		t.Fatal("expected caps, got nil")
	}
	if len(got.PlayableMediaTypes) != 2 || got.PlayableMediaTypes[0] != "Video" {
		t.Fatalf("PlayableMediaTypes = %+v", got.PlayableMediaTypes)
	}
	if len(got.SupportedCommands) != 3 || got.SupportedCommands[0] != "MoveUp" {
		t.Fatalf("SupportedCommands = %+v", got.SupportedCommands)
	}
	if !got.SupportsMediaControl || !got.SupportsPersistentIdentifier {
		t.Fatalf("bools = %+v", got)
	}
	if got.IconUrl != "/icon.png" {
		t.Fatalf("IconUrl = %q", got.IconUrl)
	}
}

func TestP14aSessionCapabilitiesOversizedRejected(t *testing.T) {
	st := openP14aTestStore(t)
	token := "test-token-oversized"
	// Build a payload larger than 4 KiB.
	big := make([]string, 500)
	for i := range big {
		big[i] = strings.Repeat("x", 20)
	}
	caps := &SessionCapabilities{
		PlayableMediaTypes: big,
		SupportedCommands:  big,
	}
	if err := st.SetSessionCapabilities(token, caps); err != errPayloadTooLarge {
		t.Fatalf("expected errPayloadTooLarge, got %v", err)
	}
	// Nothing should be stored.
	got, err := st.GetSessionCapabilities(token)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got != nil {
		t.Fatal("oversized payload should not be stored")
	}
}

func TestP14aSessionCapabilitiesDelete(t *testing.T) {
	st := openP14aTestStore(t)
	user, err := st.CreateUser("testuser", "pass", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	sess, err := st.CreateSession(user.ID, "TestApp", "TestDevice", "dev-del", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	token := sess.Token
	caps := &SessionCapabilities{PlayableMediaTypes: []string{"Video"}}
	if err := st.SetSessionCapabilities(token, caps); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := st.DeleteSessionCapabilities(token); err != nil {
		t.Fatalf("delete: %v", err)
	}
	got, err := st.GetSessionCapabilities(token)
	if err != nil {
		t.Fatalf("get after delete: %v", err)
	}
	if got != nil {
		t.Fatal("expected nil after delete")
	}
}

func TestP14aDeviceCustomNameRoundTrip(t *testing.T) {
	st := openP14aTestStore(t)
	deviceID := "device-abc123"
	if err := st.SetDeviceCustomName(deviceID, "Living Room TV"); err != nil {
		t.Fatalf("set custom name: %v", err)
	}
	name, err := st.GetDeviceCustomName(deviceID)
	if err != nil {
		t.Fatalf("get custom name: %v", err)
	}
	if name != "Living Room TV" {
		t.Fatalf("custom name = %q", name)
	}
	opts, err := st.GetDeviceOptions(deviceID)
	if err != nil {
		t.Fatalf("get options: %v", err)
	}
	if opts == nil || opts.CustomName != "Living Room TV" || opts.DeviceID != deviceID {
		t.Fatalf("options = %+v", opts)
	}
}

func TestP14aDeviceCustomNameEmptyDeviceID(t *testing.T) {
	st := openP14aTestStore(t)
	if err := st.SetDeviceCustomName("", "Name"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestP14aDeviceOptionsCapPruning(t *testing.T) {
	st := openP14aTestStore(t)
	// Write more than the cap to trigger pruning.
	for i := 0; i < maxDeviceOptionRows+10; i++ {
		id := "device-" + string(rune('a'+i%26)) + string(rune('0'+i%10))
		if err := st.SetDeviceCustomName(id, "Device "+id); err != nil {
			t.Fatalf("set %d: %v", i, err)
		}
	}
	var count int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM device_options_p14a`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count > maxDeviceOptionRows {
		t.Fatalf("row count %d exceeds cap %d", count, maxDeviceOptionRows)
	}
}

func TestP14aSessionViewingRoundTrip(t *testing.T) {
	st := openP14aTestStore(t)
	user, err := st.CreateUser("testuser", "pass", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	sess, err := st.CreateSession(user.ID, "TestApp", "TestDevice", "dev-view", "1.0", false, "")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	token := sess.Token
	itemID := "0123456789abcdef0123456789abcdef"
	if err := st.SetSessionViewing(token, itemID); err != nil {
		t.Fatalf("set viewing: %v", err)
	}
	got, err := st.GetSessionViewing(token)
	if err != nil {
		t.Fatalf("get viewing: %v", err)
	}
	if got != itemID {
		t.Fatalf("viewing = %q, want %q", got, itemID)
	}
	// Clear.
	if err := st.SetSessionViewing(token, ""); err != nil {
		t.Fatalf("clear viewing: %v", err)
	}
	got, err = st.GetSessionViewing(token)
	if err != nil {
		t.Fatalf("get after clear: %v", err)
	}
	if got != "" {
		t.Fatalf("viewing after clear = %q", got)
	}
}

func TestP14aListDevicesP14a(t *testing.T) {
	st := openP14aTestStore(t)
	// Create users and sessions.
	admin, err := st.CreateUser("admin", "pass", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	viewer, err := st.CreateUser("viewer", "pass", false, "auto")
	if err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	adminSess, err := st.CreateSession(admin.ID, "TestApp", "TestDevice", "dev-admin", "1.0", false, "")
	if err != nil {
		t.Fatalf("admin session: %v", err)
	}
	_, err = st.CreateSession(viewer.ID, "ViewerApp", "ViewerDevice", "dev-viewer", "2.0", false, "")
	if err != nil {
		t.Fatalf("viewer session: %v", err)
	}

	// Set custom name for admin's device.
	if err := st.SetDeviceCustomName("dev-admin", "Admin TV"); err != nil {
		t.Fatalf("set custom name: %v", err)
	}
	// Set capabilities for admin's session.
	caps := &SessionCapabilities{
		PlayableMediaTypes:   []string{"Video"},
		SupportedCommands:    []string{"Play", "Pause"},
		SupportsMediaControl: true,
	}
	if err := st.SetSessionCapabilities(adminSess.Token, caps); err != nil {
		t.Fatalf("set caps: %v", err)
	}

	// Admin sees all devices (empty userID).
	devices, err := st.ListDevicesP14a("", true)
	if err != nil {
		t.Fatalf("list devices (admin): %v", err)
	}
	if len(devices) != 2 {
		t.Fatalf("admin device count = %d, want 2", len(devices))
	}
	// Find the admin device.
	var foundAdmin bool
	for _, d := range devices {
		if d.DeviceID == "dev-admin" {
			foundAdmin = true
			if d.CustomName != "Admin TV" {
				t.Fatalf("admin CustomName = %q", d.CustomName)
			}
			if d.Capabilities == nil {
				t.Fatal("admin Capabilities = nil")
			}
			if !d.Capabilities.SupportsMediaControl {
				t.Fatal("admin SupportsMediaControl = false")
			}
			if d.Name != "TestDevice" || d.AppName != "TestApp" {
				t.Fatalf("admin Name/AppName = %q/%q", d.Name, d.AppName)
			}
		}
	}
	if !foundAdmin {
		t.Fatal("admin device not found")
	}

	// Viewer sees only their own device.
	viewerDevices, err := st.ListDevicesP14a(viewer.ID, false)
	if err != nil {
		t.Fatalf("list devices (viewer): %v", err)
	}
	if len(viewerDevices) != 1 {
		t.Fatalf("viewer device count = %d, want 1", len(viewerDevices))
	}
	if viewerDevices[0].DeviceID != "dev-viewer" {
		t.Fatalf("viewer device = %q", viewerDevices[0].DeviceID)
	}
}

func TestP14aGetDeviceInfoP14a(t *testing.T) {
	st := openP14aTestStore(t)
	admin, err := st.CreateUser("admin", "pass", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sess, err := st.CreateSession(admin.ID, "TestApp", "TestDevice", "dev-info", "1.0", false, "")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if err := st.SetDeviceCustomName("dev-info", "My TV"); err != nil {
		t.Fatalf("set custom name: %v", err)
	}
	caps := &SessionCapabilities{PlayableMediaTypes: []string{"Video"}}
	if err := st.SetSessionCapabilities(sess.Token, caps); err != nil {
		t.Fatalf("set caps: %v", err)
	}

	di, err := st.GetDeviceInfoP14a("dev-info")
	if err != nil {
		t.Fatalf("get device info: %v", err)
	}
	if di == nil {
		t.Fatal("expected device info, got nil")
	}
	if di.DeviceID != "dev-info" || di.Name != "TestDevice" || di.AppName != "TestApp" {
		t.Fatalf("device info = %+v", di)
	}
	if di.CustomName != "My TV" {
		t.Fatalf("CustomName = %q", di.CustomName)
	}
	if di.Capabilities == nil || len(di.Capabilities.PlayableMediaTypes) != 1 {
		t.Fatalf("Capabilities = %+v", di.Capabilities)
	}

	// Unknown device.
	_, err = st.GetDeviceInfoP14a("nonexistent")
	if err != ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestP14aGetDeviceInfoP14aTokenPrefixFallback(t *testing.T) {
	st := openP14aTestStore(t)
	admin, err := st.CreateUser("admin", "pass", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	// Create a session with an empty device_id.
	sess, err := st.CreateSession(admin.ID, "TestApp", "TestDevice", "", "1.0", false, "")
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	// Set capabilities for this session.
	caps := &SessionCapabilities{PlayableMediaTypes: []string{"Video"}}
	if err := st.SetSessionCapabilities(sess.Token, caps); err != nil {
		t.Fatalf("set caps: %v", err)
	}

	// The device ID for an empty-device-id session is the first 16 chars of the token.
	prefixID := sess.Token[:16]
	di, err := st.GetDeviceInfoP14a(prefixID)
	if err != nil {
		t.Fatalf("get device info by token prefix: %v", err)
	}
	if di == nil {
		t.Fatal("expected device info, got nil")
	}
	if di.DeviceID != prefixID {
		t.Fatalf("DeviceID = %q, want %q", di.DeviceID, prefixID)
	}
	if di.Name != "TestDevice" || di.AppName != "TestApp" {
		t.Fatalf("Name/AppName = %q/%q", di.Name, di.AppName)
	}
	if di.Capabilities == nil {
		t.Fatal("Capabilities = nil, expected capabilities from the session")
	}
}

func TestP14aCascadeDeleteOnSessionDelete(t *testing.T) {
	st := openP14aTestStore(t)
	admin, err := st.CreateUser("admin", "pass", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	sess, err := st.CreateSession(admin.ID, "TestApp", "TestDevice", "dev-cascade", "1.0", false, "")
	if err != nil {
		t.Fatalf("session: %v", err)
	}

	// Set capabilities and viewing for this session.
	caps := &SessionCapabilities{PlayableMediaTypes: []string{"Video"}}
	if err := st.SetSessionCapabilities(sess.Token, caps); err != nil {
		t.Fatalf("set caps: %v", err)
	}
	// Use a normalized (32-char hex) item ID since SetSessionViewing normalizes.
	itemID := "0123456789abcdef0123456789abcdef"
	if err := st.SetSessionViewing(sess.Token, itemID); err != nil {
		t.Fatalf("set viewing: %v", err)
	}

	// Verify they exist.
	gotCaps, err := st.GetSessionCapabilities(sess.Token)
	if err != nil || gotCaps == nil {
		t.Fatalf("caps before delete: %v, %+v", err, gotCaps)
	}
	gotViewing, err := st.GetSessionViewing(sess.Token)
	if err != nil || gotViewing != itemID {
		t.Fatalf("viewing before delete: %v, %q", err, gotViewing)
	}

	// Delete the session. With the FK ON DELETE CASCADE, the p14a rows should
	// be removed automatically. For :memory: databases the FK is enforced.
	if err := st.DeleteSession(sess.Token); err != nil {
		t.Fatalf("delete session: %v", err)
	}

	// Verify capabilities and viewing are gone.
	gotCaps, err = st.GetSessionCapabilities(sess.Token)
	if err != nil {
		t.Fatalf("get caps after delete: %v", err)
	}
	if gotCaps != nil {
		t.Fatal("capabilities should be nil after session delete (cascade)")
	}
	gotViewing, err = st.GetSessionViewing(sess.Token)
	if err != nil {
		t.Fatalf("get viewing after delete: %v", err)
	}
	if gotViewing != "" {
		t.Fatalf("viewing after delete = %q, want empty", gotViewing)
	}
}
