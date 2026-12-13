package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	deferredPassDelay = 15 * time.Second
	immediatePassGap  = 5 * time.Second

	sqlRunsSince = "SELECT COUNT(*) FROM runs WHERE bot_id = ? AND started_at >= ?"
	sqlLiveBots  = "SELECT id, name, kind, autostart FROM bots WHERE deleted_at IS NULL ORDER BY position, created_at"
)

type Lost struct {
	BotID string
	RunID string
}

type HostReconciler interface {
	ReconcileLocked(ctx context.Context, host string) ([]Lost, error)
	ReconcileWithoutSweep(ctx context.Context, host string) ([]Lost, error)
}

type Reviver interface {
	SpawnRevive(host string, lost []Lost)
}

type HostState interface {
	HasSession(ctx context.Context, host string) bool
	Connected(ctx context.Context, host string) bool
	Fence(ctx context.Context, host string) (ports.HostFence, bool)
	IsCurrent(ctx context.Context, fence ports.HostFence) bool
}

type BotStarter interface {
	StartBot(ctx context.Context, botID string) (string, error)
}

type BootRecovery interface {
	RecoverRestartIntents(ctx context.Context, host string)
	RecoverDeleteIntents(ctx context.Context, host string)
	RecoverPromoteIntents(ctx context.Context, host string)
	RecoverRelocateIntents(ctx context.Context, host string)
	ResumeAfterBoot(ctx context.Context, host string)
}

type StartupRecovery interface {
	Pass(ctx context.Context) bool
}

type RunnerDeps struct {
	Store      *db.CoreStore
	Reconciler HostReconciler
	Reviver    Reviver
	Hosts      HostState
	Starter    BotStarter
	Boot       BootRecovery
	Startup    StartupRecovery
}

type AutostartStatus uint8

const (
	AutostartNotRun AutostartStatus = iota
	AutostartInProgress
	AutostartDone
)

func (s AutostartStatus) String() string {
	switch s {
	case AutostartInProgress:
		return "in_progress"
	case AutostartDone:
		return "done"
	case AutostartNotRun:
	}
	return "not_run"
}

type Runner struct {
	deps  RunnerDeps
	tasks *tasks

	deferredDelay time.Duration
	immediateGap  time.Duration
	retryDelay    func(attempt int) time.Duration

	locksMu sync.Mutex
	locks   map[string]chan struct{}

	mu        sync.Mutex
	last      map[string]time.Time
	queued    map[string]struct{}
	deferred  map[string]struct{}
	autostart map[string]AutostartStatus
	since     map[string]string
}

func NewRunner(deps RunnerDeps) (*Runner, error) {
	if deps.Store == nil || deps.Reconciler == nil || deps.Reviver == nil || deps.Hosts == nil || deps.Starter == nil || deps.Boot == nil || deps.Startup == nil {
		return nil, ErrNotReady
	}
	return &Runner{
		deps: deps, tasks: newTasks(),
		deferredDelay: deferredPassDelay, immediateGap: immediatePassGap, retryDelay: RecoveryRetryDelay,
		locks: map[string]chan struct{}{}, last: map[string]time.Time{}, queued: map[string]struct{}{},
		deferred: map[string]struct{}{}, autostart: map[string]AutostartStatus{}, since: map[string]string{},
	}, nil
}

func (r *Runner) ready() bool { return r != nil && r.tasks != nil }

func (r *Runner) Close() {
	if r.ready() {
		r.tasks.close()
	}
}

