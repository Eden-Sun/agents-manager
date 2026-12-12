package main

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/drafts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/identityfence"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/panelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/probews"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/paneidentity"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
)

const (
	paneScannerLoopName = "pane-scanner"
	paneGoneLoopName    = "autostart-pane-gone"

	stepAdoptIntents     = 60
	stepLocalReconcile   = 90
	stepRearmProgress    = 100
	stepLocalAutostart   = 200
	localAutostartTask   = "autostart after startup"
	reasonDeletedOffline = "the bot was deleted while its host was unreachable"
)

type reconcileRun struct {
	runner  *reconcile.Runner
	reviver *reconcile.AutostartReviver
	retire  *reconcile.ChildRetire
	panes   *reconcile.Panes
	scan    *reconcile.PaneScan
	live    *panelive.Cache
	restart *reconcile.IntentRecovery
	deletes *reconcile.DeleteRecovery
	promote *reconcile.PromoteRecovery
}

type heldBot struct{ id ports.BotID }

func (h heldBot) BotID() ports.BotID { return h.id }
func (heldBot) Held() bool           { return true }
func (heldBot) Unlock()              {}

type reconcileWorld struct {
	c    *core
	live *panelive.Cache
}

func (w *reconcileWorld) activeRun(ctx context.Context, bot string) (run *db.Run, err error) {
	err = w.c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.ActiveRun(ctx, q, bot)
		return err
	})
	return run, err
}

func (w *reconcileWorld) HerdrMaintenanceActive(ctx context.Context) (bool, error) {
	if w.c.maint.svc == nil {
		return false, runnersUnwired("herdrmaint.Service")
	}
	return w.c.maint.svc.HerdrMaintenanceActive(ctx)
}

func (w *reconcileWorld) Owned(ctx context.Context, host string) (*sharedOwned, bool, error) {
	shared, err := w.c.sharedHost(host)
	if err != nil || !shared {
		return nil, false, err
	}
	owned, err := loadSharedOwned(ctx, w.c.store, host)
	return owned, true, err
}

func (w *reconcileWorld) StartBot(ctx context.Context, bot string) (string, error) {
	s := w.c.lcRun.start
	if s == nil {
		return "", runnersUnwired("start.Service")
	}
	return s.StartBot(ctx, bot)
}

func (w *reconcileWorld) StartBotLocked(ctx context.Context, _ ports.BotLockGuard, bot string) (string, error) {
	s := w.c.lcRun.start
	if s == nil {
		return "", runnersUnwired("start.Service")
	}
	return s.StartBotLockedWith(ctx, bot, ports.StartOpts{})
}

func (w *reconcileWorld) ResumeRestartLocked(ctx context.Context, bot string, opts ports.StartOpts, fromRun *string) error {
	s := w.c.lcRun.start
	if s == nil {
		return runnersUnwired("start.Service")
	}
	return s.ResumeRestartLocked(ctx, bot, opts, fromRun)
}

func (w *reconcileWorld) ResumeCredentialRotationLocked(ctx context.Context, bot string, opts ports.StartOpts, run string) error {
	s := w.c.lcRun.start
	if s == nil {
		return runnersUnwired("start.Service")
	}
	return s.ResumeCredentialRotationLocked(ctx, bot, opts, run)
}

func (w *reconcileWorld) RecoverRestartIntents(ctx context.Context, host string) {
	w.c.run.reconcile.restart.RecoverHost(ctx, host)
}

func (w *reconcileWorld) RecoverDeleteIntents(ctx context.Context, host string) {
	w.c.run.reconcile.deletes.RecoverHost(ctx, host)
}

func (w *reconcileWorld) RecoverPromoteIntents(ctx context.Context, host string) {
	w.c.run.reconcile.promote.RecoverHost(ctx, host)
}

func (w *reconcileWorld) ResumeAfterBoot(ctx context.Context, host string) {
	if s := w.c.lcRun.start; s != nil {
		s.ResumeAfterBoot(ctx, host)
		return
	}
	runnerHookUnwired("resume after boot", "host", host)
}

func (w *reconcileWorld) AutostartStatus(host string) reconcile.AutostartStatus {
	if r := w.c.run.reconcile.runner; r != nil {
		return r.AutostartStatus(host)
	}
	return reconcile.AutostartNotRun
}

func (w *reconcileWorld) ScheduleDeferredPass(host string) {
	if r := w.c.run.reconcile.runner; r != nil {
		r.ScheduleDeferredPass(host)
	}
}

