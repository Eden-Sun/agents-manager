package hostbaseline

import (
	"sync"
	"time"
)

const MaxFailures = 3

var backoff = [...]time.Duration{5 * time.Minute, 30 * time.Minute}

type SyncMode int

const (
	ModeOff SyncMode = iota
	ModeAsk
	ModeAuto
)

type Plan struct {
	PlanRev string
	Fixable []string
}

type AutoState struct {
	PlanRev    string
	Done       bool
	Failures   uint32
	RetryAfter time.Time
}

type Outcome struct {
	ID     string
	Result string
	Reason string
}

type ApplyRun struct {
	Outcomes      []Outcome
	BackupWritten bool
	Error         string
}

func Gate(mode SyncMode, plan Plan, state AutoState, now time.Time) (bool, string) {
	switch {
	case mode != ModeAuto:
		return false, "not_auto"
	case len(plan.Fixable) == 0:
		return false, "nothing_to_fix"
	case state.PlanRev != plan.PlanRev:
		return true, ""
	case state.Done:
		return false, "already_applied"
	case state.Failures >= MaxFailures:
		return false, "gave_up"
	case !state.RetryAfter.IsZero() && now.Before(state.RetryAfter):
		return false, "backoff"
	}
	return true, ""
}

func AllApplied(run ApplyRun) bool {
	if run.Error != "" || len(run.Outcomes) == 0 {
		return false
	}
	for _, o := range run.Outcomes {
		if o.Result != "applied" && o.Result != "present" {
			return false
		}
	}
	return true
}

func Record(state *AutoState, planRev string, ok bool, now time.Time) (time.Duration, bool) {
	if state.PlanRev != planRev {
		*state = AutoState{PlanRev: planRev}
	}
	if ok {
		state.Done = true
		state.Failures = 0
		state.RetryAfter = time.Time{}
		return 0, false
	}
	state.Failures++
	i := int(state.Failures) - 1
	if i >= len(backoff) {
		state.RetryAfter = time.Time{}
		return 0, false
	}
	state.RetryAfter = now.Add(backoff[i])
	return backoff[i], true
}

type Auto struct {
	mu     sync.Mutex
	locks  map[string]*sync.Mutex
	states map[string]AutoState
}

func NewAuto() *Auto {
	return &Auto{locks: map[string]*sync.Mutex{}, states: map[string]AutoState{}}
}

func (a *Auto) HostLock(host string) *sync.Mutex {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := a.locks[host]
	if l == nil {
		l = &sync.Mutex{}
		a.locks[host] = l
	}
	return l
}

func (a *Auto) State(host string) AutoState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.states[host]
}

func (a *Auto) SaveResult(host, planRev string, ok bool, now time.Time) (time.Duration, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.states[host]
	delay, retry := Record(&st, planRev, ok, now)
	a.states[host] = st
	return delay, retry
}
