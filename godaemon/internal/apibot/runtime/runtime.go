package runtime

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const ShutdownJoinTimeout = 10 * time.Second

type Config struct {
	Store               *db.CoreStore
	Registry            *core.APIBotRegistry
	Shutdown            context.Context
	Gate                *StartupGate
	ShutdownJoinTimeout time.Duration
	Race                func(point, id string)
}

type Runtime struct {
	owners      sync.WaitGroup
	store       *db.CoreStore
	registry    *core.APIBotRegistry
	shutdown    context.Context
	gate        *StartupGate
	joinTimeout time.Duration
	race        func(point, id string)
	bots        *gateTable[string]
	runs        *gateTable[RunKey]
	hasDeps     atomic.Bool
	mu          sync.Mutex
	controls    map[FullKey]*controlRecord
	sessions    map[string]SessionCursor
	quarantine  map[string]*tag
	notes       map[FullKey]*turnNotes
	undos       map[FullKey]*spawnUndo
}

func New(c Config) *Runtime {
	r := &Runtime{
		store: c.Store, registry: c.Registry, shutdown: c.Shutdown, gate: c.Gate, joinTimeout: c.ShutdownJoinTimeout, race: c.Race,
		bots: newGateTable[string](), runs: newGateTable[RunKey](),
		controls: map[FullKey]*controlRecord{}, sessions: map[string]SessionCursor{}, quarantine: map[string]*tag{}, notes: map[FullKey]*turnNotes{}, undos: map[FullKey]*spawnUndo{},
	}
	if r.registry == nil {
		r.registry = core.NewAPIBotRegistry()
	}
	if r.shutdown == nil {
		r.shutdown = context.Background()
	}
	if r.gate == nil {
		r.gate = NewStartupGate()
	}
	if r.joinTimeout <= 0 {
		r.joinTimeout = ShutdownJoinTimeout
	}
	if r.race == nil {
		r.race = func(string, string) {}
	}
	return r
}

func (r *Runtime) Registry() *core.APIBotRegistry { return r.registry }

func (r *Runtime) Ready() bool { return r.gate.Ready() }

func (r *Runtime) SetDependenciesInstalled(v bool) { r.hasDeps.Store(v) }

func (r *Runtime) ShuttingDown() bool { return r.shutdown.Err() != nil }

func (r *Runtime) BotGate(ctx context.Context, bot string) (func(), error) {
	return r.bots.lock(ctx, bot)
}

func (r *Runtime) AdmissionGate(ctx context.Context, key RunKey) (func(), error) {
	return r.runs.lock(ctx, key)
}

func (r *Runtime) bothGates(ctx context.Context, key RunKey) (func(), error) {
	bot, err := r.bots.lock(ctx, key.BotID)
	if err != nil {
		return nil, err
	}
	run, err := r.runs.lock(ctx, key)
	if err != nil {
		bot()
		return nil, err
	}
	return func() { run(); bot() }, nil
}

func (r *Runtime) gateCounts() (int, int) { return r.bots.size(), r.runs.size() }

func (r *Runtime) ExplicitRetireQuarantined(bot string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.quarantine[bot]
	return ok
}

func (r *Runtime) HasLiveTurn(bot string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for k, rec := range r.controls {
		if k.BotID == bot && rec.finalized == nil && !rec.ownerExited {
			return true
		}
	}
	return false
}

func (r *Runtime) RemoveSessionCursor(bot, sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.sessions[bot]; ok && c.Identity.SessionID == sessionID {
		delete(r.sessions, bot)
	}
}

func (r *Runtime) SessionCursorOf(bot string) (SessionCursor, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.sessions[bot]
	return c, ok
}

func (r *Runtime) PutSessionCursor(c SessionCursor) {
	r.mu.Lock()
	r.sessions[c.Identity.BotID] = c
	r.mu.Unlock()
}

func (r *Runtime) PublishSessionCursor(expected *SessionCursor, identity core.AdapterIdentity, revision int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.sessions[identity.BotID]
	if ok != (expected != nil) || (ok && cur != *expected) {
		return false
	}
	r.sessions[identity.BotID] = SessionCursor{Identity: identity, Revision: revision}
	return true
}

func (r *Runtime) ControlCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.controls)
}

func (r *Runtime) noteOf(k FullKey) *turnNotes {
	n := r.notes[k]
	if n == nil {
		n = &turnNotes{}
		r.notes[k] = n
	}
	return n
}

