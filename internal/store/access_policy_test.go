package store

import (
	"math"
	"testing"
	"time"
)

func TestAccessScheduleEvaluation(t *testing.T) {
	saturday10 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.Local)
	saturday21 := time.Date(2026, 12, 19, 21, 0, 0, 0, time.Local)
	sunday10 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.Local)
	monday10 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.Local)
	if saturday10.Weekday() != time.Saturday || sunday10.Weekday() != time.Sunday || monday10.Weekday() != time.Monday {
		t.Fatalf("unexpected test weekdays: %v %v %v", saturday10.Weekday(), sunday10.Weekday(), monday10.Weekday())
	}
	cases := []struct {
		name      string
		schedules []AccessSchedule
		now       time.Time
		want      bool
	}{
		{"no schedules always allowed", nil, saturday21, true},
		{"everyday inside", []AccessSchedule{{DayOfWeek: "Everyday", StartHour: 8, EndHour: 20}}, saturday10, true},
		{"everyday outside", []AccessSchedule{{DayOfWeek: "Everyday", StartHour: 8, EndHour: 20}}, saturday21, false},
		{"start boundary inclusive", []AccessSchedule{{DayOfWeek: "Saturday", StartHour: 8, EndHour: 20}}, time.Date(2026, 12, 19, 8, 0, 0, 0, time.Local), true},
		{"end boundary inclusive", []AccessSchedule{{DayOfWeek: "Saturday", StartHour: 8, EndHour: 20}}, time.Date(2026, 12, 19, 20, 0, 0, 0, time.Local), true},
		{"after end boundary", []AccessSchedule{{DayOfWeek: "Saturday", StartHour: 8, EndHour: 20}}, time.Date(2026, 12, 19, 20, 0, 0, 1, time.Local), false},
		{"weekday rejects saturday", []AccessSchedule{{DayOfWeek: "Weekday", StartHour: 8, EndHour: 20}}, saturday10, false},
		{"weekday accepts monday", []AccessSchedule{{DayOfWeek: "Weekday", StartHour: 8, EndHour: 20}}, monday10, true},
		{"weekend accepts saturday", []AccessSchedule{{DayOfWeek: "Weekend", StartHour: 8, EndHour: 20}}, saturday10, true},
		{"weekend accepts sunday", []AccessSchedule{{DayOfWeek: "Weekend", StartHour: 8, EndHour: 20}}, sunday10, true},
		{"weekend rejects monday", []AccessSchedule{{DayOfWeek: "Weekend", StartHour: 8, EndHour: 20}}, monday10, false},
		{"specific day matches", []AccessSchedule{{DayOfWeek: "Saturday", StartHour: 8, EndHour: 20}}, saturday10, true},
		{"specific day mismatches", []AccessSchedule{{DayOfWeek: "Sunday", StartHour: 8, EndHour: 20}}, saturday10, false},
		{"any matching schedule allows", []AccessSchedule{{DayOfWeek: "Sunday", StartHour: 0, EndHour: 23}, {DayOfWeek: "Saturday", StartHour: 9, EndHour: 11}}, saturday10, true},
		{"invalid day never matches", []AccessSchedule{{DayOfWeek: "Funday", StartHour: 0, EndHour: 24}}, saturday10, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := &User{AccessSchedules: tc.schedules}
			if got := u.IsParentalScheduleAllowed(tc.now); got != tc.want {
				t.Fatalf("IsParentalScheduleAllowed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestValidateAccessSchedules(t *testing.T) {
	valid := []AccessSchedule{
		{DayOfWeek: "Everyday", StartHour: 0, EndHour: 24},
		{DayOfWeek: "weekend", StartHour: 8.5, EndHour: 20.5},
		{DayOfWeek: "Monday", StartHour: 8, EndHour: 8},
	}
	if err := ValidateAccessSchedules(valid); err != nil {
		t.Fatalf("valid schedules rejected: %v", err)
	}
	invalid := map[string][]AccessSchedule{
		"bad day":  {{DayOfWeek: "Funday", StartHour: 8, EndHour: 20}},
		"negative": {{DayOfWeek: "Monday", StartHour: -1, EndHour: 20}},
		"over 24":  {{DayOfWeek: "Monday", StartHour: 8, EndHour: 24.1}},
		"NaN":      {{DayOfWeek: "Monday", StartHour: math.NaN(), EndHour: 20}},
		"Inf":      {{DayOfWeek: "Monday", StartHour: 8, EndHour: math.Inf(1)}},
	}
	many := make([]AccessSchedule, maxAccessSchedules+1)
	for i := range many {
		many[i] = AccessSchedule{DayOfWeek: "Everyday", StartHour: 0, EndHour: 24}
	}
	invalid["too many"] = many
	for name, schedules := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := ValidateAccessSchedules(schedules); err == nil {
				t.Fatalf("ValidateAccessSchedules(%s) accepted invalid schedule", name)
			}
		})
	}
}

