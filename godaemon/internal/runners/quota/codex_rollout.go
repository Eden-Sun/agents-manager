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
		if !ok || reading.At.Before(started) {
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
