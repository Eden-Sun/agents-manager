package main

import (
	"context"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorowned"
)

func wireAPIDeletes(c *core) {
	svc, err := supervisorowned.New(supervisorowned.Deps{Store: c.store, Caller: configcheck.HTTPCaller})
	if err != nil {
		slog.Warn("api/core delete guards were not built", "error", err)
	}
	w := &reconcileWorld{c: c}
	c.api.runtime.Guards = apiDeleteGuards{svc: svc}
	c.api.runtime.Intents = apiDeleteIntents{c: c}
	c.api.runtime.Lifecycle = apiDeleteLifecycle{c: c, w: w}
	c.api.runtime.Cleanup = apiDeleteCleanup{c: c, w: w}
	c.api.runtime.Hosts = apiDeleteHosts{c: c}
	c.api.runtime.Deputy = apiDeleteDeputy{c: c}
	c.api.runtime.ExpertGate = func(host string) sync.Locker {
		if c.lcRun.run == nil || c.lcRun.run.Base == nil {
			slog.Warn("expert gate requested before the lifecycle run was built; using an unshared lock", "host", host)
			return &sync.Mutex{}
		}
		return runwire.StartPreflight{B: c.lcRun.run.Base}.ExpertHostGate(host)
	}
}

type apiDeleteGuards struct {
	svc *supervisorowned.Service
}

func (a apiDeleteGuards) GuardBotDelete(ctx context.Context, botID string, confirm *string) error {
	if a.svc == nil {
		return apiPortMissing("supervisorowned.Service")
	}
	return a.svc.GuardBotDelete(ctx, botID, confirm)
}

func (a apiDeleteGuards) GuardProjectDelete(ctx context.Context, projectID string, confirm *string) error {
	if a.svc == nil {
		return apiPortMissing("supervisorowned.Service")
	}
	return a.svc.GuardProjectDelete(ctx, projectID, confirm)
}

type apiDeleteIntents struct{ c *core }

func (a apiDeleteIntents) recovered() *reconcile.DeleteRecovery {
	return a.c.run.reconcile.deletes
}

func (a apiDeleteIntents) Begin(ctx context.Context, kind, subject, host string, payload map[string]any) (string, error) {
	r := a.recovered()
	if r == nil {
		return "", apiPortMissing("reconcile.DeleteRecovery")
	}
	return r.Begin(ctx, kind, subject, host, payload)
}

func (a apiDeleteIntents) Abandon(ctx context.Context, id, why string) {
	if r := a.recovered(); r != nil {
		r.Abandon(ctx, id, why)
	}
}

func (a apiDeleteIntents) Complete(ctx context.Context, id string) {
	if r := a.recovered(); r != nil {
		r.Complete(ctx, id)
	}
}

func (a apiDeleteIntents) SpawnRetry(id, why string) {
	if r := a.recovered(); r != nil {
		r.SpawnRetry(id, why)
	}
}

type apiDeleteLifecycle struct {
	c *core
	w *reconcileWorld
}

func (a apiDeleteLifecycle) StopBotLocked(ctx context.Context, guard ports.BotLockGuard) error {
	s := a.c.lcRun.stop
	if s == nil {
		return apiPortMissing("lcRun.stop")
	}
	_, err := s.StopBotLocked(ctx, guard)
	return err
}

func (a apiDeleteLifecycle) MarkRunExited(ctx context.Context, runID, reason string) {
	a.w.MarkRunExited(ctx, runID, reason)
}

func (a apiDeleteLifecycle) PurgeBotDir(ctx context.Context, botID, host string) bool {
	p := a.c.lcRun.purger
	if p == nil {
		return false
	}
	return p.PurgeBotDir(ctx, ports.BotID(botID), ports.HostID(host))
}

type apiDeleteCleanup struct {
	c *core
	w *reconcileWorld
}

func (a apiDeleteCleanup) ScheduleRetentionAfterDelete() { a.w.ScheduleRetentionAfterDelete() }

func (a apiDeleteCleanup) SweepSchedules(botID *string) {
	c := a.c
	if c.state.Background == nil {
		slog.Warn("schedules sweep after delete skipped: background tasks are not wired")
		return
	}
	c.state.Background.Go(c.lifetime(), "sweep schedules after delete", func(ctx context.Context) {
		svc, err := agycopy.New(agycopy.Deps{
			Store: c.store, Exec: c.rt.HostExec, Hosts: scheduleAgyHosts{c.hosts.authority}, Identities: scheduleAgyIdentities{c.hosts.identities},
		})
		if err != nil {
			slog.Warn("agy copies sweep after delete was not built", "error", err)
			return
		}
		if _, err := svc.SweepCopies(ctx, botID); err != nil && ctx.Err() == nil {
			slog.Warn("agy copies sweep after delete failed", "error", err)
		}
	})
}

func (a apiDeleteCleanup) ClearDrafts(ctx context.Context, keys []string) { a.w.ClearDrafts(ctx, keys) }

func (a apiDeleteCleanup) RevokeBotShare(ctx context.Context, botID string) error {
	return a.w.RevokeBotShare(ctx, botID)
}

func (a apiDeleteCleanup) RevokeProjectShares(ctx context.Context, projectID string) error {
	return a.w.RevokeProjectShares(ctx, projectID)
}

type apiDeleteHosts struct{ c *core }

func (a apiDeleteHosts) RemoteCanonicalDir(ctx context.Context, host, path string) (string, bool, error) {
	fence, ok := a.c.events.in.HostFence(ctx, host)
	if !ok {
		return "", false, nil
	}
	res, err := a.c.hostExec(ctx, fence, hosts.RemoteCanonicalDirScript(path))
	if err != nil {
		return "", true, err
	}
	dir, err := hosts.ParseCanonicalDir(res.Stdout, path)
	if err != nil {
		return "", true, err
	}
	return dir, true, nil
}

type apiDeleteDeputy struct{ c *core }

func (a apiDeleteDeputy) ValidateTarget(ctx context.Context, projectID string, expert bool, cfg relay.DeputyCfg) error {
	d := a.c.api.relay.deps
	if d == nil {
		return apiPortMissing("relay.Deps")
	}
	return d.ValidateTarget(ctx, projectID, expert, cfg)
}
