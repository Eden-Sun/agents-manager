package quota

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func (d CodexDeps) StoreRollout(ctx context.Context, fence ports.HostFence, runID string, reading promptcache.RateLimits) {
	host := string(fence.HostID)
	rows, err := d.Runs(ctx, host)
	if err != nil {
		slog.Debug("codex rollout quota: query failed", "host", host, "error", err)
		return
	}
	for _, r := range rows {
		if r.RunID != runID || r.Started == nil {
			continue
		}
		started, ok := qm.ParseUTC(*r.Started)
		if !ok || reading.At.Before(started) || d.undecided(host, r.Identity) {
			return
		}
		windows := make([]qm.CodexRolloutWindow, 0, len(reading.Windows))
		for _, w := range reading.Windows {
			windows = append(windows, qm.CodexRolloutWindow(w))
		}
		q := qm.QuotaFromCodexRollout(windows, reading.Plan, reading.At, r.Identity)
		if q == nil {
			return
		}
		if err := d.Store.SetFenced(host, d.Base(host, "codex", r.Identity), *q, qmFence(fence)); err != nil {
			slog.Debug("codex rollout quota: dropped", "host", host, "error", err)
		}
		return
	}
}

type ColdStore interface {
	AddColdSample(key string, s qm.ColdSample)
	ColdRate(key, model string) (qm.ColdRate, bool)
}

func (d CodexDeps) LearnCold(ctx context.Context, fence ports.HostFence, runID, model string, calls []promptcache.ColdCall) (*promptcache.ColdRate, bool) {
	host := string(fence.HostID)
	rows, err := d.Runs(ctx, host)
	if err != nil {
		slog.Debug("codex cold cache cost: query failed", "host", host, "error", err)
		return nil, false
	}
	for _, r := range rows {
		if r.RunID != runID {
			continue
		}
		key := qm.QuotaKey(host, d.Base(host, "codex", r.Identity))
		if r.Started != nil {
			if started, ok := qm.ParseUTC(*r.Started); ok {
				for _, c := range calls {
					if !c.At.Before(started) {
						d.Cold.AddColdSample(key, qm.ColdSample(c))
					}
				}
			}
		}
		rate, ok := d.Cold.ColdRate(key, model)
		if !ok {
			return nil, true
		}
		out := promptcache.ColdRate(rate)
		return &out, true
	}
	return nil, false
}
