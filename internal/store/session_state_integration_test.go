package store

import "testing"

func newSessionStateIntegrationStore(t *testing.T) (*Store, *User) {
	t.Helper()
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	u, err := st.CreateUser("admin", "password", true, "auto")
	if err != nil {
		t.Fatal(err)
	}
	return st, u
}

func setSessionStateIntegrationState(t *testing.T, st *Store, token string) {
	t.Helper()
	if err := st.SetSessionCapabilities(token, &SessionCapabilities{PlayableMediaTypes: []string{"Video"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionViewing(token, DeterministicID("movie:state")); err != nil {
		t.Fatal(err)
	}
}

func requireSessionStateIntegrationCleared(t *testing.T, st *Store, token string) {
	t.Helper()
	caps, err := st.GetSessionCapabilities(token)
	if err != nil {
		t.Fatal(err)
	}
	if caps != nil {
		t.Fatalf("capabilities remain: %+v", caps)
	}
	itemID, err := st.GetSessionViewing(token)
	if err != nil {
		t.Fatal(err)
	}
	if itemID != "" {
		t.Fatalf("viewing state remains for %s", itemID)
	}
}

func TestSessionStateCleanupOnDelete(t *testing.T) {
	st, u := newSessionStateIntegrationStore(t)
	sess, err := st.CreateSession(u.ID, "Client", "Device", "device-delete", "1", false, "")
	if err != nil {
		t.Fatal(err)
	}
	setSessionStateIntegrationState(t, st, sess.Token)
	if err := st.DeleteSession(sess.Token); err != nil {
		t.Fatal(err)
	}
	requireSessionStateIntegrationCleared(t, st, sess.Token)
}

func TestSessionStateCleanupOnDeviceDelete(t *testing.T) {
	st, u := newSessionStateIntegrationStore(t)
	sess, err := st.CreateSession(u.ID, "Client", "Device", "device-delete", "1", false, "")
	if err != nil {
		t.Fatal(err)
	}
	setSessionStateIntegrationState(t, st, sess.Token)
	if err := st.DeleteDevice(sess.DeviceID, u.ID, false); err != nil {
		t.Fatal(err)
	}
	requireSessionStateIntegrationCleared(t, st, sess.Token)
}

func TestSessionStateCleanupOnPrune(t *testing.T) {
	st, u := newSessionStateIntegrationStore(t)
	sess, err := st.CreateSession(u.ID, "Client", "Device", "device-prune", "1", false, "")
	if err != nil {
		t.Fatal(err)
	}
	setSessionStateIntegrationState(t, st, sess.Token)
	if _, err := st.db.Exec(`UPDATE sessions SET last_seen_at = ? WHERE token = ?`, nowUnix()-7200, sess.Token); err != nil {
		t.Fatal(err)
	}
	if removed, err := st.PruneStaleSessions(3600); err != nil || removed != 1 {
		t.Fatalf("prune = %d, %v", removed, err)
	}
	requireSessionStateIntegrationCleared(t, st, sess.Token)
}
