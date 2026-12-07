package quota

import "time"

type Sighting int

const (
	SightingNew Sighting = iota
	SightingChanged
	SightingSame
)

const SightingKeep = 6 * time.Hour

type sightingEntry struct {
	line string
	at   time.Time
}

type SightingMap map[string]sightingEntry

func NoteSighting(m SightingMap, key, line string, now time.Time) Sighting {
	for k, e := range m {
		if now.Sub(e.at) >= SightingKeep {
			delete(m, k)
		}
	}
	prev, had := m[key]
	m[key] = sightingEntry{line: line, at: now}
	switch {
	case !had:
		return SightingNew
	case prev.line == line:
		return SightingSame
	default:
		return SightingChanged
	}
}

func PaneWindowUsed(paneUsed *float64, stored *Window, windowLen time.Duration, screenAt *time.Time, sighting Sighting, now time.Time) *float64 {
	if paneUsed == nil {
		return nil
	}
	p := *paneUsed
	if sighting == SightingChanged {
		return &p
	}
	var reset *time.Time
	if stored != nil {
		if r, ok := optTime(stored.ResetsAt); ok {
			reset = &r
		}
	}
	pick := func(ok bool) *float64 {
		if ok {
			return &p
		}
		return nil
	}
	switch {
	case reset == nil:
		return pick(sighting == SightingNew)
	case screenAt == nil:
		return nil
	case !reset.After(now):
		return pick(!screenAt.Before(*reset))
	case screenAt.Before(reset.Add(-windowLen)):
		return nil
	default:
		if stored != nil && stored.UsedPct >= p {
			return nil
		}
		return &p
	}
}
