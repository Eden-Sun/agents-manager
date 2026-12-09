package lateproof

import (
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	CheckEvery  = 3 * time.Second
	Checks      = 60
	ClaimWithin = 60 * time.Second
	MaxPending  = 256
	DurableTTL  = 10 * time.Minute
	SweepEvery  = 15 * time.Second
	maxResends  = 1
)

type Pending struct {
	Kind      string
	Pane      string
	Proof     delivery.Proof
	Offset    uint64
	Baseline  int
	Text      string
	Since     string
	noted     ports.MonoTime
	boundTurn *string
}

func NewPending(kind, pane string, proof delivery.Proof, offset uint64, baseline int, text, since string, noted ports.MonoTime) Pending {
	return Pending{Kind: kind, Pane: pane, Proof: proof, Offset: offset, Baseline: baseline, Text: text, Since: since, noted: noted}
}

type registry struct {
	byRun map[ports.RunID]Pending
}

func newRegistry() *registry { return &registry{byRun: map[ports.RunID]Pending{}} }

func within(now, noted ports.MonoTime) bool {
	return time.Duration(now-noted) <= ClaimWithin
}

func (r *registry) pruneExpired(now ports.MonoTime) int {
	removed := 0
	for id, p := range r.byRun {
		if !within(now, p.noted) {
			delete(r.byRun, id)
			removed++
		}
	}
	return removed
}

func (r *registry) insert(run ports.RunID, p Pending, now ports.MonoTime) bool {
	r.pruneExpired(now)
	evicted := false
	if _, ok := r.byRun[run]; !ok && len(r.byRun) >= MaxPending {
		oldest, found := "", false
		var at ports.MonoTime
		for id, q := range r.byRun {
			if !found || q.noted < at {
				oldest, at, found = id, q.noted, true
			}
		}
		if found {
			delete(r.byRun, oldest)
			evicted = true
		}
	}
	r.byRun[run] = p
	return evicted
}

func (r *registry) remove(run ports.RunID) (Pending, bool) {
	p, ok := r.byRun[run]
	delete(r.byRun, run)
	return p, ok
}

func (r *registry) sweep(now ports.MonoTime, active map[ports.RunID]bool) int {
	removed := 0
	for id, p := range r.byRun {
		if !active[id] || !within(now, p.noted) {
			delete(r.byRun, id)
			removed++
		}
	}
	return removed
}

func (r *registry) take(run ports.RunID, now ports.MonoTime) (Pending, bool) {
	p, ok := r.remove(run)
	if !ok || !within(now, p.noted) {
		return Pending{}, false
	}
	return p, true
}

func (r *registry) bind(run ports.RunID, turn ports.TurnID) {
	if p, ok := r.byRun[run]; ok {
		p.boundTurn = &turn
		r.byRun[run] = p
	}
}

func (r *registry) takeForTurn(run ports.RunID, turn ports.TurnID) (Pending, bool) {
	p, ok := r.byRun[run]
	if !ok || p.boundTurn == nil || *p.boundTurn != turn {
		return Pending{}, false
	}
	return r.remove(run)
}