func (w *reconcileWorld) EmitBotStatus(ctx context.Context, bot string) {
	liveIO{w.c}.emitStatus(ctx, bot)
}

func (w *reconcileWorld) HasOpenRestartForRun(ctx context.Context, host, bot, run string) (bool, error) {
	return runnerOpenRestart(ctx, w.c.store, host, bot, run)
}

func (w *reconcileWorld) ClaudeWorkingReport(ctx context.Context, run db.Run) observed.Report {
	if w.c.lcObs.hooks == nil {
		return observed.ReportUnknown
	}
	report, err := w.c.lcObs.hooks.ClaudeWorkingReport(ctx, run)
	if err != nil {
		return observed.ReportUnknown
	}
	return report
}

func (w *reconcileWorld) MarkRunExited(ctx context.Context, run, reason string) queue.RunExit {
	if s := w.c.lcSend.send; s != nil && s.Queue != nil {
		exit, _ := s.Queue.MarkRunExited(ctx, run, reason)
		return exit
	}
	runnerHookUnwired("queue.MarkRunExited", "run", run, "reason", reason)
	return queue.ExitNotRecorded
}

func (w *reconcileWorld) SweepStuckTurns(_ context.Context, host string) {
	runnerHookUnwired(gapStuckTurns, "host", host)
}

func (w *reconcileWorld) WatchPane(_ context.Context, host, session, pane string) {
	if r := w.c.events.runtime; r != nil {
		r.WatchPane(host, session, pane)
		return
	}
	runnerHookUnwired(gapPaneWatch, "host", host, "pane", pane)
}

func (w *reconcileWorld) UnwatchPane(_ context.Context, host, session, pane string) {
	if r := w.c.events.registry; r != nil {
		r.Unwatch(paneKey(host, session, pane))
	}
}

func (w *reconcileWorld) ScheduleCodexNoticeCapture(bot, run string) {
	if f := w.c.lcRun.peers.ScheduleCodexNoticeCapture; f != nil {
		f(bot, run)
		return
	}
	runnerHookUnwired(gapCodexNotice, "bot", bot, "run", run)
}

func (w *reconcileWorld) SpawnAdoptedCapture(run, bot string) {
	if f := w.c.lcRun.peers.StartChildOps; f != nil {
		if ops := f(); ops != nil {
			ops.SpawnAdoptedCapture(run, bot)
			return
		}
	}
	runnerHookUnwired(gapAdoptedCapture, "bot", bot, "run", run)
}

func (w *reconcileWorld) SpawnDetectGithubHost(host string) {
	if w.c.projects.scan.Detector == nil {
		runnerHookUnwired("github host detect", "host", host)
		return
	}
	w.c.projects.scan.SpawnDetectGithubHost(host)
}

func (w *reconcileWorld) HandoffFootprint(ctx context.Context, host, session string) (reconcile.AgentCover, error) {
	fp, err := w.footprint(ctx, host, session)
	if err != nil {
		return nil, err
	}
	return fp, nil
}

func (w *reconcileWorld) footprint(ctx context.Context, host, session string) (*sharedOwned, error) {
	hostSession, ok := w.c.hosts.sessions.SessionForHost(host)
	if !ok {
		hostSession = session
	}
	return loadHandoffFootprint(ctx, w.c.store, host, session, hostSession)
}

func (w *reconcileWorld) Shared(ctx context.Context, host string) (reconcile.SharedOwned, bool, error) {
	owned, shared, err := w.Owned(ctx, host)
	if err != nil || !shared {
		return nil, shared, err
	}
	return owned, true, nil
}

func (w *reconcileWorld) ScanPanesSnapshot(ctx context.Context, host string, snapshot json.RawMessage) (bool, int, error) {
	return w.c.run.reconcile.scan.ScanPanesSnapshot(ctx, host, snapshot)
}

func (w *reconcileWorld) GCPanes(ctx context.Context, host string) (int, error) {
	return w.c.run.reconcile.scan.GCPanes(ctx, host)
}

func (w *reconcileWorld) NotifyUnownedAndOrphans(ctx context.Context, host string) error {
	return w.c.run.reconcile.scan.NotifyUnownedAndOrphans(ctx, host)
}

func (w *reconcileWorld) CorrectRuntimeFromScreen(ctx context.Context, run, text string) bool {
	return w.c.run.probes.live.CorrectRuntimeFromScreen(ctx, run, text)
}

