package main

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/miscreads"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/quotaapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota/forecastsvc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/resetsnooze"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	supstore "github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

type quotaPollers struct {
	codex  *rq.CodexDeps
	claude *rq.ClaudeDeps
	grok   *rq.GrokDeps
}

func wireMiscState(c *core) error {
	hasRole := func(ctx context.Context, bot string) (bool, error) {
		role, err := supstore.RoleOfBot(ctx, c.store, bot)
		return role != nil, err
	}
	if err := miscreads.Configure(miscreads.Runtime{
		Judge: &miscreads.Judge{Config: c.hosts.cfg, Keys: judgeKeys{c}, Store: c.store},
		Mem:   c.misc.mem,
		Models: &miscreads.Models{
			Quotas: apiRelayQuota{c}, Identities: apiRelayQuota{c},
			Cache: c.run.modelsCache, Lister: c.run.models, Refresher: c.run.modelsRefresh, Prefs: c.run.kindPrefs,
			BotHost: c.botHost,
			HasRole: hasRole,
		},
		Known: c.hostKnown,
	}); err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, miscreads.Reset)

	rt := quotaapi.Runtime{
		Known:    c.hostKnown,
		Snapshot: heldBotsSnapshot{c}.SnapshotWithHeldBots,
		Snooze:   resetsnooze.Store{FS: c.rt.LocalFS, Dir: c.dataRoot()},
		Now:      c.rt.Clock.Now,
		NewTimer: c.rt.Clock.NewTimer,
		Hosts:    c.pollableHosts,
		HasRole:  hasRole,
		Background: func(name string, fn func(context.Context)) {
			c.rt.BgTasks.Go(c.lifetime(), name, fn)
		},
	}
	if c.run.quotaStore != nil {
		rt.History = c.run.quotaStore.History
		rt.Forecast = (&forecastsvc.Service{
			Readings: c.run.quotaStore.Readings,
			Samples:  qm.SQLCache{DB: c.conn}.SamplesSince,
			Now:      c.rt.Clock.Now,
		}).Annotate
	}
	if c.rt.Mode != ports.ModeLive {
		c.sealQuotaActions(&rt)
	} else {
		p := c.run.pollers
		rt.Refreshers = manualRefresh{
			sleep:  c.rt.Clock.Sleep,
			codex:  p.codex.RefreshCodex,
			claude: p.claude.RefreshClaude,
			grok:   p.grok.RefreshGrok,
			agy:    c.run.agy.RefreshAgy,
			muse:   c.hostSvc.muse.RefreshMuse,
		}.refreshers()
		rt.Probe = p.claude.ForceProbe
		rt.Redeem = c.quotaRedeem(p.codex.RefreshCodex)
		rt.Redeem.Home = func(ctx context.Context, host, identity string) (*string, error) {
			return c.run.models.IdentityHome(ctx, host, &identity, "codex", "CODEX_HOME")
		}
		rt.Redeem.Consume = func(ctx context.Context, host string, home *string, method string, params map[string]any) (any, error) {
			return c.run.models.CodexRPC(ctx, host, home, method, params)
		}
	}
	if err := quotaapi.Configure(rt); err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, quotaapi.Reset)
	return nil
}

type refreshFunc = func(context.Context, string) (bool, error)

type manualRefresh struct {
	sleep                          func(context.Context, time.Duration) error
	codex, claude, grok, agy, muse refreshFunc
}

func (m manualRefresh) refreshers() []quotaapi.Refresher {
	retry := func(f refreshFunc) refreshFunc { return rq.RetrySuperseded(m.sleep, f) }
	return []quotaapi.Refresher{
		{Kind: "codex", Run: retry(m.codex)},
		{Kind: "claude", Run: retry(m.claude)},
		{Kind: "grok", Run: retry(m.grok)},
		{Kind: "agy", Run: m.agy},
		{Kind: "muse", Run: retry(m.muse)},
	}
}

func (c *core) quotaRedeem(refreshCodex func(context.Context, string) (bool, error)) *quotaapi.Redeem {
	return &quotaapi.Redeem{
		Get: c.run.quotaStore.Get,
		Base: func(host string, identity *string) string {
			return qm.QuotaBaseForHost(c.run.peers.quotaIDs, host, "codex", identity)
		},
		RefreshCodex: refreshCodex,
		Held: func(ctx context.Context) []db.Bot {
			return rq.HeldCodexBots(ctx, c.store, heldBotsSnapshot{c}.recentlyHeld)
		},
		BotHost: c.botHost,
		Prompt: func(ctx context.Context, bot, text, crid string) error {
			from := responder.DaemonSender
			_, err := c.lcSend.send.Orchestrator.PromptRelayed(ctx, bot, text, crid, nil, &from)
			return err
		},
	}
}

func (c *core) sealQuotaActions(rt *quotaapi.Runtime) {
	refresh := func(kind string) func(context.Context, string) (bool, error) {
		return func(context.Context, string) (bool, error) { return false, c.outbound.guard(kind + " 額度探測") }
	}
	for _, kind := range qm.KINDS {
		rt.Refreshers = append(rt.Refreshers, quotaapi.Refresher{Kind: kind, Run: refresh(kind)})
	}
	rt.Probe = func(context.Context, string, *string) (string, qm.Quota, error) {
		return "", qm.Quota{}, c.outbound.guard("claude /usage 探測")
	}
	rt.Redeem = c.quotaRedeem(refresh("codex"))
	rt.Redeem.Home = func(context.Context, string, string) (*string, error) {
		return nil, c.outbound.guard("讀 codex 身分的家目錄")
	}
	rt.Redeem.Consume = func(context.Context, string, *string, string, map[string]any) (any, error) {
		return nil, c.outbound.guard("兌換 codex 額度重置券")
	}
}
