package main

import (
	"context"
	"path/filepath"
	"time"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/pickapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

const pickLogFile = "executor-picks.jsonl"

type pickQuotas struct{ c *core }

func (p pickQuotas) Get(key string) (quota.Quota, bool) { return apiRelayQuota(p).Get(key) }

func (p pickQuotas) NoFiveHour(key string) bool { return apiRelayQuota(p).NoFiveHour(key) }

func (p pickQuotas) IsStale(key string) bool {
	return p.c.run.quotaStore != nil && p.c.run.quotaStore.IsStale(key)
}

func (c *core) pickExecutors(ctx context.Context) ([]pickrules.Candidate, error) {
	var bots []db.Bot
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		bots, err = db.LiveBots(ctx, q)
		return err
	}); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []pickrules.Candidate
	for _, b := range bots {
		if seen[b.ProjectID] {
			continue
		}
		seen[b.ProjectID] = true
		members, err := c.api.relay.cluster.deps.ProjectExecutors(ctx, b.ProjectID)
		if err != nil {
			return nil, err
		}
		for _, m := range members {
			candidate := pickrules.Candidate{ID: m.ID, Name: m.Name, Kind: m.Kind, Model: m.PickModel(), Key: m.QuotaKey, Judged: true, OffTier: m.OffTier()}
			switch {
			case !m.ManagerUse:
				candidate.Excluded = "disabled"
			case m.QuotaBlocked:
				candidate.Excluded = m.BlockDrop
			}
			out = append(out, candidate)
		}
	}
	return out, nil
}

func (c *core) pickProjectExecutors(ctx context.Context, projectID string) ([]pickrules.Candidate, error) {
	members, err := c.api.relay.cluster.deps.ProjectExecutors(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return apicore.PickCandidates(members, nil), nil
}

func (c *core) pickModels(ctx context.Context, host, kind string, identity *string) ([]string, error) {
	list, err := sendModels{c}.ModelsList(ctx, host, kind, identity, false)
	if err != nil {
		return nil, err
	}
	rows, _ := list["models"].([]any)
	var ids []string
	for _, row := range rows {
		model, _ := row.(map[string]any)
		if id, _ := model["id"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (c *core) wirePickAPI(cfg *aiConfig, api *claudeapi.API) error {
	if err := pickapi.Configure(pickapi.Deps{
		Config: c.hosts.cfg, API: api, Models: c.pickModels, Executors: c.pickExecutors, ProjectExecutors: c.pickProjectExecutors,
		Use: func(ctx context.Context) pickapi.UseState {
			plan, ok := cfg.Use(ctx, pickrules.UseCase)
			return pickapi.UseState{Enabled: ok && plan.Enabled && plan.MasterEnabled, Model: plan.Model}
		},
		Quotas: pickQuotas{c}, Now: c.rt.Clock.Now, Log: c.api.picks.Log, Store: c.store,
	}); err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, pickapi.Reset)
	return nil
}

func (c *core) pickRecorder() *pickrules.Recorder {
	return &pickrules.Recorder{
		Rules: func(ctx context.Context) ([]config.ExecutorRuleCfg, error) {
			if c.hosts.cfg == nil {
				return nil, nil
			}
			cfg, err := c.hosts.cfg.Fresh(ctx)
			return cfg.ExecutorRules, err
		},
		Order: func(ctx context.Context) []string {
			if c.hosts.cfg == nil {
				return nil
			}
			cfg, err := c.hosts.cfg.Fresh(ctx)
			if err != nil {
				return nil
			}
			return cfg.PickRuleOrder
		},
		Quotas: pickQuotas{c},
		Now:    func() time.Time { return c.rt.Clock.Now() },
		Log:    &pickrules.Log{Path: filepath.Join(c.dataRoot(), pickLogFile)},
	}
}
