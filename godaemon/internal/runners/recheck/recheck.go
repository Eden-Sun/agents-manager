package recheck

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	observe "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/recheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	HookWait      = 5 * time.Second
	ReconcileWait = 10 * time.Second
	LockWait      = 5 * time.Second
	Tick          = 100 * time.Millisecond
	DrainBudget   = 4 * time.Second
	localHost     = "local"
)

const (
	sqlBot          = "SELECT kind,deleted_at FROM bots WHERE id = ?"
	sqlBotHandedOff = "SELECT p.handed_off_to FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ?"
	sqlQueuedForBot = "SELECT EXISTS(SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status='queued')"
)

type Observer interface {
	Observe(ctx context.Context, bot observe.Bot, run db.Run) (observe.Observed, error)
}

type Hosts interface {
	Connected(ctx context.Context, host string) bool
	DrainRemote(ctx context.Context, host, bot string) error
}

type HookInbox interface {
	Wake()
}

type Reconciler interface {
	ReconcileHostForRecheck(ctx context.Context, host string) error
}

type Pollers interface {
	Has(run ports.RunID) bool
	ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
}

type Queue interface {
	ScheduleFlushQueued(bot ports.BotID)
}

type StatusEmitter interface {
	EmitBotStatus(ctx context.Context, bot string)
}

type Durations interface {
	Duration(run string) (lcaux.BackgroundDuration, bool)
}

type Echo interface {
	RestoreAgyEcho(ctx context.Context, host string, run db.Run, pane string)
}

type Warnings interface {
	Clear(run string) bool
}

type Runner struct {
	Store     *db.CoreStore
	Locks     ports.BotLock
	Observer  Observer
	Warnings  Warnings
	Hosts     Hosts
	HookInbox HookInbox
	Reconcile Reconciler
	Pollers   Pollers
	Queue     Queue
	Emit      StatusEmitter
	Jobs      Durations
	Echo      Echo

	HookWait      time.Duration
	ReconcileWait time.Duration
	LockWait      time.Duration
	Tick          time.Duration
	DrainBudget   time.Duration

	mu       sync.Mutex
	checking map[string]struct{}
}

func or(d, def time.Duration) time.Duration {
	if d == 0 {
		return def
	}
	return d
}

func busy() error { return ports.NewLcConflict("recheck_busy", map[string]any{"retryable": true}) }

func up(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func (r *Runner) claim(bot string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.checking == nil {
		r.checking = map[string]struct{}{}
	}
	if _, ok := r.checking[bot]; ok {
		return false
	}
	r.checking[bot] = struct{}{}
	return true
}

func (r *Runner) release(bot string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.checking, bot)
}

func (r *Runner) read(fn func(q db.CoreConn) error) error { return r.Store.Read(fn) }

func queryRow(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	return rows.Close()
}

func (r *Runner) refuseHandedOff(ctx context.Context, bot string) error {
	var to *string
	err := r.read(func(q db.CoreConn) error { return queryRow(ctx, q, sqlBotHandedOff, []any{bot}, &to) })
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("cannot tell whether bot `%s` was handed off: %v", bot, err), Cause: err}
	}
	if to == nil {
		return nil
	}
	return ports.NewLcConflict("handed_off", map[string]any{
		"bot_id": bot, "handed_off_to": *to,
		"message": fmt.Sprintf("這個專案已移交給 %s 的 daemon 管理，這裡不替它開、關、送 prompt 或操作 pane；要收回請先清掉專案的「已移交」。", *to),
	})
}

func (r *Runner) activeRun(ctx context.Context, bot string) (*db.Run, error) {
	var run *db.Run
	err := r.read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return run, err
}