func (r *Runtime) RecordFailReason(k FullKey, reason string) {
	r.mu.Lock()
	r.noteOf(k).failReason = &reason
	r.mu.Unlock()
}

func (r *Runtime) RecordCapReached(k FullKey, calls int) {
	r.mu.Lock()
	r.noteOf(k).capReached = &calls
	r.mu.Unlock()
}

func (r *Runtime) RecordTimeLimited(k FullKey, secs uint64) {
	r.mu.Lock()
	r.noteOf(k).timeLimited = &secs
	r.mu.Unlock()
}

func (r *Runtime) RecordCompactionNote(k FullKey, note string) {
	r.mu.Lock()
	r.noteOf(k).compaction = &note
	r.mu.Unlock()
}

func (r *Runtime) RecordModelSwitchNote(k FullKey, note string) {
	r.mu.Lock()
	r.noteOf(k).modelSwitch = &note
	r.mu.Unlock()
}

func (r *Runtime) UserInterrupted(k FullKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.notes[k]
	return n != nil && n.userInterrupted
}

func (r *Runtime) setInterrupt(k FullKey, v bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v {
		r.noteOf(k).userInterrupted = true
	} else if n := r.notes[k]; n != nil {
		n.userInterrupted = false
		r.pruneNotes(k, n)
	}
}

func (r *Runtime) ClearUserInterrupt(k FullKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.notes[k]
	if n == nil || !n.userInterrupted {
		return false
	}
	n.userInterrupted = false
	r.pruneNotes(k, n)
	return true
}

func (r *Runtime) pruneNotes(k FullKey, n *turnNotes) {
	if *n == (turnNotes{}) {
		delete(r.notes, k)
	}
}

type TakenNotes struct {
	FailReason  *string
	CapReached  *int
	TimeLimited *uint64
	Compaction  *string
	ModelSwitch *string
}

func (r *Runtime) TakeNotes(k FullKey) TakenNotes {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.notes[k]
	if n == nil {
		return TakenNotes{}
	}
	out := TakenNotes{FailReason: n.failReason, CapReached: n.capReached, TimeLimited: n.timeLimited, Compaction: n.compaction, ModelSwitch: n.modelSwitch}
	n.failReason, n.capReached, n.timeLimited, n.compaction, n.modelSwitch = nil, nil, nil, nil, nil
	r.pruneNotes(k, n)
	return out
}

func (r *Runtime) Live(ctx context.Context, key FullKey) bool {
	if !r.Ready() {
		return false
	}
	r.cleanupTerminalControls(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.controls[key]
	if !ok {
		return false
	}
	s := rec.joined.get()
	return s.Pending() || s.TimedOut()
}

func (r *Runtime) cleanupTerminalControls(ctx context.Context) {
	type cand struct {
		key FullKey
		id  *tag
	}
	var cands []cand
	r.mu.Lock()
	for k, rec := range r.controls {
		if rec.ownerExited && rec.joined.get().JoinedOK() {
			cands = append(cands, cand{k, rec.identity})
		}
	}
	r.mu.Unlock()
	var removable []cand
	for _, c := range cands {
		var run, turn string
		found := false
		err := r.store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, "SELECT r.state,t.status FROM runs r JOIN turns t ON t.run_id=r.id WHERE r.id=? AND r.bot_id=? AND t.id=?", c.key.RunID, c.key.BotID, c.key.TurnID)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				found = true
				if err := rows.Scan(db.StrictDests(&run, &turn)...); err != nil {
					return err
				}
			}
			return rows.Err()
		})
		if err != nil || !found {
			continue
		}
		if (run == "stopped" || run == "exited") && (turn == "completed" || turn == "completed_fallback" || turn == "failed") {
			removable = append(removable, c)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range removable {
		if rec, ok := r.controls[c.key]; ok && rec.identity == c.id && rec.ownerExited && rec.joined.get().JoinedOK() {
			delete(r.controls, c.key)
		}
	}
}

func scalarExists(ctx context.Context, store *db.CoreStore, query string, args ...any) (bool, error) {
	var n int64
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&n)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return n != 0, err
}

func (r *Runtime) withShutdown(ctx context.Context) (context.Context, context.CancelFunc) {
	merged, cancel := context.WithCancel(ctx)
	stopWatch := context.AfterFunc(r.shutdown, cancel)
	return merged, func() {
		stopWatch()
		cancel()
	}
}
