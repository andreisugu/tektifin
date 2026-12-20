package store

import (
	"strings"
	"testing"
)

// boolAddr returns a pointer to a bool literal for tri-state fixtures.
func boolAddr(v bool) *bool { return &v }

// libraryIDFixture returns a realistic normalized library ID (32 lowercase hex).
func libraryIDFixture(seed string) string { return DeterministicID("library:" + seed) }

// TestCanAccessLibraryTriState proves the explicit folder-access tri-state:
// all folders, an explicit nonempty allowlist, and explicit deny-all, plus the
// legacy (never-recorded) fallback that keeps empty-means-all.
func TestCanAccessLibraryTriState(t *testing.T) {
	libA := libraryIDFixture("A")
	libB := libraryIDFixture("B")

	cases := []struct {
		name      string
		flag      *bool // Policy.EnableAllFolders; nil = legacy
		libs      []string
		wantA     bool
		wantB     bool
		wantEmpty bool // CanAccessLibrary("") edge
	}{
		{name: "legacy empty means all", flag: nil, libs: []string{}, wantA: true, wantB: true},
		{name: "legacy allowlist", flag: nil, libs: []string{libA}, wantA: true, wantB: false},
		{name: "explicit all", flag: boolAddr(true), libs: []string{}, wantA: true, wantB: true},
		{name: "explicit all ignores stale list", flag: boolAddr(true), libs: []string{libA}, wantA: true, wantB: true},
		{name: "explicit allowlist", flag: boolAddr(false), libs: []string{libA}, wantA: true, wantB: false},
		{name: "explicit deny-all", flag: boolAddr(false), libs: []string{}, wantA: false, wantB: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := &User{EnabledLibraries: tc.libs}
			u.Policy.EnableAllFolders = tc.flag
			if got := u.CanAccessLibrary(libA); got != tc.wantA {
				t.Errorf("CanAccessLibrary(A) = %v, want %v", got, tc.wantA)
			}
			if got := u.CanAccessLibrary(libB); got != tc.wantB {
				t.Errorf("CanAccessLibrary(B) = %v, want %v", got, tc.wantB)
			}
		})
	}

	// A nil user keeps the historical allow-all behavior.
	var nilUser *User
	if !nilUser.CanAccessLibrary(libA) {
		t.Error("nil user CanAccessLibrary = false, want true")
	}
}

// TestEffectiveLibraryIDsTriState proves the query-filter helper yields a filter
// that existing len(filter)>0 SQL paths interpret correctly for each state,
// including a no-match filter for explicit deny-all.
func TestEffectiveLibraryIDsTriState(t *testing.T) {
	libA := libraryIDFixture("A")

	// Legacy empty: no filter (all).
	legacy := &User{EnabledLibraries: []string{}}
	if got := legacy.EffectiveLibraryIDs(); len(got) != 0 {
		t.Errorf("legacy empty EffectiveLibraryIDs = %v, want empty", got)
	}

	// Explicit all: no filter (all).
	all := &User{EnabledLibraries: []string{}}
	all.Policy.EnableAllFolders = boolAddr(true)
	if got := all.EffectiveLibraryIDs(); len(got) != 0 {
		t.Errorf("explicit all EffectiveLibraryIDs = %v, want empty", got)
	}

	// Explicit allowlist: the list itself.
	allow := &User{EnabledLibraries: []string{libA}}
	allow.Policy.EnableAllFolders = boolAddr(false)
	gotAllow := allow.EffectiveLibraryIDs()
	if len(gotAllow) != 1 || NormalizeID(gotAllow[0]) != NormalizeID(libA) {
		t.Errorf("explicit allowlist EffectiveLibraryIDs = %v, want [%s]", gotAllow, libA)
	}

	// Explicit deny-all: a single no-match sentinel so len>0 filters restrict to
	// zero rows instead of treating empty as "all".
	deny := &User{EnabledLibraries: []string{}}
	deny.Policy.EnableAllFolders = boolAddr(false)
	gotDeny := deny.EffectiveLibraryIDs()
	if len(gotDeny) != 1 || gotDeny[0] != DenyAllLibrariesID {
		t.Fatalf("explicit deny-all EffectiveLibraryIDs = %v, want [%s]", gotDeny, DenyAllLibrariesID)
	}
	// The sentinel must never collide with a real normalized library ID.
	if normalized := NormalizeID(DenyAllLibrariesID); normalized == NormalizeID(libA) || len(normalized) == 32 {
		t.Errorf("sentinel normalizes to %q, must not look like a real library ID", normalized)
	}
	// Deny-all filter must not grant access to any real library via CanAccessLibrary.
	if deny.CanAccessLibrary(libA) {
		t.Error("deny-all CanAccessLibrary(A) = true, want false")
	}
}

