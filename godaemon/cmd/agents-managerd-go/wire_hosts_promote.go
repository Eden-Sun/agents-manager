//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/identityfence"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/racepoint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/paneidentity"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/promote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const promoteKind = "claude"

type hostPromoter = promote.Service

func wirePromoteRecovery(c *core, w *reconcileWorld, boot string) error {
	promote, err := reconcile.NewPromoteRecovery(reconcile.PromoteDeps{
		Store: c.store, Intents: c.run.intentStore, World: w, Locks: c.rt.BotLock, Events: c.bus, BootID: boot,
	})
	if err != nil {
		return err
	}
	c.run.reconcile.promote = promote
	return nil
}

func wireHostPromote(c *core, rt *cclass.Runtime) {
	c.hostSvc.promoter = &promote.Service{
		D:       promoteDeps{promoteOps{c}},
		Allow:   c.transcriptWriteAllowed,
		Halting: func() bool { return c.lifetime().Err() != nil },
	}
	rt.Promoter = trackedPromoter{c: c, next: promote.CclassPromoter{S: c.hostSvc.promoter}}
}

func (c *core) recoverPromoteIntents(ctx context.Context, host string) {
	if c.rt.Mode != ports.ModeLive {
		slog.Info("promote intent recovery skipped: this daemon does not own the live instance", "host", host)
		return
	}
	c.run.reconcile.promote.RecoverHost(ctx, host)
}

type trackedPromoter struct {
	c    *core
	next cclass.Promoter
}

func (p trackedPromoter) Promote(ctx context.Context, botID string, req cclass.PromoteRequest) (map[string]any, error) {
	type result struct {
		out map[string]any
		err error
	}
	work := context.WithoutCancel(ctx)
	done := make(chan result, 1)
	p.c.state.Background.Go(work, "promote", func(context.Context) {
		defer func() {
			if v := recover(); v != nil {
				done <- result{err: &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("detached work panicked: %v", v)}}
			}
		}()
		out, err := p.next.Promote(work, botID, req)
		done <- result{out, err}
	})
	r := <-done
	return r.out, r.err
}

type promoteOps struct{ c *core }

func promoteFetch[T db.Record](ctx context.Context, c *core, id string) (*T, error) {
	var row *T
	err := c.store.Read(func(q db.CoreConn) error {
		var err error
		row, err = db.Fetch[T](ctx, q, id)
		return err
	})
	return row, err
}

func (o promoteOps) admitIdentity(identity *string) func() {
	return identityfence.Admit(hosts.LocalHost, promoteKind, identity)
}

func (o promoteOps) identityStillExists(ctx context.Context, identity *string) error {
	if identity == nil {
		return nil
	}
	name := strings.TrimSpace(*identity)
	if name == "" {
		return nil
	}
	info, err := o.c.hosts.identities.IdentityForHost(ctx, hosts.LocalHost, name)
	if err != nil {
		return err
	}
	if info == nil {
		return fmt.Errorf("references unknown identity `%s`", name)
	}
	return nil
}

func (o promoteOps) addBot(ctx context.Context, projectID string, b config.BotCfg) error {
	return o.c.hosts.project.UpdateAndProject(ctx, func(cfg *config.Config) error {
		for i := range cfg.Projects {
			if p := &cfg.Projects[i]; p.ID != nil && *p.ID == projectID {
				p.Bots = append(p.Bots[:len(p.Bots):len(p.Bots)], b)
				return nil
			}
		}
		return errors.New("not-in-config")
	})
}

func (o promoteOps) startResume(ctx context.Context, botID string) (string, error) {
	run, err := o.c.lcRun.start.StartBotWith(ctx, botID, ports.StartOpts{ResumeNative: true, ResumeRequired: true})
	return string(run), err
}

func (o promoteOps) retire(ctx context.Context, botID, why, intentID string) (bool, error) {
	out, err := o.c.run.reconcile.retire.RetirePromoted(ctx, botID, why, intentID)
	return out == reconcile.RetireRetired, err
}

func promoteChild(b db.Bot) promote.ChildBot {
	var env map[string]string
	if err := serdejson.UnmarshalString(b.EnvJSON, &env); err != nil || env == nil {
		env = map[string]string{}
	}
	return promote.ChildBot{
		ID: b.ID, ProjectID: b.ProjectID, Name: b.Name, Kind: b.Kind, ManagedBy: b.ManagedBy, HerdrSession: b.HerdrSession,
		Model: b.Model, Effort: b.Effort, Identity: b.Identity, Persona: b.Persona,
		AutoApprove: b.AutoApprove != 0, Env: env, Deleted: b.DeletedAt != nil,
	}
}

