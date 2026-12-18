package store

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

// AccessSchedule is one Jellyfin UserPolicy AccessSchedules entry. DayOfWeek is
// one of Sunday..Saturday, Everyday, Weekday, or Weekend. StartHour and EndHour
// are local-server-time hours, matching Jellyfin.Data.Entities.User.
type AccessSchedule struct {
	DayOfWeek string  `json:"DayOfWeek"`
	StartHour float64 `json:"StartHour"`
	EndHour   float64 `json:"EndHour"`
}

const maxAccessSchedules = 64

// ValidateAccessSchedules validates a policy payload before it is persisted.
func ValidateAccessSchedules(schedules []AccessSchedule) error {
	if len(schedules) > maxAccessSchedules {
		return fmt.Errorf("too many access schedules (max %d)", maxAccessSchedules)
	}
	for i, s := range schedules {
		if _, ok := normalizeScheduleDay(s.DayOfWeek); !ok {
			return fmt.Errorf("access schedule %d has invalid DayOfWeek %q", i, s.DayOfWeek)
		}
		if math.IsNaN(s.StartHour) || math.IsNaN(s.EndHour) ||
			math.IsInf(s.StartHour, 0) || math.IsInf(s.EndHour, 0) ||
			s.StartHour < 0 || s.StartHour > 24 || s.EndHour < 0 || s.EndHour > 24 {
			return fmt.Errorf("access schedule %d hours must be within 0..24", i)
		}
	}
	return nil
}

func normalizeScheduleDay(day string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(day)) {
	case "sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday",
		"everyday", "weekday", "weekend":
		return strings.ToLower(strings.TrimSpace(day)), true
	default:
		return "", false
	}
}

func scheduleDayMatches(day string, weekday time.Weekday) bool {
	day, ok := normalizeScheduleDay(day)
	if !ok {
		return false
	}
	switch day {
	case "everyday":
		return true
	case "weekday":
		return weekday >= time.Monday && weekday <= time.Friday
	case "weekend":
		return weekday == time.Saturday || weekday == time.Sunday
	case "sunday":
		return weekday == time.Sunday
	case "monday":
		return weekday == time.Monday
	case "tuesday":
		return weekday == time.Tuesday
	case "wednesday":
		return weekday == time.Wednesday
	case "thursday":
		return weekday == time.Thursday
	case "friday":
		return weekday == time.Friday
	case "saturday":
		return weekday == time.Saturday
	default:
		return false
	}
}

// Allows reports whether t falls inside this schedule in local server time.
// The bounds are inclusive, matching Jellyfin's hour >= StartHour && hour <= EndHour.
func (s AccessSchedule) Allows(t time.Time) bool {
	local := t.Local()
	hour := float64(local.Hour()) +
		float64(local.Minute())/60 +
		float64(local.Second())/3600 +
		float64(local.Nanosecond())/3_600_000_000_000
	return scheduleDayMatches(s.DayOfWeek, local.Weekday()) && hour >= s.StartHour && hour <= s.EndHour
}

// IsParentalScheduleAllowed matches Jellyfin 10.10 User.IsParentalScheduleAllowed:
// no schedules means allowed; otherwise any matching schedule allows access.
func (u *User) IsParentalScheduleAllowed(now time.Time) bool {
	if u == nil {
		return false
	}
	if len(u.AccessSchedules) == 0 {
		return true
	}
	for _, schedule := range u.AccessSchedules {
		if schedule.Allows(now) {
			return true
		}
	}
	return false
}

// UpdateUserAccessPolicy persists optional remote-access and schedule policy
// fields. Nil pointers leave the corresponding field unchanged.
func (s *Store) UpdateUserAccessPolicy(userID string, enableRemoteAccess *bool, schedules *[]AccessSchedule) error {
	userID = NormalizeID(userID)
	u, err := s.GetUserByID(userID)
	if err != nil {
		return err
	}
	if enableRemoteAccess != nil {
		u.EnableRemoteAccess = *enableRemoteAccess
	}
	if schedules != nil {
		if err := ValidateAccessSchedules(*schedules); err != nil {
			return err
		}
		u.AccessSchedules = append([]AccessSchedule{}, (*schedules)...)
	}
	if u.AccessSchedules == nil {
		u.AccessSchedules = []AccessSchedule{}
	}
	raw, err := json.Marshal(u.AccessSchedules)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`UPDATE users SET enable_remote_access = ?, access_schedules_json = ? WHERE id = ?`,
		boolInt(u.EnableRemoteAccess), string(raw), userID,
	)
	return err
}
