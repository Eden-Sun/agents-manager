package sessionpaused

import (
	"context"
	"slices"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type forced struct {
	prev  string
	epoch uint64
	label *string
}

type Tracker struct {
	mu    sync.Mutex
	marks map[ports.RunID]forced
	epoch uint64
}

func New() *Tracker { return &Tracker{marks: make(map[ports.RunID]forced)} }

func (t *Tracker) RecordForced(run ports.RunID, prev string, label *string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.epoch++
	f, ok := t.marks[run]
	if !ok {
		f.prev = prev
	}
	f.epoch, f.label = t.epoch, label
	t.marks[run] = f
}

func (t *Tracker) Forced(run ports.RunID) (prev string, epoch uint64, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	f, ok := t.marks[run]
	return f.prev, f.epoch, ok
}

func (t *Tracker) Retire(run ports.RunID, epoch uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if f, ok := t.marks[run]; ok && f.epoch == epoch {
		delete(t.marks, run)
	}
}

func (t *Tracker) IsForced(run ports.RunID) bool {
	_, _, ok := t.Forced(run)
	return ok
}

func (t *Tracker) AgyLabel(run ports.RunID) *string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.marks[run].label
}

func (t *Tracker) missingFrom(active []db.Run) map[ports.RunID]uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[ports.RunID]uint64{}
	for id, f := range t.marks {
		if !slices.ContainsFunc(active, func(r db.Run) bool { return r.ID == id }) {
			out[id] = f.epoch
		}
	}
	return out
}

func (t *Tracker) ForgetEnded(ctx context.Context, store *db.CoreStore, active []db.Run) {
	for id, epoch := range t.missingFrom(active) {
		var run *db.Run
		if err := store.Read(func(q db.CoreConn) (err error) {
			run, err = db.Fetch[db.Run](ctx, q, id)
			return err
		}); err != nil {
			continue
		}
		if run == nil || !slices.Contains(runstate.Live, run.State) {
			t.Retire(id, epoch)
		}
	}
}