func (w *reconcileWorld) ClaudeDefaultEffort(ctx context.Context, host string, identity *string, alias string) (string, error) {
	return w.c.run.models.ClaudeDefaultEffort(ctx, host, identity, alias)
}

func (w *reconcileWorld) InsertSystemMessage(ctx context.Context, conversation, message string) error {
	if f := w.c.lcRun.peers.Messages; f != nil {
		if s := f(); s != nil {
			_, err := s.Insert(ctx, messages.NewMessage{ConversationID: conversation, Role: "system", Content: message, Source: "system"})
			return err
		}
	}
	return runnersUnwired("messages.Service")
}

func (w *reconcileWorld) Admit(_ context.Context, host, kind, identity string) (func(), bool) {
	release := identityfence.Admit(host, kind, &identity)
	if release == nil {
		return func() {}, false
	}
	return release, true
}

func (w *reconcileWorld) ClearKeys(ctx context.Context, keys []string) {
	drafts.ClearKeys(ctx, w.c.store, w.c.bus, keys)
}

func (w *reconcileWorld) ClearDrafts(ctx context.Context, keys []string) { w.ClearKeys(ctx, keys) }

func (w *reconcileWorld) ScheduleRetentionAfterDelete() {
	retention := w.c.apibot.retention
	if retention == nil {
		runnerHookUnwired("API retention after delete")
		return
	}
	w.c.state.Background.Go(w.c.lifetime(), "API retention after delete", func(ctx context.Context) {
		if err := retention.ScanOnce(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("API retention deferred", "reason", "api_retention_storage")
		}
	})
}

func (w *reconcileWorld) ConfigHasBot(_ context.Context, bot string) bool {
	cfg, err := w.c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("config unreadable; this intent is retried later", "bot", bot, "error", err)
		return false
	}
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			if b.ID != nil && *b.ID == bot {
				return true
			}
		}
	}
	return false
}

func (w *reconcileWorld) ConfigHasProject(_ context.Context, project string) bool {
	cfg, err := w.c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("config unreadable; this intent is retried later", "project", project, "error", err)
		return false
	}
	for _, p := range cfg.Projects {
		if p.ID != nil && *p.ID == project {
			return true
		}
	}
	return false
}

func (w *reconcileWorld) RevokeBotShare(ctx context.Context, bot string) error {
	return admin.RevokeBotShare(ctx, w.c.share.keep, bot)
}

func (w *reconcileWorld) RevokeProjectShares(ctx context.Context, project string) error {
	return admin.RevokeProjectShares(ctx, w.c.share.keep, project)
}

func (w *reconcileWorld) StopForDeleteLocked(ctx context.Context, bot string) error {
	s := w.c.lcRun.stop
	if s == nil {
		return runnersUnwired("stop.Service")
	}
	forced := false
	if _, err := s.StopBotLocked(ctx, heldBot{bot}); err != nil {
		slog.Warn("could not stop the bot while deleting it; ending its run", "bot", bot, "error", err)
		if run, err := w.activeRun(ctx, bot); err == nil && run != nil {
			w.MarkRunExited(ctx, run.ID, reasonDeletedOffline)
			forced = true
		}
	}
	run, err := w.activeRun(ctx, bot)
	switch {
	case err != nil:
		slog.Warn("could not confirm the bot has no live run; keeping its directory", "bot", bot, "error", err)
		return errStopUnreadable
	case run != nil:
		slog.Warn("the bot's run is still active after the stop; keeping its directory", "bot", bot, "run", run.ID)
		return errStopStillActive
	case forced:
		slog.Warn("the stop was not confirmed (the run was ended anyway); keeping the bot's directory", "bot", bot)
		return errStopNotConfirmed
	}
	return nil
}

func (w *reconcileWorld) SoftDeleteChild(ctx context.Context, bot string) error {
	if err := w.c.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE bots SET deleted_at=? WHERE id=? AND deleted_at IS NULL", db.Now(), bot)
		return err
	}); err != nil {
		return err
	}
	w.ScheduleRetentionAfterDelete()
	return w.RevokeBotShare(ctx, bot)
}

func (w *reconcileWorld) PurgeBotDir(ctx context.Context, bot, host string) {
	if p := w.c.lcRun.purger; p != nil {
		p.PurgeBotDir(ctx, bot, host)
		return
	}
	runnerHookUnwired("bot directory purge", "bot", bot, "host", host)
}

func (w *reconcileWorld) RemoveCreated(paths []string) {
	runnerHookUnwired(gapRemoveCreated, "files", len(paths))
}