func (r *Runner) AutostartStatus(host string) AutostartStatus {
	if !r.ready() {
		return AutostartNotRun
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.autostart[host]
}

type hostPassKey struct {
	runner *Runner
	host   string
}

var ErrHostPassReentry = errors.New("reconcile: this context already holds the host pass lock")

func (r *Runner) LockHostPass(ctx context.Context, host string) (context.Context, func(), error) {
	if !r.ready() {
		return nil, nil, ErrNotReady
	}
	unlock, err := r.hostLock(ctx, host)
	if err != nil {
		return nil, nil, err
	}
	return context.WithValue(ctx, hostPassKey{r, host}, true), unlock, nil
}

func (r *Runner) hostLock(ctx context.Context, host string) (func(), error) {
	if ctx.Value(hostPassKey{r, host}) != nil {
		return nil, ErrHostPassReentry
	}
	r.locksMu.Lock()
	ch, ok := r.locks[host]
	if !ok {
		ch = make(chan struct{}, 1)
		r.locks[host] = ch
	}
	r.locksMu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (r *Runner) ReconcileHost(ctx context.Context, host string) error {
	if !r.ready() {
		return ErrNotReady
	}
	unlock, err := r.hostLock(ctx, host)
	if err != nil {
		return err
	}
	lost, err := r.deps.Reconciler.ReconcileLocked(ctx, host)
	unlock()
	if err != nil {
		return err
	}
	r.deps.Reviver.SpawnRevive(host, lost)
	return nil
}

func (r *Runner) ReconcileHostThrottled(ctx context.Context, host string) (bool, error) {
	if !r.ready() {
		return false, ErrNotReady
	}
	unlock, err := r.hostLock(ctx, host)
	if err != nil {
		return false, err
	}
	defer unlock()
	r.mu.Lock()
	if t, ok := r.last[host]; ok && time.Since(t) < r.immediateGap {
		r.mu.Unlock()
		r.RequestImmediatePass(host)
		return false, nil
	}
	r.last[host] = time.Now()
	r.mu.Unlock()
	lost, err := r.deps.Reconciler.ReconcileLocked(ctx, host)
	if err != nil {
		return false, err
	}
	r.deps.Reviver.SpawnRevive(host, lost)
	return true, nil
}

func (r *Runner) ReconcileHostForRecheck(ctx context.Context, host string) error {
	if !r.ready() {
		return ErrNotReady
	}
	asked := time.Now()
	for {
		unlock, err := r.hostLock(ctx, host)
		if err != nil {
			return err
		}
		r.mu.Lock()
		last, seen := r.last[host]
		var wait time.Duration
		switch {
		case seen && !last.Before(asked):
			r.mu.Unlock()
			unlock()
			return nil
		case seen && time.Since(last) < r.immediateGap:
			wait = r.immediateGap - time.Since(last)
			if wait <= 0 {
				wait = time.Nanosecond
			}
		default:
			r.last[host] = time.Now()
		}
		r.mu.Unlock()
		if wait == 0 {
			lost, err := r.deps.Reconciler.ReconcileWithoutSweep(ctx, host)
			unlock()
			if err != nil {
				return err
			}
			r.deps.Reviver.SpawnRevive(host, lost)
			return nil
		}
		unlock()
		if !sleepCtx(ctx, wait) {
			return ctx.Err()
		}
	}
}

func (r *Runner) RequestImmediatePass(host string) {
	if !r.ready() {
		return
	}
	r.mu.Lock()
	if _, queued := r.queued[host]; queued {
		r.mu.Unlock()
		return
	}
	r.queued[host] = struct{}{}
	var wait time.Duration
	if t, ok := r.last[host]; ok {
		wait = r.immediateGap - time.Since(t)
	}
	r.mu.Unlock()
	if !r.tasks.spawn(func(ctx context.Context) {
		ok := sleepCtx(ctx, wait)
		r.mu.Lock()
		delete(r.queued, host)
		r.mu.Unlock()
		if !ok {
			return
		}
		if _, err := r.ReconcileHostThrottled(ctx, host); err != nil && ctx.Err() == nil {
			if r.deps.Hosts.HasSession(ctx, host) && r.deps.Hosts.Connected(ctx, host) {
				slog.Warn("immediate reconcile pass failed; trying again", "host", host, "error", err)
				r.ScheduleDeferredPass(host)
			}
		}
	}) {
		r.mu.Lock()
		delete(r.queued, host)
		r.mu.Unlock()
	}
}

func (r *Runner) ScheduleDeferredPass(host string) {
	if !r.ready() {
		return
	}
	r.mu.Lock()
	if _, pending := r.deferred[host]; pending {
		r.mu.Unlock()
		return
	}
	r.deferred[host] = struct{}{}
	r.mu.Unlock()
	if !r.tasks.spawn(func(ctx context.Context) {
		ok := sleepCtx(ctx, r.deferredDelay)
		r.mu.Lock()
		delete(r.deferred, host)
		r.mu.Unlock()
		if !ok {
			return
		}
		if err := r.ReconcileHost(ctx, host); err != nil && ctx.Err() == nil {
			if r.deps.Hosts.HasSession(ctx, host) && r.deps.Hosts.Connected(ctx, host) {
				slog.Warn("deferred reconcile pass failed; trying again", "host", host, "error", err)
				r.ScheduleDeferredPass(host)
			}
		}
	}) {
		r.mu.Lock()
		delete(r.deferred, host)
		r.mu.Unlock()
	}
}

type owedAfter struct {
	runs int64
	why  string
}

func (o *owedAfter) Error() string { return o.why }

func (r *Runner) runsSince(ctx context.Context, botID, since string) (int64, error) {
	var n int64
	err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		n, err = scanCount(ctx, q, sqlRunsSince, botID, since)
		return err
	})
	return n, err
}

