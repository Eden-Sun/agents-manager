package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dueactions"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/controller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/health"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
)

type supervisorQuota struct {
	c     *core
	store *quota.Store
	ids   quota.Identities
}

var _ supwire.BotQuota = supervisorQuota{}

func (c *core) supervisorBotQuota() supwire.BotQuota {
	if c.run.quotaStore == nil || c.run.peers.quotaIDs == nil {
		return nil
	}
	return supervisorQuota{c: c, store: c.run.quotaStore, ids: c.run.peers.quotaIDs}
}

func (c *core) supervisorQuotaIdentities() quota.Identities {
	if c.run.peers.quotaIDs == nil {
		return nil
	}
	return c.run.peers.quotaIDs
}

func (q supervisorQuota) TryLimitHitForBot(ctx context.Context, bot db.Bot) (*quota.LimitHit, error) {
	return q.c.lcErr.hits.TryLimitHitForBot(ctx, bot)
}

func (q supervisorQuota) RunningModel(ctx context.Context, bot db.Bot) *string {
	return rq.RunningModel(ctx, q.c.store, bot)
}

func (q supervisorQuota) BillingIdentity(ctx context.Context, bot db.Bot) (*string, error) {
	var identity *string
	err := q.c.store.Read(func(conn db.CoreConn) (err error) {
		identity, err = rq.BillingIdentity(ctx, conn, bot)
		return err
	})
	return identity, err
}

func (q supervisorQuota) LimitClearedSince(ctx context.Context, bot db.Bot, since time.Time) bool {
	cleared := false
	if err := q.c.store.Read(func(conn db.CoreConn) (err error) {
		cleared, err = rq.LimitClearedSince(ctx, conn, q.store, q.ids, bot, since)
		return err
	}); err != nil {
		slog.Warn("cannot read the host or the run of a bot; no evidence its limit was cleared", "bot", bot.ID, "error", err)
		return false
	}
	return cleared
}

func (q supervisorQuota) QuotaBaseForHost(_ context.Context, host ports.HostID, kind string, identity *string) string {
	return quota.QuotaBaseForHost(q.ids, host, kind, identity)
}

func (c *core) supervisorQuotaSnapshot(ctx context.Context) (map[ports.QuotaKey]ports.QuotaSnapshot, error) {
	links, err := c.hostLinks(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(links))
	for i, l := range links {
		names[i] = l.Name
	}
	return runwire.QuotaSnapshotSource{
		Store: func() *quota.Store { return c.run.quotaStore },
		Hosts: func() []string { return names },
	}.QuotaSnapshot(ctx)
}

type supervisorLogin struct {
	c     *core
	panes ports.RunPaneReader
}

func (c *core) supervisorLoginProbe() supwire.LoginProbe {
	if c.rt.RunPaneReader == nil {
		return nil
	}
	return supervisorLogin{c: c, panes: c.rt.RunPaneReader}
}

func (p supervisorLogin) PaneShowsLoginProblem(ctx context.Context, runID ports.RunID) (*bool, error) {
	var run *db.Run
	if err := p.c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	}); err != nil {
		return nil, err
	}
	if run == nil || run.PaneID == nil {
		return nil, nil
	}
	shows, known := tuiprompts.ShowsLoginProblem(ctx, p.panes, run.BotID, run.HerdrSession, *run.PaneID)
	if !known {
		return nil, nil
	}
	return &shows, nil
}

func (c *core) supervisorProcesses() supwire.ProcessDumper {
	if c.rt.HostExec == nil || c.rt.HostRuntime == nil {
		return nil
	}
	return &memproc.LivePaneProbe{Runtime: c.rt.HostRuntime, Exec: c.rt.HostExec}
}

func (c *core) supervisorMessages() supwire.Messages {
	if c.lcSend.peers.Messages == nil {
		return nil
	}
	return c.lcSend.peers.Messages
}

func (c *core) recordSupervisorModel(ctx context.Context, botID, model, effort string) error {
	return c.hosts.project.UpdateAndProject(ctx, func(cfg *config.Config) error {
		for i := range cfg.Projects {
			bots := cfg.Projects[i].Bots
			for j := range bots {
				if bots[j].ID != nil && *bots[j].ID == botID {
					m, e := model, effort
					bots[j].Model, bots[j].Effort = &m, &e
					break
				}
			}
		}
		return nil
	})
}

func (c *core) applySupervisorLive(ctx context.Context, botID string, keys []string) bool {
	if c.lcSend.send == nil || c.lcSend.send.Slash == nil {
		slog.Warn("the supervisor model switch cannot be applied live: the slash service is not wired", "bot", botID)
		return false
	}
	return c.lcSend.send.Slash.ApplyLiveSetting(ctx, botID, keys) == nil
}

func (c *core) triageHealthProbe(ctx context.Context) (json.RawMessage, bool, error) {
	if c.triage.svc == nil {
		return nil, false, fmt.Errorf("%w: release triage service", supwire.ErrUnwired)
	}
	return c.triage.svc.HealthProbe(ctx)
}

func (c *core) dueActionsSnapshot(ctx context.Context) (json.RawMessage, error) {
	return dueactions.Snapshot(ctx, c.store)
}

func (c *core) supervisorCfg() config.SupervisorCfg {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("the [supervisor] settings are unreadable; using the defaults", "error", err)
		return config.DefaultSupervisorCfg()
	}
	return cfg.Supervisor
}

func (c *core) supervisorControllerConfig() controller.Config {
	s := c.supervisorCfg()
	return controller.Config{
		NotifyIntervalSecs:      s.NotifyIntervalSecs,
		NotifyAckDeadlineSecs:   s.NotifyAckDeadlineSecs,
		NotifyMaxAttempts:       s.NotifyMaxAttempts,
		AssignmentQueueWaitSecs: s.AssignmentQueueWaitSecs,
	}
}

func (c *core) supervisorThresholds() health.Thresholds {
	s := c.supervisorCfg()
	return health.NewThresholds(int64(s.HostDisconnectedSecs), int64(s.BotStoppedSecs), int64(s.AssignmentStalledSecs), s.NotifyMaxAttempts, supwire.ApprovalStalledAfterSecs)
}

func (c *core) responderNotifyConfig() responder.NotifyConfig {
	s := c.supervisorCfg()
	return responder.NotifyConfig{BatchSecs: s.ResponderBatchSecs, MaxBackoffSecs: s.ResponderMaxBackoffSecs}
}