func (w *reconcileWorld) FinalizeStagedTranscript(context.Context, string, string, string, *reconcile.FileIdentity, *reconcile.FileIdentity) error {
	return runnersUnwired("promote's transcript finalizer")
}

func (w *reconcileWorld) CreatePromotedBot(context.Context, reconcile.PromotedBot) error {
	return runnersUnwired("promote's bot creation")
}

func (w *reconcileWorld) StartPromoted(ctx context.Context, bot string) error {
	_, err := w.StartBot(ctx, bot)
	return err
}

func (w *reconcileWorld) RetireChild(ctx context.Context, child, why string) (bool, error) {
	return w.c.run.reconcile.retire.RetireExplicitly(ctx, child, why)
}

func (w *reconcileWorld) stopper() (*stop.Service, error) {
	if s := w.c.lcRun.stop; s != nil {
		return s, nil
	}
	return nil, runnersUnwired("stop.Service")
}

type reconcileTurns struct{ w *reconcileWorld }

func (t reconcileTurns) AdoptUnboundSendNows(ctx context.Context, boot string) bool {
	s, err := t.w.stopper()
	return err == nil && s.AdoptUnboundSendNows(ctx, boot)
}

func (t reconcileTurns) AdoptTurnsOfEndedRuns(ctx context.Context, boot string) bool {
	s, err := t.w.stopper()
	return err == nil && s.AdoptTurnsOfEndedRuns(ctx, boot)
}

func (t reconcileTurns) AdoptInterruptedOnRestart(ctx context.Context, run db.Run, turn db.Turn) (bool, error) {
	s, err := t.w.stopper()
	if err != nil {
		return false, err
	}
	return s.AdoptInterruptedOnRestart(ctx, run, turn)
}

func (t reconcileTurns) RearmQueueRetries(ctx context.Context) error {
	s := t.w.c.lcSend.send
	if s == nil || s.Queue == nil {
		return runnersUnwired("queue.Service")
	}
	_, err := s.Queue.RearmRetries(ctx)
	return err
}

func (t reconcileTurns) RearmQueuedPromptRestamps(ctx context.Context) error {
	s := t.w.c.lcSend.send
	if s == nil || s.Prompts == nil {
		return runnersUnwired("prompt.Prompts")
	}
	return s.Prompts.RearmQueuedPromptRestamps(ctx)
}

func (t reconcileTurns) SettleOwedDeliveries(ctx context.Context, bot string) error {
	s := t.w.c.lcSend.send
	if s == nil || s.Owed == nil {
		return runnersUnwired("owed.Service")
	}
	return s.Owed.SettleOwedDeliveries(ctx, bot)
}

func (reconcileTurns) HasProgressPoller(string) bool { return false }

func (t reconcileTurns) ArmProgress(ctx context.Context, run, bot, turn string) {
	turnSlots{t.w.c}.ArmProgress(ctx, run, bot, turn)
}

func (t reconcileTurns) ArmStall(ctx context.Context, run, bot, turn string) {
	turnSlots{t.w.c}.ArmStall(ctx, run, bot, turn)
}

func (t reconcileTurns) EmitTurn(ctx context.Context, turn string) {
	if f := t.w.c.lcRun.peers.Messages; f != nil {
		if s := f(); s != nil {
			s.EmitTurn(ctx, turn)
			return
		}
	}
	runnerHookUnwired(gapTurnEvent, "turn", turn)
}

type sessionSnapshotter interface {
	SessionSnapshot(ctx context.Context, fence ports.HostFence, session ports.SessionID) (json.RawMessage, error)
}

type runnerHerdr struct{ ports.HerdrPort }

func (h runnerHerdr) SessionSnapshot(ctx context.Context, fence ports.HostFence, session ports.SessionID) (json.RawMessage, error) {
	if s, ok := h.HerdrPort.(sessionSnapshotter); ok {
		return s.SessionSnapshot(ctx, fence, session)
	}
	return nil, runnersUnwired("HerdrPort.SessionSnapshot")
}

type scanHosts struct {
	runwire.PassHosts
	state runwire.HostState
	names runwire.HostNames
}

func (h scanHosts) Names(ctx context.Context) []string { return h.names.Names(ctx) }

func (h scanHosts) Connected(ctx context.Context, host string) bool {
	return h.state.Connected(ctx, host)
}

type reconcileModels struct {
	*reconcileWorld
	*paneidentity.Service
}

type retireRoutes struct{ c *core }

