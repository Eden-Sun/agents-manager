package main

import (
	"context"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agyscreen"
	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agybusy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	observe "github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/recheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/recheck"
)

type apiRecheckWiring struct {
	warnings *observe.ComposerWarnings
	runner   *recheck.Runner
}

func wireAPIRecheck(c *core) error {
	warnings, env := observe.NewComposerWarnings(), recheckEnv{c}
	runner, err := recheck.New(recheck.Deps{
		Store: c.store, Locks: c.rt.BotLock, Tasks: c.rt.BgTasks, Lifetime: c.lifetime(), Host: env, Warnings: warnings, Jobs: c.lcRun.counts,
		Observer: &observe.Observer{
			Store: c.store, Clients: env, Agy: env, Jobs: env,
			Screens: observe.DefaultScreens{ClaudeParser: c.rt.CaptureParser, Agy: env, Claude: env, Compacting: c.lcObs.compacting, Clock: c.rt.Clock},
		},
	})
	if err != nil {
		return err
	}
	c.api.recheck = apiRecheckWiring{warnings: warnings, runner: runner}
	c.lcRun.peers.ComposerWarning = warnings.ComposerWarning
	c.lcSend.peers.MarkComposerWarning = warnings.MarkComposerWarning
	c.lcSend.peers.ClearComposerWarning = func(ctx context.Context, turn ports.TurnID) {
		warnings.ClearAfterDelivery(ctx, c.store, botStatusEmitter{c}, turn)
	}
	return nil
}

type apiRechecks struct{ c *core }

var _ apicore.Rechecker = apiRechecks{}

func (a apiRechecks) Recheck(ctx context.Context, bot string) (apicore.RecheckResult, error) {
	r, err := a.c.api.recheck.runner.Recheck(ctx, bot)
	if err != nil {
		return apicore.RecheckResult{}, apiUpstream(err)
	}
	out := apicore.RecheckResult{
		RunID: r.RunID, Outcome: string(r.Outcome), Reason: r.Reason, TurnID: r.TurnID, Changed: apicore.RecheckChanges(r.Changed),
		Before: apicore.RecheckStatus(r.Before), After: apicore.RecheckStatus(r.After), QueuedScheduled: r.QueuedScheduled,
		BackgroundJobs: r.BackgroundJobs, BackgroundSecs: r.BackgroundSecs, BackgroundStuck: r.BackgroundStuck, Suggest: r.Suggest,
	}
	if r.ScreenSummary != nil {
		out.ScreenSummary = &r.ScreenSummary
	}
	return out, nil
}

type recheckEnv struct{ c *core }

var (
	_ recheck.Host           = recheckEnv{}
	_ observe.Clients        = recheckEnv{}
	_ observe.Agy            = recheckEnv{}
	_ observe.Jobs           = recheckEnv{}
	_ observe.AgyDialogs     = recheckEnv{}
	_ observe.ClaudeEvidence = recheckEnv{}
)

func (e recheckEnv) Ready(ctx context.Context, bot db.Bot) error {
	c := e.c
	need := []string{"Reconcile", "Poller"}
	switch bot.Kind {
	case "claude", kinds.MuseClaude:
		if _, err := c.lcObs.hooks.runtime(); err != nil {
			return apiPortMissing("lcObs.hooks")
		}
	case "agy":
		need = append(need, "AgyBusy", "RestoreAgyEcho")
	}
	if c.rt.HostRuntime == nil {
		return apiPortMissing("rt.HostRuntime")
	}
	if c.events.runtime == nil || c.events.runtime.worker == nil {
		return apiPortMissing("events.runtime")
	}
	if err := firstErr(
		func() error { return c.apiRunGate(need...) },
		func() error { return c.apiSendGate(deliveryNeeds(bot.Kind)...) },
		c.apiStatusGate,
	); err != nil {
		return err
	}
	var host string
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		return apiUpstream(err)
	}
	if host != hosts.LocalHost && c.events.in.RemoteDrain == nil {
		return apiPortMissing("events.in.RemoteDrain")
	}
	return nil
}

