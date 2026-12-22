package main

import (
	"context"
	"log/slog"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/deferredlive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
)

type apiPatching struct{ c *core }

var _ apicore.BotPatching = apiPatching{}

func (p apiPatching) FleetOperatorOver(ctx context.Context, caller string, target db.Bot) (bool, error) {
	if p.c == nil || p.c.rt.ConfigReader == nil {
		return false, apiPortMissing("FleetOperatorOver")
	}
	d := deps.Current()
	if d == nil || d.DB == nil {
		return false, apiPortMissing("FleetOperatorOver")
	}
	rv := auth.Resolver{DB: d.DB, FleetOperators: p.c.fleetOperators}
	return rv.FleetOperatorOverPatch(ctx, caller, target)
}

func (p apiPatching) ModelOnlyPatch(ctx context.Context, caller, target string) (bool, error) {
	if p.c == nil || p.c.rt.ConfigReader == nil {
		return false, apiPortMissing("ModelOnlyPatch")
	}
	d := deps.Current()
	if d == nil || d.DB == nil {
		return false, apiPortMissing("ModelOnlyPatch")
	}
	rv := auth.Resolver{DB: d.DB, FleetOperators: p.c.fleetOperators}
	return rv.ModelOnlyPatch(ctx, caller, target)
}

func (p apiPatching) LaunchRev(bot db.Bot) string {
	return launchrev.Of(bot)
}

func (p apiPatching) StampLaunchRevIfMissing(ctx context.Context, run db.Run, bot db.Bot) error {
	if p.c == nil || p.c.store == nil {
		return apiPortMissing("store")
	}
	return p.c.store.Write(ctx, func(q db.CoreConn) error {
		return launchrev.StampIfMissing(ctx, q, run, bot)
	})
}

func (p apiPatching) LaunchRevStale(bot db.Bot, run db.Run) bool {
	return launchrev.IsStale(bot, run)
}

func (p apiPatching) ApplyLiveInterrupting(ctx context.Context, botID string, fields []string, baseline, target string) (apicore.LiveOutcome, bool) {
	slash := p.slash()
	if slash == nil {
		return apicore.LiveOutcome{Kind: apicore.LiveFailed, Reason: "not_wired"}, false
	}
	out, interrupted := slash.ApplyLiveSettingInterrupting(ctx, botID, fields, baseline, target)
	kind := apicore.LiveFailed
	switch out.Kind {
	case prompt.LiveApplied:
		kind = apicore.LiveApplied
	case prompt.LiveBookkeepingPending:
		kind = apicore.LiveBookkeepingPending
	case prompt.LiveFailed:
	}
	return apicore.LiveOutcome{Kind: kind, Reason: out.Reason}, interrupted
}

func (p apiPatching) IsBusyReason(reason string) bool {
	return deferredlive.IsBusyReason(reason)
}

func (p apiPatching) DeferLive(botID string, fields []string, baseline, target string, waitForTurnEnd bool) bool {
	svc := p.deferred()
	if svc == nil {
		return false
	}
	return svc.Defer(botID, fields, baseline, target, waitForTurnEnd)
}

func (p apiPatching) RelabelTab(botID string) {
	c := p.c
	if c == nil || c.store == nil {
		return
	}
	ctx := c.lifetime()
	var bot *db.Bot
	var run *db.Run
	if err := c.store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil || bot == nil {
			return err
		}
		if bot.ParentBotID != nil {
			return nil
		}
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	}); err != nil || bot == nil || bot.ParentBotID != nil || run == nil || run.TabID == nil {
		return
	}
	pane, ok := c.apiPaneForRun(ctx, *run)
	if !ok {
		return
	}
	if err := pane.herdr.TabRename(ctx, pane.fence, pane.session, *run.TabID, start.TabLabel(*bot)); err != nil {
		slog.Warn("tab rename failed", "bot", botID, "err", err)
	}
}

func (p apiPatching) slash() *prompt.Slash {
	if p.c == nil || p.c.lcSend.send == nil {
		return nil
	}
	return p.c.lcSend.send.Slash
}

func (p apiPatching) deferred() *deferredlive.Service {
	if p.c == nil || p.c.lcSend.send == nil {
		return nil
	}
	return p.c.lcSend.send.Deferred
}