func (r retireRoutes) CurrentFence(ctx context.Context, host ports.HostID) (*ports.HostFence, error) {
	return r.c.hosts.auth.CurrentFence(ctx, host)
}

func (r retireRoutes) SessionForRun(ctx context.Context, run ports.RunID) (*ports.SessionID, error) {
	return r.c.rt.HostRuntime.SessionForRun(ctx, run)
}

func wireRunnersPanes(c *core, w *reconcileWorld) error {
	table := c.runnerHosts()
	herdr := runnerHerdr{c.rt.HerdrPort}
	side := &reconcile.Side{Store: c.store, Events: c.bus, Live: w.live}
	panes, err := reconcile.NewPanes(reconcile.PaneDeps{
		Store: c.store, Hosts: runwire.PaneHosts{Hosts: table}, Herdr: herdr, Probe: c.rt.PaneProbe, Side: side, Events: c.bus,
	})
	if err != nil {
		return err
	}
	ours := probews.Sessions{Registry: c.run.probes.spaces, SocketOf: func(context.Context, ports.HostID, ports.SessionID) (string, bool) { return "", false }}
	scan, err := reconcile.NewPaneScan(reconcile.ScanDeps{
		Panes: panes, Herdr: herdr,
		Hosts: scanHosts{PassHosts: runwire.PassHosts{Hosts: table}, state: runwire.HostState{Hosts: table}, names: runwire.HostNames{Auth: c.hosts.auth}},
		Footprint: func(ctx context.Context, host, session string) (reconcile.PaneCover, error) {
			fp, err := w.footprint(ctx, host, session)
			if err != nil {
				return nil, err
			}
			return fp, nil
		},
		Owned: func(ctx context.Context, host string) (reconcile.PaneCover, bool, error) {
			owned, shared, err := w.Owned(ctx, host)
			if err != nil || !shared {
				return nil, shared, err
			}
			return owned, true, nil
		},
		IsOurs: ours.IsOursWorkspace,
		Inbox:  reconcile.StoreInbox{Store: c.store},
		Settings: func(context.Context) reconcile.PaneSettings {
			panes := runnerPanesCfg(c)
			return reconcile.PaneSettings{IdleCloseSecs: int64(panes.IdleCloseSecs()), ScratchName: panes.ScratchName, CloseLogLines: panes.CloseLogLines}
		},
		Clock: c.rt.Clock,
	})
	if err != nil {
		return err
	}
	c.run.reconcile.panes, c.run.reconcile.scan = panes, scan
	return nil
}

func wireRunnersIntents(c *core, w *reconcileWorld) error {
	boot := c.state.BootID()
	restart, err := reconcile.NewIntentRecovery(reconcile.IntentDeps{
		Store: c.store, Intents: c.run.intentStore, Hold: c.run.restartHold, Lifecycle: w, Locks: c.rt.BotLock,
		Hosts: runwire.HostNames{Auth: c.hosts.auth}, BootID: boot,
	})
	if err != nil {
		return err
	}
	deletes, err := reconcile.NewDeleteRecovery(reconcile.DeleteDeps{
		Store: c.store, Intents: c.run.intentStore, Begin: c.run.intents, World: w, Locks: c.rt.BotLock, Events: c.bus, BootID: boot,
	})
	if err != nil {
		return err
	}
	promote, err := reconcile.NewPromoteRecovery(reconcile.PromoteDeps{
		Store: c.store, Intents: c.run.intentStore, World: w, Locks: c.rt.BotLock, Events: c.bus, BootID: boot,
	})
	if err != nil {
		return err
	}
	c.run.reconcile.restart, c.run.reconcile.deletes, c.run.reconcile.promote = restart, deletes, promote
	return nil
}