func (e recheckEnv) RefuseHandedOff(ctx context.Context, bot ports.BotID) error {
	return e.c.lcSend.send.RefuseHandedOff(ctx, bot)
}

func (e recheckEnv) HostConnected(_ context.Context, host string) bool {
	s := e.c.hosts.sessions
	session, ok := s.SessionForHost(host)
	return ok && s.SessionConnected(host, session)
}

func (e recheckEnv) DrainRemote(ctx context.Context, host, bot string) error {
	_, err := e.c.events.in.RemoteDrain.DrainCoalesced(ctx, host, bot)
	return err
}

func (e recheckEnv) WakeHookInbox() { e.c.events.runtime.worker.Wake() }

func (e recheckEnv) ReconcileHost(ctx context.Context, host string) error {
	if r := e.c.reconcileRunner(); r != nil {
		return r.ReconcileHostForRecheck(ctx, host)
	}
	return apiPortMissing("reconcile.Runner")
}

func (e recheckEnv) ProgressArmed(run ports.RunID) bool {
	return e.c.lcRun.peers.Poller().Pollers().Has(run)
}

func (e recheckEnv) ArmProgress(_ context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	e.c.lcRun.peers.Poller().ArmProgress(e.c.lifetime(), run, bot, turn)
}

func (e recheckEnv) RestoreAgyEcho(ctx context.Context, run db.Run, pane string) {
	client, err := e.c.lcSend.send.RecheckClient(ctx, run)
	if err != nil {
		slog.Debug("recheck: no herdr client for the agy echo restore", "run", run.ID, "error", err)
		return
	}
	fence, session := client.Target()
	e.c.lcRun.peers.RestoreAgyEcho(ctx, fence, session, pane)
}

func (e recheckEnv) ScheduleFlushQueued(bot ports.BotID) {
	e.c.lcSend.send.Queue.ScheduleFlushQueued(bot)
}

func (e recheckEnv) EmitBotStatus(ctx context.Context, bot string) {
	botStatusEmitter(e).EmitBotStatus(ctx, bot)
}

func (e recheckEnv) ClientForRun(ctx context.Context, run db.Run) (observe.Client, error) {
	client, err := e.c.lcSend.send.RecheckClient(ctx, run)
	if err != nil {
		return nil, err
	}
	return client, nil
}

func (e recheckEnv) agyBusy() *agybusy.Tracker {
	if get := e.c.lcRun.peers.AgyBusy; get != nil {
		return get()
	}
	return nil
}

func (e recheckEnv) LiveState(run ports.RunID) (agybusy.LiveState, bool) {
	if t := e.agyBusy(); t != nil {
		return t.LiveState(run)
	}
	return agybusy.LiveState{}, false
}

func (e recheckEnv) IsHeldStored(ctx context.Context, run db.Run, turn ports.TurnID) (bool, error) {
	if t := e.agyBusy(); t != nil {
		return t.IsHeldStored(ctx, run, turn)
	}
	return false, apiPortMissing("lcRun.peers.AgyBusy")
}

func (e recheckEnv) Known(run string) (uint32, bool) { return e.c.lcRun.counts.Known(run) }

func (e recheckEnv) HookJobs(run string) uint32 { return e.c.lcObs.hookJobs.HookJobs(run) }

func (e recheckEnv) BlockingDialog(screen string) (string, bool) {
	dialog := e.c.lcSend.peers.AgyDialog
	if dialog == nil {
		return "agy_dialog_unreadable", true
	}
	reason, _, ok := dialog(screen)
	return reason, ok
}

func (recheckEnv) ShortcutsHelpOpen(screen string) bool { return agyscreen.ShortcutsHelpOpen(screen) }

func (recheckEnv) FeedbackSurveyOpen(screen string) bool {
	return agyscreen.FeedbackSurveyOpen(screen)
}

func (e recheckEnv) ClaudeIdleEvidence(run ports.RunID, screen *string, background *uint32) observed.Evidence {
	rt, err := e.c.lcObs.hooks.runtime()
	if err != nil {
		return observed.EvidenceUnknown
	}
	return rt.tracker.ClaudeIdleEvidence(run, screen, background)
}
