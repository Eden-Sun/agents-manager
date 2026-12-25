package schedules

import "github.com/Eden-Sun/agents-manager/godaemon/internal/schedcore"

type Calendar struct {
	CoveredUntil string              `json:"covered_until"`
	Days         []schedcore.Holiday `json:"days"`
}

func HolidayCalendar() Calendar {
	return Calendar{CoveredUntil: schedcore.HolidaysCoveredUntil, Days: schedcore.Holidays()}
}
