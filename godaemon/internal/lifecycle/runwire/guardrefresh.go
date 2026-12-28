package runwire

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const guardBotsSQL = `SELECT r.bot_id, r.id FROM runs r JOIN bots b ON b.id = r.bot_id JOIN projects p ON p.id = b.project_id
          WHERE p.host = ? AND r.state = 'running' AND b.deleted_at IS NULL AND p.deleted_at IS NULL
            AND b.inject_hooks != 0 AND b.kind IN ('claude','muse-claude','agy','grok')`

var guardRetryWaits = [...]time.Duration{0, time.Minute, 5 * time.Minute, 15 * time.Minute}

type GuardRefresher struct {
	Run           *Run
	Connected     func(ctx context.Context, host string) bool
	InterruptHook func(ctx context.Context, host string) *bool
	SetPending    func(host string, pending []setup.GuardPending)
}

func (g GuardRefresher) Spawn(ctx context.Context, host string) {
	rt := g.Run.Base.RT
	if ctx.Err() != nil {
		return
	}
	rt.BgTasks.Go(ctx, "remote kill-guard refresh", func(ctx context.Context) {
		for i, wait := range guardRetryWaits {
			if wait > 0 && rt.Clock.Sleep(ctx, wait) != nil {
				return
			}
			if !g.Connected(ctx, host) {
				return
			}
			err := g.Once(ctx, host)
			switch {
			case err == nil:
				return
			case i+1 < len(guardRetryWaits):
				slog.Warn("could not refresh the remote hook scripts; will retry", "host", host, "attempt", i+1, "error", err)
			default:
				slog.Warn("gave up refreshing the remote hook scripts until this host reconnects or the daemon restarts", "host", host, "error", err)
			}
		}
	})
}

func (g GuardRefresher) Once(ctx context.Context, host string) error {
	if host == LocalHost || !g.Connected(ctx, host) {
		return nil
	}
	deps := g.Run.Setup
	h, ok := deps.Hosts.Lookup(ctx, host)
	if !ok {
		return errors.New("host " + host + " has no current fence")
	}
	return errors.Join(g.refreshHooks(ctx, h), g.refreshGuards(ctx, h))
}

func (g GuardRefresher) refreshHooks(ctx context.Context, h setup.Host) error {
	r, err := g.Run.Setup.RefreshRemoteHooks(ctx, h)
	if err != nil {
		return fmt.Errorf("remote hook.sh: %w", err)
	}
	if r.Updated > 0 {
		slog.Info("remote hook.sh updated; running bots pick it up on their next hook", "host", h.Name, "bots", r.Updated)
	}
	if len(r.OtherLayout) > 0 {
		slog.Info("left older remote hook.sh files alone; a start of these bots replaces them", "host", h.Name, "bots", r.OtherLayout)
	}
	if len(r.Failed) > 0 {
		return fmt.Errorf("remote hook.sh: could not replace it for %s", strings.Join(r.Failed, ", "))
	}
	return nil
}

func (g GuardRefresher) refreshGuards(ctx context.Context, h setup.Host) error {
	host, deps := h.Name, g.Run.Setup
	bots, err := g.runningBots(ctx, host)
	if err != nil {
		return err
	}
	agents, err := deps.Config.AgentsFresh(ctx)
	if err != nil {
		return err
	}
	var interrupt *bool
	if g.InterruptHook != nil {
		interrupt = g.InterruptHook(ctx, host)
	}
	r, err := deps.RefreshRemoteGuards(ctx, h, agents.TimeZone(), bots, interrupt)
	if err != nil {
		return err
	}
	if r.GuardUpdated {
		slog.Info("remote kill-guard.sh updated; running bots pick it up on their next tool call", "host", host)
	}
	if len(r.ConfigsUpdated) > 0 {
		slog.Info("rewrote remote hook settings for running bots", "host", host, "bots", r.ConfigsUpdated)
	}
	for _, f := range r.Failed {
		slog.Warn("could not refresh this bot's remote kill-guard settings", "host", host, "bot", f.Bot, "error", f.Error)
	}
	if len(r.Pending) > 0 {
		names := make([]string, len(r.Pending))
		for i, p := range r.Pending {
			names[i] = p.BotName
		}
		slog.Warn("these running bots loaded an older kill-guard hook config; restart them to apply", "host", host, "bots", names)
	}
	g.SetPending(host, r.Pending)
	return nil
}

func (g GuardRefresher) runningBots(ctx context.Context, host string) ([]setup.GuardBot, error) {
	var out []setup.GuardBot
	if err := g.Run.Base.Store.Read(func(q db.CoreConn) error {
		ids, err := guardRuns(ctx, q, host)
		if err != nil {
			return err
		}
		for _, id := range ids {
			bot, err := db.Fetch[db.Bot](ctx, q, id[0])
			if err != nil {
				return err
			}
			if bot == nil {
				continue
			}
			caged, err := db.IsCaged(ctx, q, bot.ID)
			if err != nil {
				return err
			}
			if !caged {
				out = append(out, setup.GuardBot{Bot: *bot, RunID: id[1]})
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	identities := g.Run.Setup.Identities(ctx, host)
	for i := range out {
		env := map[string]string{}
		maps.Copy(env, setup.BotEnv(out[i].Bot))
		if name := out[i].Bot.Identity; name != nil && *name != "" {
			if id, ok := tools.IdentityForHost(identities, *name); ok {
				maps.Copy(env, id.Env)
			}
		}
		out[i].Env = env
	}
	return out, nil
}

func guardRuns(ctx context.Context, q db.CoreConn, host string) ([][2]string, error) {
	rows, err := q.QueryContext(ctx, guardBotsSQL, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var r [2]string
		if err := rows.Scan(db.StrictDests(&r[0], &r[1])...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