// TestPolicyPersistenceRoundTripTriState proves the explicit folder mode
// survives persistence + hydration for all three states, that legacy rows stay
// legacy (no key written), and that the deny-all sentinel is never persisted.
func TestPolicyPersistenceRoundTripTriState(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	libA := libraryIDFixture("A")

	newUser := func(name string) *User {
		u, err := st.CreateUser(name, "pass-"+name, false, "auto")
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return u
	}

	// readRawColumn returns the persisted enabled_libraries_json verbatim.
	readRawColumn := func(userID string) string {
		var raw string
		if err := st.db.QueryRow(`SELECT enabled_libraries_json FROM users WHERE id = ?`, NormalizeID(userID)).Scan(&raw); err != nil {
			t.Fatalf("read column: %v", err)
		}
		return raw
	}
	readPolicyJSON := func(userID string) string {
		var raw string
		if err := st.db.QueryRow(`SELECT policy_json FROM users WHERE id = ?`, NormalizeID(userID)).Scan(&raw); err != nil {
			t.Fatalf("read policy_json: %v", err)
		}
		return raw
	}

	t.Run("explicit deny-all persists and hydrates", func(t *testing.T) {
		u := newUser("denyall")
		vals := UserPolicyValues{
			IsAdministrator: false, IsHidden: true, IsDisabled: false, EnableRemoteAccess: true,
			EnabledLibraries: []string{}, MaxParentalRating: 0,
			AccessSchedules: []AccessSchedule{}, Extras: u.Policy,
		}
		falseFlag := false
		vals.Extras.EnableAllFolders = &falseFlag
		if err := st.UpdateUserPolicyValues(u.ID, vals); err != nil {
			t.Fatalf("update: %v", err)
		}
		got, err := st.GetUserByID(u.ID)
		if err != nil {
			t.Fatalf("reload: %v", err)
		}
		if got.Policy.EnableAllFolders == nil || *got.Policy.EnableAllFolders {
			t.Fatalf("hydrated EnableAllFolders = %v, want explicit false", got.Policy.EnableAllFolders)
		}
		if len(got.EnabledLibraries) != 0 {
			t.Fatalf("hydrated EnabledLibraries = %v, want empty (deny-all)", got.EnabledLibraries)
		}
		if got.CanAccessLibrary(libA) {
			t.Error("deny-all user CanAccessLibrary(A) = true, want false")
		}
		if raw := readRawColumn(u.ID); strings.Contains(raw, DenyAllLibrariesID) {
			t.Errorf("sentinel leaked into enabled_libraries_json: %s", raw)
		}
		if pj := readPolicyJSON(u.ID); !strings.Contains(pj, `"EnableAllFolders":false`) {
			t.Errorf("policy_json missing explicit false: %s", pj)
		}
	})

	t.Run("explicit all persists and hydrates", func(t *testing.T) {
		u := newUser("allfolders")
		vals := UserPolicyValues{
			EnabledLibraries: []string{}, AccessSchedules: []AccessSchedule{}, Extras: u.Policy,
		}
		trueFlag := true
		vals.Extras.EnableAllFolders = &trueFlag
		if err := st.UpdateUserPolicyValues(u.ID, vals); err != nil {
			t.Fatalf("update: %v", err)
		}
		got, _ := st.GetUserByID(u.ID)
		if got.Policy.EnableAllFolders == nil || !*got.Policy.EnableAllFolders {
			t.Fatalf("hydrated EnableAllFolders = %v, want explicit true", got.Policy.EnableAllFolders)
		}
		if !got.CanAccessLibrary(libA) {
			t.Error("explicit-all user CanAccessLibrary(A) = false, want true")
		}
	})

	t.Run("explicit allowlist persists and hydrates", func(t *testing.T) {
		u := newUser("allowlist")
		vals := UserPolicyValues{
			EnabledLibraries: []string{libA}, AccessSchedules: []AccessSchedule{}, Extras: u.Policy,
		}
		falseFlag := false
		vals.Extras.EnableAllFolders = &falseFlag
		if err := st.UpdateUserPolicyValues(u.ID, vals); err != nil {
			t.Fatalf("update: %v", err)
		}
		got, _ := st.GetUserByID(u.ID)
		if got.Policy.EnableAllFolders == nil || *got.Policy.EnableAllFolders {
			t.Fatalf("hydrated EnableAllFolders = %v, want explicit false", got.Policy.EnableAllFolders)
		}
		if len(got.EnabledLibraries) != 1 || NormalizeID(got.EnabledLibraries[0]) != NormalizeID(libA) {
			t.Fatalf("hydrated EnabledLibraries = %v, want [%s]", got.EnabledLibraries, libA)
		}
		if !got.CanAccessLibrary(libA) || got.CanAccessLibrary(libraryIDFixture("B")) {
			t.Error("allowlist membership not enforced after reload")
		}
	})

	t.Run("legacy user stays legacy with no key written", func(t *testing.T) {
		u := newUser("legacyuser")
		// New users are created with the default extras; the flag must be absent.
		got, _ := st.GetUserByID(u.ID)
		if got.Policy.EnableAllFolders != nil {
			t.Fatalf("new user EnableAllFolders = %v, want nil (legacy)", *got.Policy.EnableAllFolders)
		}
		if !got.CanAccessLibrary(libA) {
			t.Error("legacy empty user CanAccessLibrary(A) = false, want true (empty means all)")
		}
		// A policy update that does not touch folders must not introduce the key.
		vals := UserPolicyValues{
			EnabledLibraries: []string{}, AccessSchedules: []AccessSchedule{}, Extras: got.Policy,
			MaxParentalRating: 5,
		}
		if err := st.UpdateUserPolicyValues(u.ID, vals); err != nil {
			t.Fatalf("update: %v", err)
		}
		if pj := readPolicyJSON(u.ID); strings.Contains(pj, "EnableAllFolders") {
			t.Errorf("legacy policy_json unexpectedly gained EnableAllFolders: %s", pj)
		}
		got2, _ := st.GetUserByID(u.ID)
		if got2.Policy.EnableAllFolders != nil {
			t.Error("legacy user gained an explicit flag after unrelated policy update")
		}
		if !got2.CanAccessLibrary(libA) {
			t.Error("legacy user lost empty-means-all after unrelated policy update")
		}
	})
}
