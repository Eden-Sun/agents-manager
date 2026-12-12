package herdrupgrade

import (
	"slices"
	"sync"
)

const (
	phaseDownloading = "downloading"
	phaseWaitingIdle = "waiting_idle"
	phaseStopping    = "stopping"
	phaseRestarting  = "restarting"
	phaseRollingBack = "rolling_back"
	phaseResuming    = "resuming"
)

var gatedPhases = []string{phaseStopping, phaseRestarting, phaseRollingBack}

type Progress struct {
	UpdateID             string `json:"update_id"`
	Host                 string `json:"host"`
	TargetVersion        string `json:"target_version"`
	Phase                string `json:"phase"`
	StartedAt            string `json:"started_at"`
	Session              string `json:"session"`
	ManualUpgradeCommand string `json:"manual_upgrade_command"`
}

type Registry struct {
	mu  sync.Mutex
	cur *Progress
}

func NewRegistry() *Registry { return &Registry{} }

func (r *Registry) IsRunning(host string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur != nil && r.cur.Host == host
}

func (r *Registry) HerdrUpgradeRunning(host string) bool { return r.IsRunning(host) }

func (r *Registry) Gate() (Progress, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil || !slices.Contains(gatedPhases, r.cur.Phase) {
		return Progress{}, false
	}
	return *r.cur, true
}

func (r *Registry) RunningList() []Progress {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur == nil {
		return []Progress{}
	}
	return []Progress{*r.cur}
}

func (r *Registry) claim(p Progress) (Progress, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil {
		return *r.cur, false
	}
	r.cur = &p
	return p, true
}

func (r *Registry) setPhase(updateID, phase string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil && r.cur.UpdateID == updateID {
		r.cur.Phase = phase
	}
}

func (r *Registry) release(updateID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil && r.cur.UpdateID == updateID {
		r.cur = nil
	}
}
