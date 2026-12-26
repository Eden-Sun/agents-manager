package recheck

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	observe "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/recheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	DrainBudget       = 4 * time.Second
	HookWait          = 5 * time.Second
	ReconcileWait     = 10 * time.Second
	LockWait          = 5 * time.Second
	MaxReconcileTasks = 8
	tick              = 100 * time.Millisecond
)

const queuedSQL = "SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status='queued')"

type Observer interface {
	Observe(ctx context.Context, bot observe.Bot, run db.Run) (observe.Observed, error)
}

type Warnings interface {
	Clear(run string) bool
}

type Durations interface {
	Duration(run string) (lcaux.BackgroundDuration, bool)
}

type Host interface {
	Ready(ctx context.Context, bot db.Bot) error
	RefuseHandedOff(ctx context.Context, bot ports.BotID) error
	HostConnected(ctx context.Context, host string) bool
	DrainRemote(ctx context.Context, host, bot string) error
	WakeHookInbox()
	ReconcileHost(ctx context.Context, host string) error
	ProgressArmed(run ports.RunID) bool
	ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	RestoreAgyEcho(ctx context.Context, run db.Run, pane string)
	ScheduleFlushQueued(bot ports.BotID)
	EmitBotStatus(ctx context.Context, bot string)
}

type Deps struct {
	Store    *db.CoreStore
	Locks    ports.BotLock
	Tasks    ports.BgTasks
	Lifetime context.Context
	Host     Host
	Observer Observer
	Warnings Warnings
	Jobs     Durations
}

type Changes struct{ Status, Turn, ComposerWarning bool }

type Status struct{ State, AgentStatus string }

type Result struct {
	RunID           string
	Outcome         observe.Outcome
	Reason          string
	TurnID          *string
	Changed         Changes
	Before          Status
	After           Status
	QueuedScheduled bool
	BackgroundJobs  uint32
	BackgroundSecs  *int64
	BackgroundStuck bool
	ScreenSummary   []string
	Suggest         *string
}

type Runner struct {
	d              Deps
	mu             sync.Mutex
	checking       map[string]struct{}
	reconcileSlots chan struct{}
}

func New(d Deps) (*Runner, error) {
	if d.Store == nil || d.Locks == nil || d.Tasks == nil || d.Lifetime == nil || d.Host == nil || d.Observer == nil || d.Warnings == nil || d.Jobs == nil {
		return nil, errors.New("recheck.New：Deps 的欄位全部必填")
	}
	return &Runner{d: d, checking: map[string]struct{}{}, reconcileSlots: make(chan struct{}, MaxReconcileTasks)}, nil
}

func (r *Runner) claim(bot string) (func(), bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, held := r.checking[bot]; held {
		return nil, false
	}
	r.checking[bot] = struct{}{}
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.checking, bot)
	}, true
}

func busy() error { return ports.NewLcConflict("recheck_busy", map[string]any{"retryable": true}) }

