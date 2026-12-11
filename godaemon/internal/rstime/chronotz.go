package rstime

import "time"

var chronoTzLastSpan = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

func InChronoTz(t time.Time, loc *time.Location) time.Time {
	if t.Before(chronoTzLastSpan) {
		return t.In(loc)
	}
	name, offset := chronoTzLastSpan.Add(-time.Nanosecond).In(loc).Zone()
	return t.In(time.FixedZone(name, offset))
}