func wireRunnersHostPass(c *core, w *reconcileWorld) (*reconcile.HostPass, error) {
	table := c.runnerHosts()
	retire, err := reconcile.NewChildRetire(reconcile.RetireDeps{
		Store: c.store, Routes: retireRoutes{c}, Herdr: c.rt.HerdrPort,
		Owned:       func(ctx context.Context) (reconcile.RetireOwned, error) { return loadSupervisorOwned(ctx, c.store) },
		Maintenance: w, Drafts: w, Events: c.bus, Clock: c.rt.Clock, BootID: c.state.BootID,
		AfterRetired: w.ScheduleRetentionAfterDelete,
	})
	if err != nil {
		return nil, err
	}
	c.run.reconcile.retire = retire
	identity, err := paneidentity.New(paneidentity.Deps{
		Store: c.store, Hosts: c.hosts.auth, ProcEnv: paneidentity.PsProcEnv{Hosts: c.hosts.auth, Exec: c.rt.HostExec},
		Identities: runnerIdentities{c}, Admit: w, Events: c.bus, Status: w, Probes: paneidentity.NewProbes(),
	})
	if err != nil {
		return nil, err
	}
	return reconcile.NewHostPass(reconcile.HostPassDeps{
		Store: c.store, Herdr: runnerHerdr{c.rt.HerdrPort}, Hosts: runwire.PassHosts{Hosts: table},
		Hints: runwire.SpawnHints{Store: spawnhints.Store{DB: c.store, Clock: c.rt.Clock, Sessions: runnerSessions{c}}},
		Runs:  w, Retire: retire, Watch: w, Survey: w, Models: reconcileModels{w, identity},
		Locks: c.rt.BotLock, Events: c.bus, Status: w, Deferred: w,
	})
}

func wireRunnersReconcile(c *core) error {
	w := &reconcileWorld{c: c, live: panelive.New(c.rt.Clock.Now)}
	r := &c.run.reconcile
	r.live = w.live
	if err := wireRunnersPanes(c, w); err != nil {
		return err
	}
	if err := wireRunnersIntents(c, w); err != nil {
		return err
	}
	pass, err := wireRunnersHostPass(c, w)
	if err != nil {
		return err
	}
	startup, err := reconcile.NewRecovery(reconcile.RecoveryDeps{Store: c.store, Turns: reconcileTurns{w}, Locks: c.rt.BotLock})
	if err != nil {
		return err
	}
	state := runwire.HostState{Hosts: c.runnerHosts()}
	if r.reviver, err = reconcile.NewAutostartReviver(reconcile.ReviveDeps{
		Store: c.store, Boot: w, Hosts: state, Maintenance: w, Starter: w, Locks: c.rt.BotLock, Shutdown: c.lifetime(),
	}); err != nil {
		return err
	}
	if r.runner, err = reconcile.NewRunner(reconcile.RunnerDeps{
		Store: c.store, Reconciler: pass, Reviver: r.reviver, Hosts: state, Starter: w, Boot: w, Startup: startup,
	}); err != nil {
		return err
	}
	c.lcRun.peers.Reconcile = func() *reconcile.Runner { return c.run.reconcile.runner }
	c.hosts.conns.peers.Reconcile = r.runner.ReconcileHost
	c.hosts.conns.peers.Autostart = func(ctx context.Context, host string, reconciled bool) {
		c.run.reconcile.runner.AutostartAfterReconcile(ctx, host, reconciled)
	}
	c.onShutdown = append(c.onShutdown, func() {
		c.run.reconcile.runner.Close()
		c.run.reconcile.reviver.Wait()
		c.run.reconcile.restart.Close()
		c.run.reconcile.deletes.Close()
		c.run.reconcile.promote.Close()
	})

	reconciled := false
	c.recover = append(c.recover,
		step{order: stepAdoptIntents, name: "adopt open intents", run: func(ctx context.Context) error {
			if err := c.holds.AdoptOpenIntents(ctx, c.run.intents); err != nil {
				slog.Error("open intents could not be adopted", "error", err)
			}
			return nil
		}},
		step{order: stepLocalReconcile, name: "reconcile local host", run: func(ctx context.Context) error {
			if err := c.run.reconcile.runner.ReconcileHost(ctx, hosts.LocalHost); err != nil {
				slog.Error("startup reconcile failed", "host", hosts.LocalHost, "error", err)
				return nil
			}
			reconciled = true
			return nil
		}},
		step{order: stepRearmProgress, name: "rearm progress", run: func(ctx context.Context) error {
			c.run.reconcile.runner.RearmProgress(ctx)
			return nil
		}},
		step{order: stepLocalAutostart, name: "autostart local host", run: func(context.Context) error {
			c.state.Background.Go(c.lifetime(), localAutostartTask, func(ctx context.Context) {
				if err := c.state.Startup.WaitReady(ctx); err != nil {
					return
				}
				c.run.reconcile.runner.AutostartAfterReconcile(ctx, hosts.LocalHost, reconciled)
			})
			return nil
		}},
	)
	c.loops = append(c.loops,
		loop{name: paneScannerLoopName, run: r.scan.Run},
		loop{name: paneGoneLoopName, restartable: true, run: r.reviver.RunPaneGoneSweeper},
	)
	return nil
}