func up(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func statusOf(run db.Run) Status { return Status{State: run.State, AgentStatus: run.AgentStatus} }

func turnID(t *db.Turn) *string {
	if t == nil {
		return nil
	}
	return &t.ID
}

func same(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (r *Runner) activeRun(ctx context.Context, bot string) (run *db.Run, err error) {
	err = r.d.Store.Read(func(q db.CoreConn) error {
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return run, err
}

func (r *Runner) Recheck(ctx context.Context, botID string) (Result, error) {
	var bot *db.Bot
	if err := r.d.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	}); err != nil {
		return Result{}, up(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return Result{}, &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	}
	if kinds.IsAPI(bot.Kind) {
		return Result{}, &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{"error": "recheck_requires_terminal"}}
	}
	if err := r.d.Host.RefuseHandedOff(ctx, ports.BotID(botID)); err != nil {
		return Result{}, err
	}
	run, err := r.activeRun(ctx, botID)
	if err != nil {
		return Result{}, up(err)
	}
	if run == nil {
		return Result{}, ports.NewLcConflict("no_active_run", nil)
	}
	if run.State != "running" {
		return Result{}, ports.NewLcConflict("run_not_running", map[string]any{"state": run.State})
	}
	if err := r.d.Host.Ready(ctx, *bot); err != nil {
		return Result{}, err
	}
	release, ok := r.claim(botID)
	if !ok {
		return Result{}, busy()
	}
	defer release()
	guard, ok := r.d.Locks.TryLockBot(ports.BotID(botID))
	if !ok {
		return Result{}, busy()
	}
	guard.Unlock()
	return r.claimed(ctx, *bot, *run)
}

func (r *Runner) claimed(ctx context.Context, bot db.Bot, before db.Run) (Result, error) {
	inFlight, err := observe.InFlightTurn(ctx, r.d.Store, before.ID)
	if err != nil {
		return Result{}, up(err)
	}
	turn := turnID(inFlight)
	var host string
	if err := r.d.Store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return Result{}, up(err)
	}
	if host != hosts.LocalHost {
		if !r.d.Host.HostConnected(ctx, host) {
			return Result{}, observe.HostUnavailable()
		}
		if err := r.drain(ctx, host, bot.ID); err != nil {
			slog.Debug("recheck: remote hook drain failed", "bot", bot.ID, "host", host, "error", err)
			return Result{}, observe.HostUnavailable()
		}
	}
	settled, err := r.hooksSettled(ctx, bot.ID)
	if err != nil {
		return Result{}, err
	}
	var seen *observe.Observed
	if settled {
		r.usualFlows(ctx, host, before, turn)
	} else {
		o := observe.FromFinding(observe.Finding{Outcome: observe.Working, Reason: "hook_activity"})
		seen = &o
	}
	if bot.Kind == "agy" && before.PaneID != nil && strings.TrimSpace(*before.PaneID) != "" {
		r.d.Host.RestoreAgyEcho(ctx, before, *before.PaneID)
	}
	return r.report(ctx, bot, before, turn, seen)
}

func (r *Runner) drain(ctx context.Context, host, bot string) error {
	ctx, cancel := context.WithTimeout(ctx, DrainBudget)
	defer cancel()
	return r.d.Host.DrainRemote(ctx, host, bot)
}

func (r *Runner) hooksSettled(ctx context.Context, bot string) (bool, error) {
	deadline := time.Now().Add(HookWait)
	for {
		pending, err := observe.HookPending(ctx, r.d.Store, bot)
		if err != nil {
			return false, up(err)
		}
		if !pending {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
		r.d.Host.WakeHookInbox()
		select {
		case <-ctx.Done():
			return false, up(ctx.Err())
		case <-time.After(tick):
		}
	}
}

func (r *Runner) usualFlows(ctx context.Context, host string, run db.Run, turn *string) {
	select {
	case r.reconcileSlots <- struct{}{}:
	default:
		slog.Info("recheck: reconcile concurrency limit reached; skipping background pass", "host", host)
		return
	}
	done := make(chan struct{})
	r.d.Tasks.Go(r.d.Lifetime, "recheck-reconcile", func(ctx context.Context) {
		defer func() { <-r.reconcileSlots }()
		defer close(done)
		if err := r.d.Host.ReconcileHost(ctx, host); err != nil {
			slog.Warn("recheck: reconcile pass failed", "host", host, "error", err)
		}
		if turn != nil {
			r.rearmMissingPoller(ctx, run, *turn)
		}
	})
	timer := time.NewTimer(ReconcileWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-timer.C:
		slog.Info("recheck: reconcile pass is still running", "host", host)
	}
}

func (r *Runner) rearmMissingPoller(ctx context.Context, run db.Run, turn string) {
	guard, err := r.d.Locks.LockBot(ctx, ports.BotID(run.BotID))
	if err != nil {
		slog.Debug("recheck: could not lock the bot to re-arm its progress poller", "bot", run.BotID, "error", err)
		return
	}
	defer guard.Unlock()
	now, err := r.activeRun(ctx, run.BotID)
	if err != nil || now == nil || now.ID != run.ID || now.State != "running" {
		return
	}
	open, err := observe.InFlightTurn(ctx, r.d.Store, run.ID)
	if err != nil || open == nil || open.ID != turn || open.Delivery != "ok" {
		return
	}
	if !r.d.Host.ProgressArmed(ports.RunID(run.ID)) {
		r.d.Host.ArmProgress(ctx, ports.RunID(run.ID), ports.BotID(run.BotID), ports.TurnID(turn))
	}
}

func (r *Runner) hasQueued(ctx context.Context, bot string) (queued bool, err error) {
	err = r.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, queuedSQL, bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&queued)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return queued, err
}

func (r *Runner) lock(ctx context.Context, bot string) (ports.BotLockGuard, error) {
	ctx, cancel := context.WithTimeout(ctx, LockWait)
	defer cancel()
	return r.d.Locks.LockBot(ctx, ports.BotID(bot))
}

func (r *Runner) report(ctx context.Context, bot db.Bot, before db.Run, turnBefore *string, seen *observe.Observed) (Result, error) {
	out, err := r.settleLocked(ctx, bot, before, turnBefore, seen)
	if err != nil {
		return Result{}, err
	}
	if out.Changed.ComposerWarning {
		r.d.Host.EmitBotStatus(ctx, bot.ID)
	}
	if out.Outcome == observe.Background {
		d, _ := r.d.Jobs.Duration(out.RunID)
		out.BackgroundSecs, out.BackgroundStuck = &d.Secs, d.Stuck
	}
	return out, nil
}

func (r *Runner) settleLocked(ctx context.Context, bot db.Bot, before db.Run, turnBefore *string, seen *observe.Observed) (Result, error) {
	guard, err := r.lock(ctx, bot.ID)
	if err != nil {
		return Result{}, busy()
	}
	defer guard.Unlock()
	return r.settle(ctx, bot, before, turnBefore, seen)
}

func (r *Runner) settle(ctx context.Context, bot db.Bot, before db.Run, turnBefore *string, seen *observe.Observed) (Result, error) {
	run, err := observe.RunByID(ctx, r.d.Store, before.ID)
	if err != nil {
		return Result{}, up(err)
	}
	if run == nil {
		return Result{}, observe.TargetChanged()
	}
	active, err := r.activeRun(ctx, bot.ID)
	if err != nil {
		return Result{}, up(err)
	}
	if active != nil && active.ID != run.ID {
		return Result{}, observe.TargetChanged()
	}
	var observed observe.Observed
	switch {
	case seen != nil:
		observed = *seen
	case run.State != "running":
		observed = observe.FromFinding(observe.Finding{Outcome: observe.PaneGone, Reason: "pane_gone"})
	default:
		if observed, err = r.d.Observer.Observe(ctx, observe.Bot{ID: bot.ID, Kind: bot.Kind}, *run); err != nil {
			return Result{}, err
		}
	}
	after, err := observe.RunByID(ctx, r.d.Store, run.ID)
	if err != nil {
		return Result{}, up(err)
	}
	if after == nil {
		return Result{}, observe.TargetChanged()
	}
	open, err := observe.InFlightTurn(ctx, r.d.Store, run.ID)
	if err != nil {
		return Result{}, up(err)
	}
	turn, finding := turnID(open), observed.Finding
	if finding.Outcome == observe.Idle && (after.AgentStatus != "idle" || turn != nil) {
		finding = observe.Finding{Outcome: observe.Working, Reason: "status_unconfirmed"}
	}
	out := Result{
		RunID: run.ID, Outcome: finding.Outcome, Reason: finding.Reason, TurnID: turn,
		Changed: Changes{
			Status: before.State != after.State || before.AgentStatus != after.AgentStatus,
			Turn:   turnBefore != nil && !same(turn, turnBefore),
		},
		Before: statusOf(before), After: statusOf(*after),
		BackgroundJobs: observed.BackgroundJobs, ScreenSummary: observed.ScreenSummary,
	}
	if finding.Outcome == observe.Idle {
		out.Changed.ComposerWarning = r.d.Warnings.Clear(run.ID)
		if out.QueuedScheduled, err = r.hasQueued(ctx, bot.ID); err != nil {
			return Result{}, up(err)
		}
		r.d.Host.ScheduleFlushQueued(ports.BotID(bot.ID))
	}
	if after.State == "running" && (finding.Outcome == observe.PaneGone || finding.Reason == "missing_composer") {
		restart := "restart"
		out.Suggest = &restart
	}
	return out, nil
}
