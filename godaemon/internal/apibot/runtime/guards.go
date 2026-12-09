package runtime

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

type Guard struct{ release func() }

func (g *Guard) Release() {
	if g != nil && g.release != nil {
		g.release()
		g.release = nil
	}
}

func (r *Runtime) busyOwnerLocked(bot string) bool {
	for k, rec := range r.controls {
		if k.BotID == bot && (!rec.ownerExited || !rec.joined.get().JoinedOK() || r.registry.IsActive(k.RunID)) {
			return true
		}
	}
	return false
}

func (r *Runtime) NativeStartGuard(ctx context.Context, key RunKey) (*Guard, error) {
	release, err := r.bothGates(ctx, key)
	if err != nil {
		return nil, stop.APIUnconfirmed
	}
	r.mu.Lock()
	busy := r.registry.IsActive(key.RunID) || r.busyOwnerLocked(key.BotID)
	r.mu.Unlock()
	if busy {
		release()
		slog.Info("API start owner remains busy", "reason", "api_native_start_owner_unconfirmed")
		return nil, stop.APIBusy
	}
	return &Guard{release: release}, nil
}

func (r *Runtime) RetentionGuard(ctx context.Context, key RunKey) (*Guard, error) {
	release, err := r.bothGates(ctx, key)
	if err != nil {
		return nil, stop.APIUnconfirmed
	}
	r.cleanupTerminalControls(ctx)
	r.mu.Lock()
	busy := r.registry.IsActive(key.RunID)
	for k := range r.controls {
		if k.BotID == key.BotID {
			busy = true
		}
	}
	r.mu.Unlock()
	if busy {
		release()
		return nil, stop.APIBusy
	}
	return &Guard{release: release}, nil
}

type RetireCandidate struct {
	BotID      string
	SessionID  string
	RunID      *string
	TurnID     *string
	Generation int64
	Revision   int64
}

type ExplicitRetireGuard struct {
	Guard
	key     FullKey
	cursor  *SessionCursor
	control *tag
}

type RetireError string

func (e RetireError) Error() string { return string(e) }

const (
	RetireBusy        RetireError = "busy"
	RetireUnresolved  RetireError = "unresolved"
	RetireUnconfirmed RetireError = "unconfirmed"
)

func (r *Runtime) ExplicitRetireGuard(ctx context.Context, c RetireCandidate) (*ExplicitRetireGuard, error) {
	if c.RunID == nil || c.TurnID == nil {
		return nil, RetireUnresolved
	}
	key := FullKey{BotID: c.BotID, RunID: *c.RunID, TurnID: *c.TurnID}
	r.cleanupTerminalControls(ctx)
	waitCtx, cancel := context.WithTimeout(ctx, ShutdownJoinTimeout)
	defer cancel()
	for {
		r.mu.Lock()
		rec, ok := r.controls[key]
		waiting := ok && !rec.ownerExited
		r.mu.Unlock()
		if !waiting {
			break
		}
		select {
		case <-r.shutdown.Done():
			slog.Warn("explicit retire busy", "reason", "api_retire_busy", "gate", "shutdown_while_waiting_owner_exit")
			return nil, RetireBusy
		case <-waitCtx.Done():
			slog.Warn("explicit retire busy", "reason", "api_retire_busy", "gate", "owner_exit_timeout")
			return nil, RetireBusy
		case <-time.After(10 * time.Millisecond):
		}
	}
	release, err := r.bothGates(ctx, RunKey{c.BotID, key.RunID})
	if err != nil {
		return nil, RetireBusy
	}
	if r.ShuttingDown() || r.registry.IsActive(key.RunID) {
		release()
		slog.Warn("explicit retire busy", "reason", "api_retire_busy", "gate", "registry_active_or_shutdown")
		return nil, RetireBusy
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for other := range r.controls {
		if other.BotID == c.BotID && other != key {
			release()
			slog.Warn("explicit retire busy", "reason", "api_retire_busy", "gate", "other_control_record")
			return nil, RetireBusy
		}
	}
	var control *tag
	if rec, ok := r.controls[key]; ok {
		if !(rec.ownerExited && rec.joined.get().JoinedOK()) {
			release()
			slog.Warn("explicit retire busy", "reason", "api_retire_busy", "gate", "own_control_not_joined")
			return nil, RetireBusy
		}
		control = rec.identity
	}
	var cursor *SessionCursor
	if cur, ok := r.sessions[c.BotID]; ok {
		cursor = &cur
		id := cur.Identity
		if id.SessionID != c.SessionID || id.BotID != c.BotID || id.RunID != key.RunID || id.TurnID != key.TurnID || id.Generation != c.Generation || cur.Revision != c.Revision {
			release()
			return nil, RetireUnconfirmed
		}
	}
	return &ExplicitRetireGuard{Guard: Guard{release: release}, key: key, cursor: cursor, control: control}, nil
}

func (r *Runtime) BeginExplicitRetire(g *ExplicitRetireGuard) *tag {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.quarantine[g.key.BotID]; ok {
		return nil
	}
	token := &tag{}
	r.quarantine[g.key.BotID] = token
	slog.Info("API session retirement in progress", "reason", "api_explicit_retire_in_progress")
	return token
}

func (r *Runtime) retireStateOKLocked(g *ExplicitRetireGuard) bool {
	rec, has := r.controls[g.key]
	switch {
	case g.control == nil && !has:
	case g.control != nil && has && rec.identity == g.control && rec.ownerExited && rec.joined.get().JoinedOK():
	default:
		return false
	}
	for k := range r.controls {
		if k.BotID == g.key.BotID && k != g.key {
			return false
		}
	}
	cur, ok := r.sessions[g.key.BotID]
	return ok == (g.cursor != nil) && (!ok || cur == *g.cursor)
}

func (r *Runtime) ClearExplicitRetire(g *ExplicitRetireGuard, token *tag) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.retireStateOKLocked(g) || r.quarantine[g.key.BotID] != token {
		return false
	}
	delete(r.quarantine, g.key.BotID)
	return true
}