func TestStoreUpdateUserAccessPolicy(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	u, err := st.CreateUser("alice", "secret123", false, "auto")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if !u.EnableRemoteAccess || len(u.AccessSchedules) != 0 {
		t.Fatalf("new user defaults = remote:%v schedules:%+v", u.EnableRemoteAccess, u.AccessSchedules)
	}
	if _, err := st.CreateSession(u.ID, "Client", "Device", "dev-1", "1.0", false, ""); err != nil {
		t.Fatalf("create session: %v", err)
	}
	sess, loaded, err := st.LookupSession(mustSessionToken(t, st, u.ID))
	if err != nil {
		t.Fatalf("lookup session: %v", err)
	}
	_ = sess
	if !loaded.EnableRemoteAccess || len(loaded.AccessSchedules) != 0 {
		t.Fatalf("lookup defaults = remote:%v schedules:%+v", loaded.EnableRemoteAccess, loaded.AccessSchedules)
	}

	disabled := false
	schedules := []AccessSchedule{{DayOfWeek: "Weekday", StartHour: 8, EndHour: 20}}
	if err := st.UpdateUserAccessPolicy(u.ID, &disabled, &schedules); err != nil {
		t.Fatalf("update access policy: %v", err)
	}
	reloaded, err := st.GetUserByID(u.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if reloaded.EnableRemoteAccess || len(reloaded.AccessSchedules) != 1 || reloaded.AccessSchedules[0].DayOfWeek != "Weekday" {
		t.Fatalf("persisted policy = remote:%v schedules:%+v", reloaded.EnableRemoteAccess, reloaded.AccessSchedules)
	}
	// LookupSession must expose the same fields for middleware checks.
	_, sessionUser, err := st.LookupSession(mustSessionToken(t, st, u.ID))
	if err != nil {
		t.Fatalf("lookup session after update: %v", err)
	}
	if sessionUser.EnableRemoteAccess || len(sessionUser.AccessSchedules) != 1 {
		t.Fatalf("session user policy = remote:%v schedules:%+v", sessionUser.EnableRemoteAccess, sessionUser.AccessSchedules)
	}

	// Nil pointers preserve existing fields.
	enabled := true
	if err := st.UpdateUserAccessPolicy(u.ID, &enabled, nil); err != nil {
		t.Fatalf("update remote only: %v", err)
	}
	reloaded, _ = st.GetUserByID(u.ID)
	if !reloaded.EnableRemoteAccess || len(reloaded.AccessSchedules) != 1 {
		t.Fatalf("partial update lost fields: remote:%v schedules:%+v", reloaded.EnableRemoteAccess, reloaded.AccessSchedules)
	}
	empty := []AccessSchedule{}
	if err := st.UpdateUserAccessPolicy(u.ID, nil, &empty); err != nil {
		t.Fatalf("clear schedules: %v", err)
	}
	reloaded, _ = st.GetUserByID(u.ID)
	if len(reloaded.AccessSchedules) != 0 || !reloaded.EnableRemoteAccess {
		t.Fatalf("clear schedules failed: remote:%v schedules:%+v", reloaded.EnableRemoteAccess, reloaded.AccessSchedules)
	}

	bad := []AccessSchedule{{DayOfWeek: "Funday", StartHour: 8, EndHour: 20}}
	if err := st.UpdateUserAccessPolicy(u.ID, nil, &bad); err == nil {
		t.Fatal("invalid access schedule was persisted")
	}
	if err := st.UpdateUserAccessPolicy("deadbeefdeadbeefdeadbeefdeadbeef", &enabled, nil); err != ErrNotFound {
		t.Fatalf("missing user update error = %v, want ErrNotFound", err)
	}
}

func mustSessionToken(t *testing.T, st *Store, userID string) string {
	t.Helper()
	var token string
	if err := st.db.QueryRow(`SELECT token FROM sessions WHERE user_id = ? ORDER BY created_at DESC LIMIT 1`, userID).Scan(&token); err != nil {
		t.Fatalf("read session token: %v", err)
	}
	return token
}
