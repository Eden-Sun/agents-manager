package spoolreplay

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	replayRetries    = 40
	replayRetryEvery = 15 * time.Second
)

func (r *Replayer) admit(bot string) bool {
	r.gatesMu.Lock()
	defer r.gatesMu.Unlock()
	now := r.Clock.MonoNow()
	hookrecv.PruneGates(r.gates, now)
	return r.gate(bot).Admit(now)
}

func (r *Replayer) gate(bot string) *hookrecv.DrainGate {
	g := r.gates[bot]
	if g == nil {
		g = &hookrecv.DrainGate{}
		r.gates[bot] = g
	}
	return g
}

func (r *Replayer) DrainCoalesced(ctx context.Context, host, bot string) (int, error) {
	if !r.admit(bot) {
		return 0, nil
	}
	n, err := r.DrainRemote(ctx, host, bot)
	if err != nil {
		return 0, err
	}
	r.finishDrain(host, bot, n)
	return n, nil
}

func (r *Replayer) DrainCoalescedIfIdle(ctx context.Context, host, bot string) (int, error) {
	guard, ok := r.Locks.TryLockBot(ports.BotID(bot))
	if !ok {
		return 0, nil
	}
	defer guard.Unlock()
	if !r.admit(bot) {
		return 0, nil
	}
	n, _, err := r.drainLocked(ctx, guard, host)
	if err != nil {
		return 0, err
	}
	guard.Unlock()
	r.finishDrain(host, bot, n)
	return n, nil
}

func (r *Replayer) finishDrain(host, bot string, n int) {
	r.gatesMu.Lock()
	again := r.gate(bot).TakeAgain()
	r.gatesMu.Unlock()
	var delay time.Duration
	switch {
	case again:
		delay = hookrecv.DrainWindow
	case n == 0:
		delay = hookrecv.DrainRetry
	default:
		return
	}
	r.Bg.Go(r.life, "remote drain follow-up", func(ctx context.Context) {
		select {
		case <-ctx.Done():
			return
		case <-r.Clock.After(delay):
		}
		if _, err := r.DrainRemote(ctx, host, bot); err != nil {
			slog.Debug("follow-up drain failed", "bot_id", bot, "host", host, "error", err)
		}
	})
}

func (r *Replayer) liveBots(ctx context.Context, host string) (ids []string, err error) {
	err = r.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id\n"+
			"         WHERE b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.host = ? ORDER BY b.created_at", host)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

func (r *Replayer) RunScanner(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.Clock.After(hookrecv.ScanEvery):
		}
		r.ScanOnce(ctx)
	}
}

func (r *Replayer) ScanOnce(ctx context.Context) {
	r.replayLocalSpools(ctx)
	var wg sync.WaitGroup
	for _, host := range r.Hosts.ConnectedRemotes(ctx) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if v := recover(); v != nil {
					slog.Warn("remote spool scan task failed", "host", host, "panic", v)
				}
			}()
			r.scanRemoteHost(ctx, host)
		}()
	}
	wg.Wait()
}

func (r *Replayer) scanRemoteHost(ctx context.Context, host string) {
	fence, connected := r.Hosts.Fence(ctx, host)
	if ctx.Err() != nil || !connected {
		return
	}
	out, err := r.exec(ctx, fence, hookrecv.ScanScript(hosts.RemoteRootFor(r.Instance, r.Instance != "")))
	if err != nil {
		slog.Debug("spool scan failed", "host", host, "error", err)
		return
	}
	pending := map[string]bool{}
	for line := range strings.Lines(out) {
		if id := strings.TrimSpace(line); id != "" {
			pending[id] = true
		}
	}
	if len(pending) == 0 {
		return
	}
	bots, err := r.liveBots(ctx, host)
	if err != nil {
		return
	}
	for _, bot := range bots {
		if ctx.Err() != nil {
			return
		}
		if !pending[bot] {
			continue
		}
		if _, err := r.DrainCoalescedIfIdle(ctx, host, bot); err != nil {
			slog.Debug("scanned drain failed", "bot_id", bot, "host", host, "error", err)
		}
	}
}

func (r *Replayer) replayLocalSpools(ctx context.Context) int {
	bots, err := r.liveBots(ctx, localHost)
	if err != nil {
		slog.Debug("local spool scan: could not list bots", "error", err)
		return 0
	}
	total := 0
	for _, bot := range bots {
		if ctx.Err() != nil {
			break
		}
		if !ports.ValidID(bot) || !r.hasLocalSpool(ctx, bot) {
			continue
		}
		n, _, err := r.ReplaySpoolIfIdle(ctx, bot)
		if err != nil {
			slog.Warn("local spool replay failed; next scan retries", "bot_id", bot, "error", err)
		}
		total += n
	}
	return total
}

func (r *Replayer) ReplayHost(ctx context.Context, host string) {
	if ctx.Err() != nil || r.replayHostPass(ctx, host) || ctx.Err() != nil {
		return
	}
	r.Bg.Go(r.life, "remote spool replay retry", func(ctx context.Context) {
		for range replayRetries {
			select {
			case <-ctx.Done():
				return
			case <-r.Clock.After(replayRetryEvery):
			}
			if r.replayHostPass(ctx, host) {
				return
			}
		}
		slog.Error("spool replay still failing after retries; spools stay on the host until the next reconnect", "host", host)
	})
}

func (r *Replayer) replayHostPass(ctx context.Context, host string) bool {
	if ctx.Err() != nil {
		return false
	}
	bots, err := r.liveBots(ctx, host)
	if err != nil {
		slog.Warn("spool replay: could not list the host's bots; will retry", "host", host, "error", err)
		return false
	}
	ok := true
	for _, bot := range bots {
		if ctx.Err() != nil {
			return false
		}
		if _, err := r.ReplaySpool(ctx, bot); err != nil {
			slog.Warn("spool replay failed; will retry", "bot_id", bot, "host", host, "error", err)
			ok = false
		}
	}
	return ok
}

func (r *Replayer) hasLocalSpool(ctx context.Context, bot string) bool {
	for _, name := range []string{spoolName, claimName, stageName} {
		if r.exists(ctx, filepath.Join(r.DataDir, "bots", bot, name)) {
			return true
		}
	}
	return false
}