func (r *Runtime) FinishExplicitRetire(g *ExplicitRetireGuard, token *tag) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.quarantine[g.key.BotID] != token || !r.retireStateOKLocked(g) {
		return false
	}
	if g.cursor != nil {
		delete(r.sessions, g.key.BotID)
	}
	if g.control != nil {
		delete(r.controls, g.key)
	}
	delete(r.quarantine, g.key.BotID)
	return true
}

type StartupError string

func (e StartupError) Error() string { return string(e) }

const (
	StartupNotStartup StartupError = "api_startup_not_exclusive"
	StartupBusy       StartupError = "api_startup_live_owner"
	StartupStorage    StartupError = "api_startup_storage"
)

type StartupGuard struct {
	Guard
	identity core.AdapterIdentity
	rt       *Runtime
}

func (r *Runtime) startupAllowed(startupReady bool, id core.AdapterIdentity) bool {
	if startupReady || r.hasDeps.Load() || r.registry.IsActive(id.RunID) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for k := range r.controls {
		if k.BotID == id.BotID && k.RunID == id.RunID {
			return false
		}
	}
	return true
}

func (r *Runtime) StartupGuard(ctx context.Context, startupReady func() bool, id core.AdapterIdentity) (*StartupGuard, error) {
	if startupReady() || r.hasDeps.Load() {
		return nil, StartupNotStartup
	}
	if !r.startupAllowed(false, id) {
		return nil, StartupBusy
	}
	merged, cancel := r.withShutdown(ctx)
	defer cancel()
	release, err := r.runs.lock(merged, RunKey{id.BotID, id.RunID})
	if err != nil {
		return nil, StartupNotStartup
	}
	if !r.startupAllowed(startupReady(), id) {
		release()
		return nil, StartupBusy
	}
	return &StartupGuard{Guard: Guard{release: release}, identity: id, rt: r}, nil
}

func (r *Runtime) StartupGuardMatches(startupReady bool, id core.AdapterIdentity, g *StartupGuard) bool {
	return g.rt == r && g.identity == id && r.startupAllowed(startupReady, id)
}

func (r *Runtime) InstallStartupCursor(expected *SessionCursor, identity core.AdapterIdentity, revision int64) (installed, already bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.sessions[identity.BotID]
	if ok != (expected != nil) || (ok && cur != *expected) {
		return false, false
	}
	r.sessions[identity.BotID] = SessionCursor{Identity: identity, Revision: revision}
	return true, ok
}

func (r *Runtime) UninstallStartupCursor(identity core.AdapterIdentity, revision int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.sessions[identity.BotID]; ok && cur.Identity == identity && cur.Revision == revision {
		delete(r.sessions, identity.BotID)
	}
}