func (r *Runner) Recheck(ctx context.Context, botID string) (core.RecheckResult, error) {
	var bot *db.Bot
	err := r.read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	})
	if err != nil {
		return core.RecheckResult{}, up(err)
	}
	if bot == nil || bot.DeletedAt != nil {
		return core.RecheckResult{}, &ports.LcError{Kind: ports.LcNotFound, Message: "bot"}
	}
	kind := bot.Kind
	if kinds.IsAPI(kind) {
		return core.RecheckResult{}, &ports.LcError{Kind: ports.LcUnprocessable, Body: map[string]any{"error": "recheck_requires_terminal"}}
	}
	if err := r.refuseHandedOff(ctx, botID); err != nil {
		return core.RecheckResult{}, err
	}
	run, err := r.activeRun(ctx, botID)
	if err != nil {
		return core.RecheckResult{}, up(err)
	}
	if run == nil {
		return core.RecheckResult{}, ports.NewLcConflict("no_active_run", nil)
	}
	if run.State != "running" {
		return core.RecheckResult{}, ports.NewLcConflict("run_not_running", map[string]any{"state": run.State})
	}
	if !r.claim(botID) {
		return core.RecheckResult{}, busy()
	}
	guard, ok := r.Locks.TryLockBot(ports.BotID(botID))
	if !ok {
		r.release(botID)
		return core.RecheckResult{}, busy()
	}
	guard.Unlock()
	defer r.release(botID)
	return r.claimed(ctx, observe.Bot{ID: botID, Kind: kind}, *run)
}

func (r *Runner) inFlight(ctx context.Context, run string) (*string, error) {
	t, err := observe.InFlightTurn(ctx, r.Store, run)
	if err != nil || t == nil {
		return nil, err
	}
	return &t.ID, nil
}

func (r *Runner) claimed(ctx context.Context, bot observe.Bot, before db.Run) (core.RecheckResult, error) {
	turn, err := r.inFlight(ctx, before.ID)
	if err != nil {
		return core.RecheckResult{}, up(err)
	}
	var host string
	if err := r.read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return core.RecheckResult{}, up(err)
	}
	if host != localHost {
		if !r.Hosts.Connected(ctx, host) {
			return core.RecheckResult{}, observe.HostUnavailable()
		}
		dctx, cancel := context.WithTimeout(ctx, or(r.DrainBudget, DrainBudget))
		err := r.Hosts.DrainRemote(dctx, host, bot.ID)
		cancel()
		if err != nil {
			return core.RecheckResult{}, observe.HostUnavailable()
		}
	}
	settled, err := r.hooksSettled(ctx, bot.ID)
	if err != nil {
		return core.RecheckResult{}, err
	}
	var observed *observe.Observed
	if settled {
		r.usualFlows(ctx, host, before, turn)
	} else {
		o := observe.FromFinding(observe.Finding{Outcome: observe.Working, Reason: "hook_activity"})
		observed = &o
	}
	if bot.Kind == "agy" && before.PaneID != nil && strings.TrimSpace(*before.PaneID) != "" {
		r.Echo.RestoreAgyEcho(ctx, host, before, *before.PaneID)
	}
	return r.report(ctx, bot, before, turn, observed)
}

func (r *Runner) hooksSettled(ctx context.Context, bot string) (bool, error) {
	deadline := time.Now().Add(or(r.HookWait, HookWait))
	for {
		pending, err := observe.HookPending(ctx, r.Store, bot)
		if err != nil {
			return false, up(err)
		}
		if !pending {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
		r.HookInbox.Wake()
		select {
		case <-time.After(or(r.Tick, Tick)):
		case <-ctx.Done():
			return false, up(ctx.Err())
		}
	}
}

func (r *Runner) usualFlows(ctx context.Context, host string, run db.Run, turn *string) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if p := recover(); p != nil {
				slog.Warn("recheck: reconcile pass panicked", "host", host, "error", p)
			}
		}()
		if err := r.Reconcile.ReconcileHostForRecheck(ctx, host); err != nil {
			slog.Warn("recheck: reconcile pass failed", "host", host, "error", err)
		}
		if turn != nil {
			r.rearmMissingPoller(ctx, run, *turn)
		}
	}()
	select {
	case <-done:
	case <-time.After(or(r.ReconcileWait, ReconcileWait)):
		slog.Info("recheck: reconcile pass is still running", "host", host)
	}
}

