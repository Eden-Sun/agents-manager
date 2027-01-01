package expertcluster

import (
	"slices"
	"sync"
	"time"
)

const refusedFor = 10 * time.Minute

var refusedAt sync.Map

func (d *Deps) SkipRefused(requestID, botID string) {
	now := d.now()
	refusedAt.Range(func(key, at any) bool {
		if now.Sub(at.(time.Time)) >= refusedFor {
			refusedAt.Delete(key)
		}
		return true
	})
	refusedAt.Store([2]string{requestID, botID}, now)
}

func (d *Deps) notRefused(requestID string, members []Member) []Member {
	now := d.now()
	return slices.DeleteFunc(slices.Clone(members), func(m Member) bool {
		at, ok := refusedAt.Load([2]string{requestID, m.ID})
		return ok && now.Sub(at.(time.Time)) < refusedFor
	})
}