type promoteDeps struct{ promoteOps }

var _ promote.Deps = promoteDeps{}

func (d promoteDeps) LockBot(ctx context.Context, botID string) (ports.BotLockGuard, error) {
	return d.c.rt.BotLock.LockBot(ctx, botID)
}

func (d promoteDeps) Bot(ctx context.Context, botID string) (*promote.ChildBot, error) {
	row, err := promoteFetch[db.Bot](ctx, d.c, botID)
	if err != nil || row == nil {
		return nil, err
	}
	child := promoteChild(*row)
	return &child, nil
}

func (promoteDeps) RefuseDefaultSession(child *promote.ChildBot) error {
	return lcaux.RefuseDefaultSession(db.Bot{ID: child.ID, HerdrSession: child.HerdrSession})
}

func (d promoteDeps) Project(ctx context.Context, projectID string) (*promote.Project, error) {
	row, err := promoteFetch[db.Project](ctx, d.c, projectID)
	if err != nil || row == nil {
		return nil, err
	}
	return &promote.Project{ID: row.ID, Host: row.Host, Path: row.Path}, nil
}

func (d promoteDeps) liveBots(ctx context.Context) ([]db.Bot, error) {
	var all []db.Bot
	err := d.c.store.Read(func(q db.CoreConn) error {
		var err error
		all, err = db.LiveBots(ctx, q)
		return err
	})
	return all, err
}

func (d promoteDeps) HasDescendants(ctx context.Context, botID string) (bool, error) {
	all, err := d.liveBots(ctx)
	if err != nil {
		return false, err
	}
	for _, b := range all {
		if b.ManagedBy == "child" && b.ParentBotID != nil && *b.ParentBotID == botID {
			return true, nil
		}
	}
	return false, nil
}

func (d promoteDeps) TakenNames(ctx context.Context, projectID string) (func(string) bool, error) {
	all, err := d.liveBots(ctx)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	taken := map[string]bool{}
	for _, b := range all {
		if b.ProjectID == projectID {
			taken[b.Name] = true
		}
	}
	cfg, err := d.c.hosts.cfg.Get()
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
	}
	for _, p := range cfg.Projects {
		if p.ID == nil || *p.ID != projectID {
			continue
		}
		for _, b := range p.Bots {
			taken[b.Name] = true
		}
		return func(name string) bool { return taken[name] }, nil
	}
	return nil, ports.NewLcConflict("not_in_config", map[string]any{"project_id": projectID})
}

func (promoteDeps) RemapDeprecatedModel(kind, model string) (string, bool) {
	return runaux.RemapDeprecatedModel(kind, model)
}

func (promoteDeps) CanonicalModel(kind, model string) string {
	return runaux.CanonicalModel(kind, model)
}

func (promoteDeps) NormalizeEffort(kind string, effort *string) (*string, error) {
	if effort == nil {
		return nil, nil
	}
	v, err := config.NormalizeEffort(kind, *effort)
	if err != nil || v == "" {
		return nil, err
	}
	return &v, nil
}

func (d promoteDeps) ActiveRun(ctx context.Context, botID string) (*promote.ActiveRun, error) {
	var run *db.Run
	err := d.c.store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	if err != nil || run == nil {
		return nil, err
	}
	out := promote.ActiveRun{ID: run.ID}
	if run.PaneID != nil {
		out.PaneID = *run.PaneID
	}
	return &out, nil
}

