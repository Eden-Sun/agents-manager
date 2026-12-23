package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/botstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/limitmenu"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/turboapply"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/turbo/turbostate"
)

func (c *core) turboEnabled() bool {
	on, err := c.turboMode()
	if err != nil {
		slog.Warn("turbo: cannot read the mode", "error", err)
	}
	return err == nil && on
}

func (c *core) turboMode() (bool, error) {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		return false, err
	}
	return cfg.Turbo.Enabled, nil
}

func (c *core) turboView(ctx context.Context, bot db.Bot, run *db.Run) (any, any) {
	if c.turbo != nil {
		return c.turbo.View(ctx, bot, run)
	}
	if bot.Model == nil {
		return nil, nil
	}
	return *bot.Model, nil
}

func wireTurboApply(c *core) error {
	if c.hosts.cclass == nil || c.lcRun.start == nil {
		return nil
	}
	applier, err := turboapply.New(turboapply.Deps{
		Enabled: c.turboMode,
		Decide: func(ctx context.Context, bot db.Bot) (turbo.Decision, error) {
			return turbostate.Resolve(ctx, c.conn, bot)
		},
		Launch: func(ctx context.Context, bot db.Bot) (turbo.Decision, error) {
			return turbostate.ResolveLaunch(ctx, c.conn, bot)
		},
		Running: c.turboRunning,
		Latest:  c.turboLatestRun,
		HostOnline: func(ctx context.Context, e turboapply.Entry) bool {
			return botstatus.Connected(ctx, c.rt.HostRuntime, e.Bot, e.Host)
		},
		Restart: c.turboRestart,
		Start:   c.turboStart,
		Changed: c.turboAnnounce,
		Go: func(ctx context.Context, name string, fn func(context.Context)) {
			c.rt.BgTasks.Go(c.lifetime(), name, fn)
		},
		Now: time.Now,
	})
	if err != nil {
		return err
	}
	c.turbo = applier
	if c.lcSend.send.Deferred != nil {
		c.lcSend.send.Deferred.SetModelHeld(c.turboHoldsModel)
	}
	c.lcRun.start.SetComposerCheck(c.turboComposerHeld)
	c.hosts.cclass.Turbo = applier
	cclass.Configure(*c.hosts.cclass)
	c.loops = append(c.loops,
		loop{name: "turbo-apply", restartable: true, run: applier.Run},
		loop{name: "turbo-host-events", restartable: true, run: c.turboOnHostChange},
		loop{name: "turbo-turn-events", restartable: true, run: c.turboOnTurnEnd},
	)
	return nil
}

func (c *core) turboHoldsModel(ctx context.Context, botID string) bool {
	var bot *db.Bot
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, botID)
		return err
	}); err != nil || bot == nil {
		return false
	}
	decision, err := turbostate.Resolve(ctx, c.conn, *bot)
	if err != nil {
		slog.Warn("turbo: cannot decide", "bot", botID, "error", err)
		return false
	}
	return decision.Applies
}

func (p apiPatching) HoldsLiveModel(ctx context.Context, botID string) bool {
	return p.c != nil && p.c.turbo != nil && p.c.turboHoldsModel(ctx, botID)
}

func (c *core) turboRunning(ctx context.Context) ([]turboapply.Entry, error) {
	var out []turboapply.Entry
	err := c.store.Read(func(q db.CoreConn) error {
		bots, err := db.LiveBots(ctx, q)
		if err != nil {
			return err
		}
		runs, err := db.AllActiveRuns(ctx, q)
		if err != nil {
			return err
		}
		active := map[string]db.Run{}
		for _, r := range runs {
			if r.State == "running" {
				active[r.BotID] = r
			}
		}
		for _, bot := range bots {
			run, ok := active[bot.ID]
			if !ok {
				continue
			}
			to, err := db.BotHandedOffTo(ctx, q, bot.ID)
			if err != nil {
				return err
			}
			if to != nil {
				continue
			}
			host, err := db.BotHost(ctx, q, bot.ID)
			if err != nil {
				return err
			}
			out = append(out, turboapply.Entry{Bot: bot, Host: host, Run: run})
		}
		return nil
	})
	return out, err
}