func (r *Runner) owedAfter(ctx context.Context, botID, since string, fallback int64, why string) error {
	n, err := r.runsSince(ctx, botID, since)
	if err != nil {
		n = fallback
	}
	return &owedAfter{runs: n, why: why}
}

type liveBot struct {
	id, name, kind string
	autostart      int64
}

func (r *Runner) liveBots(ctx context.Context) ([]liveBot, error) {
	var out []liveBot
	err := r.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlLiveBots)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var b liveBot
			if err := rows.Scan(&b.id, &b.name, &b.kind, &b.autostart); err != nil {
				return err
			}
			out = append(out, b)
		}
		return rows.Err()
	})
	return out, err
}

func (r *Runner) autostartPass(ctx context.Context, host string, owed *map[string]int64, since string) bool {
	bots, err := r.liveBots(ctx)
	if err != nil {
		slog.Warn("autostart: cannot list bots; none started this pass, will try again", "host", host, "error", err)
		return false
	}
	still := map[string]int64{}
	for _, bot := range bots {
		if kinds.IsAPI(bot.kind) {
			continue
		}
		if bot.autostart != 1 {
			continue
		}
		own := int64(0)
		if *owed != nil {
			n, ok := (*owed)[bot.id]
			if !ok {
				continue
			}
			own = n
		}
		if err := r.autostartOne(ctx, host, bot, since, own); err != nil {
			slog.Warn("autostart: cannot tell whether this bot should start; will look again", "host", host, "bot", bot.name, "error", err)
			var o *owedAfter
			if errors.As(err, &o) {
				own = o.runs
			}
			still[bot.id] = own
		}
	}
	*owed = still
	return len(still) == 0
}

func (r *Runner) autostartOne(ctx context.Context, host string, bot liveBot, since string, ownRuns int64) error {
	var botHost string
	var active *db.Run
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		botHost, err = db.BotHost(ctx, q, bot.id)
		return err
	}); err != nil {
		return err
	}
	if botHost != host {
		return nil
	}
	fence, ok := r.deps.Hosts.Fence(ctx, host)
	if !ok {
		return errors.New("host gone")
	}
	if !r.deps.Hosts.Connected(ctx, host) {
		slog.Info("autostart skipped: host not connected", "bot", bot.name, "host", host)
		return errors.New("host is not connected")
	}
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		active, err = db.ActiveRun(ctx, q, bot.id)
		return err
	}); err != nil {
		return err
	}
	if active != nil {
		return nil
	}
	n, err := r.runsSince(ctx, bot.id, since)
	if err != nil {
		return err
	}
	if n > ownRuns {
		return nil
	}
	slog.Info("autostart", "bot", bot.name, "host", host)
	_, panicked, startErr := r.startIsolated(ctx, bot.id)
	if panicked != "" {
		return r.owedAfter(ctx, bot.id, since, ownRuns, panicked)
	}
	if startErr == nil {
		return nil
	}
	slog.Error("autostart failed", "bot", bot.name, "error", startErr)
	if !r.deps.Hosts.IsCurrent(ctx, fence) || !r.deps.Hosts.Connected(ctx, host) {
		return r.owedAfter(ctx, bot.id, since, ownRuns, "host disconnected while starting bot")
	}
	var lc *ports.LcError
	if errors.As(startErr, &lc) && (lc.Kind == ports.LcUpstream || lc.Kind == ports.LcUnavailable) {
		return r.owedAfter(ctx, bot.id, since, ownRuns, "autostart could not start the bot yet: "+lcDebug(startErr))
	}
	return nil
}