func (d promoteDeps) paneProcesses(ctx context.Context, run *promote.ActiveRun) ([]ports.HerdrProcessInfo, error) {
	unavailable := &ports.LcError{Kind: ports.LcUpstream, Message: "herdr unavailable"}
	fence, err := d.c.rt.HostRuntime.CurrentFence(ctx, hosts.LocalHost)
	if err != nil || fence == nil {
		return nil, unavailable
	}
	session, err := d.c.rt.HostRuntime.SessionForRun(ctx, run.ID)
	if err != nil || session == nil {
		return nil, unavailable
	}
	procs, err := d.c.rt.HerdrPort.PaneProcessInfo(ctx, *fence, *session, run.PaneID)
	if err == nil {
		return procs, nil
	}
	var rpc *herdr.HerdrError
	if errors.As(err, &rpc) && rpc.Code == "pane_not_found" {
		return nil, promote.PaneGone()
	}
	var port *ports.PortError
	if errors.As(err, &port) && port.Cause == nil {
		return nil, unavailable
	}
	return nil, &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func (d promoteDeps) LocateLive(ctx context.Context, run *promote.ActiveRun) (promote.Located, error) {
	if run.PaneID == "" {
		return promote.Located{}, promote.NoPane()
	}
	procs, err := d.paneProcesses(ctx, run)
	if err != nil {
		return promote.Located{}, err
	}
	pids := make([]int64, 0, len(procs))
	for _, p := range procs {
		if p.PID != nil {
			pids = append(pids, *p.PID)
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	env := paneidentity.RuntimeProcEnv{Port: d.c.rt.ProcEnv}
	return promote.LocateLive(ctx, pids, home, func(ctx context.Context, pid int64) (map[string]string, bool) {
		return env.EnvOf(ctx, hosts.LocalHost, pid)
	})
}

func (d promoteDeps) LocateRecorded(ctx context.Context, botID string) (promote.Located, error) {
	return promote.LocateRecorded(ctx, d.c.store, botID)
}

func (d promoteDeps) IdentityConfigDir(ctx context.Context, identity *string) (string, error) {
	return d.c.lcRun.start.IdentityConfigDir(ctx, hosts.LocalHost, identity)
}

func (promoteDeps) NewID() string { return db.NewULID() }

func (d promoteDeps) BeginIntent(ctx context.Context, botID, recordedRunID string, payload map[string]any) (promote.Intent, error) {
	id, err := d.c.run.intents.BeginPromote(ctx, botID, hosts.LocalHost, d.c.state.BootID(), recordedRunID, payload, reconcile.DeleteIntentTTLSecs)
	if errors.Is(err, intents.ErrPromoteInProgress) {
		return promote.Intent{}, ports.NewLcConflict("promote_in_progress", nil)
	}
	return promote.Intent{ID: id}, apiUpstream(err)
}

func (d promoteDeps) AbandonIntent(ctx context.Context, in promote.Intent, why string) error {
	return d.c.run.intentStore.Abandon(ctx, in.ID, why)
}

func (d promoteDeps) CompleteIntent(ctx context.Context, in promote.Intent) {
	d.c.run.reconcile.deletes.Complete(ctx, in.ID)
}

func (d promoteDeps) SpawnRetry(in promote.Intent, why string) {
	d.c.run.reconcile.promote.SpawnRetry(in.ID, why)
}

func (d promoteDeps) Checkpoint(ctx context.Context, runID string, l promote.Located) error {
	return promote.CheckpointSession(ctx, d.c.store, runID, l)
}

func (d promoteDeps) StopBotLocked(ctx context.Context, guard ports.BotLockGuard) error {
	_, err := d.c.lcRun.stop.StopBotLocked(ctx, guard)
	return err
}

func (d promoteDeps) StopChildForPromoteLocked(ctx context.Context, guard ports.BotLockGuard, runID string, intent promote.Intent) error {
	_, err := d.c.lcRun.stop.StopForPromoteLocked(ctx, guard, runID, intent.ID)
	return err
}

func (d promoteDeps) AdmitIdentity(_ context.Context, identity *string) func() {
	return d.admitIdentity(identity)
}

func (d promoteDeps) IdentityStillExists(ctx context.Context, identity *string) error {
	return d.identityStillExists(ctx, identity)
}

func (d promoteDeps) AddBotToConfig(ctx context.Context, projectID string, b config.BotCfg) error {
	return d.addBot(ctx, projectID, b)
}

func (d promoteDeps) SeedSessionRun(ctx context.Context, childID, newID, sessionID, transcript string) error {
	return d.c.run.reconcile.promote.SeedSessionRun(ctx, childID, newID, sessionID, transcript)
}

func (d promoteDeps) StartResume(ctx context.Context, botID string) (string, error) {
	run, err := d.startResume(ctx, botID)
	if err != nil {
		return "", errors.New(reconcile.LcDebug(err))
	}
	return run, nil
}

func (d promoteDeps) TryLockBot(botID string) (ports.BotLockGuard, bool) {
	return d.c.rt.BotLock.TryLockBot(botID)
}

func (d promoteDeps) DeleteBotFromConfig(ctx context.Context, botID string) error {
	_, err := d.c.hosts.project.DeleteFromConfig(ctx, projection.DeleteBot(botID))
	var absent *projection.NotInConfig
	if err != nil && !errors.As(err, &absent) {
		return err
	}
	bot, err := d.Bot(ctx, botID)
	if err != nil || bot == nil || bot.Deleted {
		return err
	}
	return d.world().SoftDeleteChild(ctx, botID)
}

func (d promoteDeps) InsertSystemNote(ctx context.Context, botID, text string) {
	m := d.c.lcSend.peers.Messages
	if m == nil {
		slog.Warn("the promote note was not written: the messages service is not wired", "bot", botID)
		return
	}
	conv, err := db.EnsureConversationID(ctx, d.c.store, botID)
	if err != nil {
		return
	}
	_, _ = m.Insert(ctx, messages.NewMessage{ConversationID: conv, Role: "system", Content: text, Source: "system"})
}

func (d promoteDeps) RetireChild(ctx context.Context, botID string, intent promote.Intent) (bool, error) {
	return d.retire(ctx, botID, "promoted", intent.ID)
}

func (d promoteDeps) world() *reconcileWorld { return &reconcileWorld{c: d.c} }

func (d promoteDeps) ScheduleRetention() { d.world().ScheduleRetentionAfterDelete() }

func (d promoteDeps) PurgeBotDir(ctx context.Context, botID string) {
	d.world().PurgeBotDir(ctx, botID, hosts.LocalHost)
}

func (d promoteDeps) Emit(ctx context.Context, kind string, payload map[string]any) {
	d.c.hostEmit(ctx, kind, payload)
}

func (promoteDeps) Hit(ctx context.Context, point, botID string) {
	racepoint.Hit(ctx, racepoint.Point(point), botID)
}

func (d promoteDeps) SavePromote(ctx context.Context, in promote.Intent, step string, p map[string]any) error {
	return d.c.run.intents.SavePromote(ctx, in.ID, d.c.state.BootID(), step, p)
}

func (d promoteDeps) NotifyPreserved(ctx context.Context, in promote.Intent, paths []string) error {
	return d.c.store.Write(ctx, func(q db.CoreConn) error {
		for _, path := range paths {
			_, _, err := supervisorinbox.PushInboxTx(ctx, q, "promote_preserved:"+in.ID+":"+path, "ops_alert", nil, nil, nil, map[string]any{"intent_id": in.ID, "path": path, "message": "promote 收回，對話複本已保留於 " + path})
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *reconcileWorld) loadPromotion(ctx context.Context, id string, p map[string]any) (*promote.Staged, error) {
	d := promoteDeps{promoteOps{w.c}}
	return promote.LoadStaged(p, func(step string, payload map[string]any) error {
		return d.SavePromote(ctx, promote.Intent{ID: id}, step, payload)
	})
}

func (w *reconcileWorld) RollbackPromote(ctx context.Context, id string, p map[string]any, why string) error {
	st, err := w.loadPromotion(ctx, id, p)
	if err != nil {
		return err
	}
	return w.c.hostSvc.promoter.Rollback(ctx, promote.Intent{ID: id}, st, why)
}

func (w *reconcileWorld) FinalizeStagedTranscript(ctx context.Context, id string, p map[string]any, source, dest, sessionID string, sourceIdentity, stagedIdentity *reconcile.FileIdentity) error {
	if err := w.c.transcriptWriteAllowed(dest); err != nil {
		return err
	}
	st, err := w.loadPromotion(ctx, id, p)
	if err != nil {
		return err
	}
	return st.Finalize(sessionID)
}

func (w *reconcileWorld) CreatePromotedBot(ctx context.Context, bot reconcile.PromotedBot) error {
	ops, child := promoteOps{w.c}, promoteChild(bot.Child)
	if release := ops.admitIdentity(child.Identity); release != nil {
		defer release()
	}
	if err := ops.identityStillExists(ctx, child.Identity); err != nil {
		return err
	}
	return ops.addBot(ctx, bot.ProjectID, promote.UserBotCfg(promote.ChildSettings{
		Persona: child.Persona, AutoApprove: child.AutoApprove, Identity: child.Identity, Env: child.Env,
	}, bot.NewID, bot.Name, bot.Model, bot.Effort))
}

func (w *reconcileWorld) StartPromoted(ctx context.Context, botID string) error {
	_, err := promoteOps{w.c}.startResume(ctx, botID)
	return err
}

func (w *reconcileWorld) RetireChild(ctx context.Context, childID, why, intentID string) (bool, error) {
	return promoteOps{w.c}.retire(ctx, childID, why, intentID)
}
