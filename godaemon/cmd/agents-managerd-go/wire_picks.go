package main

import (
	"context"
	"path/filepath"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

const pickLogFile = "executor-picks.jsonl"

type pickQuotas struct{ c *core }

func (p pickQuotas) Get(key string) (quota.Quota, bool) { return apiRelayQuota(p).Get(key) }

func (p pickQuotas) NoFiveHour(key string) bool { return apiRelayQuota(p).NoFiveHour(key) }

func (p pickQuotas) IsStale(key string) bool {
	return p.c.run.quotaStore != nil && p.c.run.quotaStore.IsStale(key)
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
		Quotas: pickQuotas{c},
		Now:    func() time.Time { return c.rt.Clock.Now() },
		Log:    &pickrules.Log{Path: filepath.Join(c.dataRoot(), pickLogFile)},
	}
}