func (r *Runner) startIsolated(ctx context.Context, botID string) (runID, panicked string, err error) {
	defer func() {
		if p := recover(); p != nil {
			panicked = fmt.Sprintf("task panicked: %v", p)
		}
	}()
	runID, err = r.deps.Starter.StartBot(ctx, botID)
	return runID, "", err
}

type autostartClaim struct {
	r         *Runner
	host      string
	since     string
	completed bool
}

func (r *Runner) beginClaim(host string) (*autostartClaim, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.autostart[host]; exists {
		return nil, false
	}
	since, ok := r.since[host]
	if !ok {
		since = db.Now()
		r.since[host] = since
	}
	r.autostart[host] = AutostartInProgress
	return &autostartClaim{r: r, host: host, since: since}, true
}

func (c *autostartClaim) complete() {
	c.r.mu.Lock()
	c.r.autostart[c.host] = AutostartDone
	delete(c.r.since, c.host)
	c.r.mu.Unlock()
	c.completed = true
}

func (c *autostartClaim) drop() {
	if c.completed {
		return
	}
	c.r.mu.Lock()
	if c.r.autostart[c.host] == AutostartInProgress {
		delete(c.r.autostart, c.host)
	}
	c.r.mu.Unlock()
}

func (r *Runner) AutostartAfterReconcile(ctx context.Context, host string, reconciled bool) bool {
	if !r.ready() {
		return false
	}
	if !reconciled {
		slog.Warn("autostart skipped: reconcile did not succeed; will retry on the next successful connect", "host", host)
		return false
	}
	r.deps.Boot.RecoverRestartIntents(ctx, host)
	r.deps.Boot.RecoverDeleteIntents(ctx, host)
	r.deps.Boot.RecoverPromoteIntents(ctx, host)
	r.deps.Boot.RecoverRelocateIntents(ctx, host)
	claim, ok := r.beginClaim(host)
	if !ok {
		slog.Info("autostart already ran for this host in this daemon's lifetime; not restarting stopped bots", "host", host)
		return false
	}
	var owed map[string]int64
	if r.autostartPass(ctx, host, &owed, claim.since) {
		claim.complete()
	} else if !r.tasks.spawn(func(ctx context.Context) {
		defer claim.drop()
		for attempt := 0; ; attempt++ {
			if !sleepCtx(ctx, r.retryDelay(attempt)) {
				return
			}
			if r.autostartPass(ctx, host, &owed, claim.since) {
				slog.Info("autostart caught up", "host", host)
				claim.complete()
				return
			}
		}
	}) {
		claim.drop()
	}
	r.deps.Boot.ResumeAfterBoot(ctx, host)
	return true
}

func (r *Runner) RearmProgress(ctx context.Context) {
	if !r.ready() {
		return
	}
	if r.deps.Startup.Pass(ctx) {
		return
	}
	slog.Warn("startup recovery could not read everything it needs; retrying in the background until it can")
	r.tasks.spawn(func(ctx context.Context) {
		for attempt := 0; ; attempt++ {
			if !sleepCtx(ctx, r.retryDelay(attempt)) {
				return
			}
			if r.deps.Startup.Pass(ctx) {
				slog.Info("startup recovery caught up", "retries", attempt+1)
				return
			}
		}
	})
}