func (c *core) turboLatestRun(ctx context.Context, botID string) (run *db.Run, err error) {
	err = c.store.Read(func(q db.CoreConn) error {
		bot, err := db.Fetch[db.Bot](ctx, q, botID)
		if err != nil || bot == nil || bot.DeletedAt != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, "SELECT id FROM runs WHERE bot_id = ? ORDER BY rowid DESC LIMIT 1", botID)
		if err != nil {
			return err
		}
		id := ""
		if rows.Next() {
			err = rows.Scan(db.StrictDests(&id)...)
		}
		if err == nil {
			err = rows.Err()
		}
		if closeErr := rows.Close(); err == nil {
			err = closeErr
		}
		if err != nil || id == "" {
			return err
		}
		run, err = db.Fetch[db.Run](ctx, q, id)
		return err
	})
	return run, err
}

func (c *core) turboRestart(ctx context.Context, e turboapply.Entry) error {
	if c.rt.HostRuntime == nil {
		return errors.New("host runtime is not wired")
	}
	fence, err := c.rt.HostRuntime.CurrentFence(ctx, e.Host)
	if err != nil {
		return err
	}
	if fence == nil {
		return errors.New("host has no current fence: " + e.Host)
	}
	expected := e.Run.ID
	_, err = c.lcRun.start.RestartBotWithHostFence(ctx, e.Bot.ID, ports.StartOpts{
		ResumeNative: true, ResumeRequired: true, RequireIdle: true, RefuseBackgroundJobs: true,
		RequireEmptyComposer: true, ExpectedRestartRun: &expected,
	}, *fence)
	return err
}

func (c *core) turboStart(ctx context.Context, e turboapply.Entry) error {
	_, err := c.lcRun.start.StartBotWith(ctx, e.Bot.ID, ports.StartOpts{
		ResumeNative: true, ResumeRequired: true, ResumeSession: e.Run.NativeSessionID,
	})
	return err
}

func (c *core) turboComposerHeld(ctx context.Context, run db.Run, bot db.Bot) string {
	pane, ok := c.apiPaneForRun(ctx, run)
	if !ok {
		return "composer_unreadable"
	}
	snapshot, err := c.lcSend.send.Draft.Snapshot(ctx, apiDraftPane{pane}, run, bot)
	if err != nil {
		return "composer_unreadable"
	}
	if state, _ := snapshot["state"].(string); state != "empty" {
		return "composer_" + state
	}
	return ""
}

func (c *core) turboAnnounce(ctx context.Context) {
	if c.rt.EventSink == nil {
		return
	}
	var ids []string
	if err := c.store.Read(func(q db.CoreConn) error {
		bots, err := db.LiveBots(ctx, q)
		for _, bot := range bots {
			if bot.Kind == turbo.Kind {
				ids = append(ids, bot.ID)
			}
		}
		return err
	}); err != nil {
		slog.Warn("turbo: cannot list bots to announce", "error", err)
		return
	}
	for _, id := range ids {
		if err := c.rt.EventSink.BotStatusChanged(ctx, id); err != nil {
			slog.Debug("turbo: bot_status not emitted", "bot", id, "error", err)
		}
	}
}

func (c *core) turboOnHostChange(ctx context.Context) {
	rx := c.bus.Subscribe()
	defer rx.Close()
	for {
		event, err := rx.Recv(ctx)
		var lagged *eventbus.LaggedError
		switch {
		case errors.As(err, &lagged):
		case err != nil:
			return
		case event.Kind != eventbus.KindHostChanged:
			continue
		}
		c.turbo.Poke()
	}
}

func (c *core) turboOnTurnEnd(ctx context.Context) {
	rx := c.turns.Subscribe()
	defer rx.Close()
	var later *time.Timer
	defer func() {
		if later != nil {
			later.Stop()
		}
	}()
	for {
		event, err := rx.Recv(ctx)
		var lagged *eventbus.LaggedError
		switch {
		case errors.As(err, &lagged):
		case err != nil:
			return
		case !event.IsDone():
			continue
		}
		if later != nil {
			later.Stop()
		}
		later = time.AfterFunc(turnEndSettle, c.turbo.Poke)
	}
}

const turnEndSettle = 5 * time.Second

func (c *core) newLimitMenu() (*limitmenu.Presser, error) {
	return limitmenu.New(limitmenu.Deps{
		Store: c.store, Routes: surveyRoutes{c}, Enabled: c.turboEnabled, TryBotLock: c.tryBotLock,
	})
}

func (c *core) tryBotLock(bot string) (func(), bool) {
	g, ok := c.rt.BotLock.TryLockBot(bot)
	if !ok {
		return nil, false
	}
	return g.Unlock, true
}

func (c *core) rmAutoApprove() bool {
	cfg, err := c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("dangerous rm: cannot read the auto-approve setting", "error", err)
	}
	return err == nil && cfg.Claude.AutoApproveDangerousRm
}