func (r *Runner) rearmMissingPoller(ctx context.Context, run db.Run, turn string) {
	guard, err := r.Locks.LockBot(ctx, ports.BotID(run.BotID))
	if err != nil {
		return
	}
	defer guard.Unlock()
	now, err := r.activeRun(ctx, run.BotID)
	sameRun := err == nil && now != nil && now.ID == run.ID && now.State == "running"
	t, err := observe.InFlightTurn(ctx, r.Store, run.ID)
	sameTurn := err == nil && t != nil && t.ID == turn && t.Delivery == "ok"
	if sameRun && sameTurn && !r.Pollers.Has(ports.RunID(run.ID)) {
		r.Pollers.ArmProgress(ctx, ports.RunID(run.ID), ports.BotID(run.BotID), ports.TurnID(turn))
	}
}

func status(run *db.Run) core.RecheckStatus {
	return core.RecheckStatus{State: run.State, AgentStatus: run.AgentStatus}
}

func eqPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (r *Runner) report(ctx context.Context, bot observe.Bot, before db.Run, turnBefore *string, given *observe.Observed) (core.RecheckResult, error) {
	lctx, cancel := context.WithTimeout(ctx, or(r.LockWait, LockWait))
	guard, err := r.Locks.LockBot(lctx, ports.BotID(bot.ID))
	cancel()
	if err != nil {
		return core.RecheckResult{}, busy()
	}
	locked := true
	unlock := func() {
		if locked {
			locked = false
			guard.Unlock()
		}
	}
	defer unlock()
	run, err := observe.RunByID(ctx, r.Store, before.ID)
	if err != nil {
		return core.RecheckResult{}, up(err)
	}
	if run == nil {
		return core.RecheckResult{}, observe.TargetChanged()
	}
	active, err := r.activeRun(ctx, bot.ID)
	if err != nil {
		return core.RecheckResult{}, up(err)
	}
	if active != nil && active.ID != run.ID {
		return core.RecheckResult{}, observe.TargetChanged()
	}
	var observed observe.Observed
	switch {
	case given != nil:
		observed = *given
	case run.State != "running":
		observed = observe.FromFinding(observe.Finding{Outcome: observe.PaneGone, Reason: "pane_gone"})
	default:
		if observed, err = r.Observer.Observe(ctx, bot, *run); err != nil {
			return core.RecheckResult{}, err
		}
	}
	after, err := observe.RunByID(ctx, r.Store, run.ID)
	if err != nil {
		return core.RecheckResult{}, up(err)
	}
	if after == nil {
		return core.RecheckResult{}, observe.TargetChanged()
	}
	turn, err := r.inFlight(ctx, run.ID)
	if err != nil {
		return core.RecheckResult{}, up(err)
	}
	outcome, reason := observed.Finding.Outcome, observed.Finding.Reason
	if outcome == observe.Idle && (after.AgentStatus != "idle" || turn != nil) {
		outcome, reason = observe.Working, "status_unconfirmed"
	}
	queued, warning := false, false
	if outcome == observe.Idle {
		warning = r.Warnings.Clear(run.ID)
		if err := r.read(func(q db.CoreConn) error { return queryRow(ctx, q, sqlQueuedForBot, []any{bot.ID}, &queued) }); err != nil {
			return core.RecheckResult{}, up(err)
		}
		r.Queue.ScheduleFlushQueued(ports.BotID(bot.ID))
	}
	unlock()
	if warning {
		r.Emit.EmitBotStatus(ctx, bot.ID)
	}
	out := core.RecheckResult{
		RunID:   run.ID,
		Outcome: string(outcome),
		Reason:  reason,
		TurnID:  turn,
		Changed: core.RecheckChanges{
			Status:          before.State != after.State || before.AgentStatus != after.AgentStatus,
			Turn:            turnBefore != nil && !eqPtr(turn, turnBefore),
			ComposerWarning: warning,
		},
		Before:          status(&before),
		After:           status(after),
		QueuedScheduled: queued,
		BackgroundJobs:  observed.BackgroundJobs,
		ScreenSummary:   observed.ScreenSummary,
	}
	if outcome == observe.Background {
		d, _ := r.Jobs.Duration(run.ID)
		secs := d.Secs
		out.BackgroundSecs, out.BackgroundStuck = &secs, d.Stuck
	}
	if after.State == "running" && (outcome == observe.PaneGone || reason == "missing_composer") {
		restart := "restart"
		out.Suggest = &restart
	}
	return out, nil
}
