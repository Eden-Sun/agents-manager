package classify

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

func saturateBucket(q *ports.QuotaSnapshot, lower, at string) (string, bool) {
	hitAt, hitOK := rstime.ParseRFC3339(at)
	stale := func(w *ports.Window) bool {
		if w == nil || w.ResetsAt == nil {
			return false
		}
		reset, ok := rstime.ParseRFC3339(*w.ResetsAt)
		return ok && hitOK && reset.Compare(hitAt) <= 0
	}
	current := func(w *ports.Window) bool {
		return w != nil && !stale(w)
	}
	full := func(w *ports.Window) (bool, *string) {
		if w == nil {
			return false, nil
		}
		w.UsedPct = 100
		if stale(w) {
			w.ResetsAt = nil
		}
		return true, w.ResetsAt
	}
	some := func(p *string) (string, bool) {
		if p == nil {
			return "", false
		}
		return *p, true
	}
	b := limitBucketOf(lower)
	switch b.kind {
	case bucketFable:
		_, until := full(q.Fable)
		return some(until)
	case bucketModel:
		if q.SevenDay != nil && !stale(q.SevenDay) {
			return some(q.SevenDay.ResetsAt)
		}
		return "", false
	case bucketWeekly:
		_, until := full(q.SevenDay)
		return some(until)
	case bucketSession:
		_, until := full(q.FiveHour)
		return some(until)
	case bucketUnknown:
		if !current(q.FiveHour) && current(q.SevenDay) {
			_, until := full(q.SevenDay)
			return some(until)
		}
		if present, until := full(q.FiveHour); present {
			return some(until)
		}
		_, until := full(q.SevenDay)
		return some(until)
	}
	return "", false
}
