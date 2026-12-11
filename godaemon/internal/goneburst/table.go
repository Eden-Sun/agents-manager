package goneburst

import (
	"slices"
	"sync"
	"time"
)

const (
	Window        = 30 * time.Second
	Threshold     = 3
	Cooldown      = 300 * time.Second
	Retain        = 60 * time.Second
	MaxRecords    = 256
	MaxPending    = 256
	SweepReason   = "pane gone"
	MaxRounds     = 4
	MaxCloseNotes = 32
)

var RecheckDelay = 5 * time.Second

var CountedReasons = []string{
	"agent not found during reconcile",
	SweepReason,
	"pane exited",
	"workspace closed",
	"agent not found in default session",
}

var CloseNotes = []string{"herdr_maintenance_end", "herdr_maintenance_expired", "herdr_maintenance_superseded"}

type Gone struct {
	BotID string
	Name  string
	RunID string
	At    string
	Seen  time.Time
}

type hostState struct {
	exits            []Gone
	quietUntil       time.Time
	recheck          bool
	recheckScheduled bool
	evaluating       int
}

type Table struct {
	mu sync.Mutex
	m  map[string]*hostState
}

func NewTable() *Table { return &Table{m: map[string]*hostState{}} }

func since(now, then time.Time) time.Duration {
	if now.Before(then) {
		return 0
	}
	return now.Sub(then)
}

func (st *hostState) quiet(now time.Time) bool {
	return !st.quietUntil.IsZero() && now.Before(st.quietUntil)
}

func (st *hostState) retainFresh(now time.Time) {
	if !st.recheck && st.evaluating == 0 {
		st.exits = slices.DeleteFunc(st.exits, func(g Gone) bool { return since(now, g.Seen) >= Retain })
	}
}

func (t *Table) state(key string) *hostState {
	st, ok := t.m[key]
	if !ok {
		st = &hostState{}
		t.m[key] = st
	}
	return st
}

func (t *Table) RecordAt(key string, g Gone, now time.Time) []Gone {
	wave, ev := t.RecordGuarded(key, g, now)
	if ev != nil {
		ev.Release()
	}
	return wave
}

func (t *Table) RecordGuarded(key string, g Gone, now time.Time) ([]Gone, *Evaluating) {
	if since(now, g.Seen) >= Retain {
		return nil, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.state(key)
	st.retainFresh(now)
	for _, e := range st.exits {
		if e.BotID == g.BotID && !e.Seen.Before(g.Seen) {
			return nil, nil
		}
	}
	st.exits = slices.DeleteFunc(st.exits, func(e Gone) bool { return e.BotID == g.BotID })
	seen := g.Seen
	st.exits = append(st.exits, g)
	slices.SortStableFunc(st.exits, func(a, b Gone) int { return a.Seen.Compare(b.Seen) })
	if len(st.exits) > MaxRecords {
		st.exits = slices.Clone(st.exits[len(st.exits)-MaxRecords:])
	}
	if st.quiet(now) {
		return nil, nil
	}
	st.quietUntil = time.Time{}
	var must *time.Time
	if st.recheck {
		st.recheck = false
	} else {
		must = &seen
	}
	wave := findWave(st.exits, must)
	if wave == nil {
		return nil, nil
	}
	st.quietUntil = now.Add(Cooldown)
	return wave, t.handOver(st, key)
}

func findWave(exits []Gone, must *time.Time) []Gone {
	for i := range exits {
		start := exits[i].Seen
		var span []Gone
		for _, g := range exits[i:] {
			if since(g.Seen, start) >= Window {
				break
			}
			span = append(span, g)
		}
		includes := must == nil || (!must.Before(start) && since(*must, start) < Window)
		if len(span) >= Threshold && includes {
			return span
		}
	}
	return nil
}

func (t *Table) requalify(key string, now time.Time) []Gone {
	t.mu.Lock()
	defer t.mu.Unlock()
	st, ok := t.m[key]
	if !ok {
		return nil
	}
	st.retainFresh(now)
	st.quietUntil = time.Time{}
	wave := findWave(st.exits, nil)
	if wave == nil {
		return nil
	}
	st.quietUntil = now.Add(Cooldown)
	return wave
}

type Evaluating struct {
	t    *Table
	key  string
	once sync.Once
}

func (t *Table) handOver(st *hostState, key string) *Evaluating {
	st.evaluating++
	return &Evaluating{t: t, key: key}
}

func (t *Table) Enter(key string) *Evaluating {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.handOver(t.state(key), key)
}

func (e *Evaluating) Release() {
	e.once.Do(func() {
		e.t.mu.Lock()
		defer e.t.mu.Unlock()
		if st, ok := e.t.m[e.key]; ok && st.evaluating > 0 {
			st.evaluating--
		}
	})
}

func (t *Table) deferRecheck(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	st, ok := t.m[key]
	if !ok {
		return false
	}
	st.quietUntil = time.Time{}
	st.recheck = true
	was := st.recheckScheduled
	st.recheckScheduled = true
	return !was
}

func (t *Table) takePending(key string, now time.Time) ([]Gone, *Evaluating) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st, ok := t.m[key]
	if !ok {
		return nil, nil
	}
	st.recheckScheduled = false
	recheck := st.recheck
	st.recheck = false
	if !recheck || st.quiet(now) {
		return nil, nil
	}
	wave := findWave(st.exits, nil)
	if wave == nil {
		return nil, nil
	}
	st.quietUntil = now.Add(Cooldown)
	return wave, t.handOver(st, key)
}

func (t *Table) forget(key string, gone []Gone) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st, ok := t.m[key]; ok {
		st.exits = slices.DeleteFunc(st.exits, func(g Gone) bool {
			return slices.ContainsFunc(gone, func(d Gone) bool { return d.RunID == g.RunID })
		})
	}
}

func (t *Table) clearQuiet(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st, ok := t.m[key]; ok {
		st.quietUntil = time.Time{}
	}
}
