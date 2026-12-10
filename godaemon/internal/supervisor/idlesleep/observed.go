package idlesleep

import (
	"slices"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type observation struct {
	status string
	at     time.Time
}

var observed = struct {
	mu   sync.Mutex
	runs map[string]observation
}{runs: map[string]observation{}}

func ObserveStatus(runID, status string) {
	observed.mu.Lock()
	defer observed.mu.Unlock()
	observed.runs[runID] = observation{status: status, at: time.Now()}
}

func RetainRuns(active []string) {
	observed.mu.Lock()
	defer observed.mu.Unlock()
	prune(observed.runs, active)
}

func prune[V any](m map[string]V, active []string) {
	for id := range m {
		if !slices.Contains(active, id) {
			delete(m, id)
		}
	}
}

func observedBusy(run db.Run) bool {
	observed.mu.Lock()
	o, ok := observed.runs[run.ID]
	observed.mu.Unlock()
	if !ok || o.status == "idle" {
		return false
	}
	if run.AgentStatusSince == nil {
		return true
	}
	since, ok := rstime.ParseRFC3339(*run.AgentStatusSince)
	if !ok {
		return true
	}
	sec, nanos := since.Split()
	return !time.Unix(sec, int64(nanos)).After(o.at)
}
