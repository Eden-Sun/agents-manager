package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/miscreads"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/quotaapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/resetsnooze"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	supstore "github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

var miscStateGaps = map[string]string{
	"quota pollers": "misc M4（#2564）：wireRunnersQuota 的 codex、claude、grok 三份 deps 是區域變數，core 上拿不到；露出後在 quotaPollers 回傳並給 true。未接前 live 的 GET /api/quota?refresh=1、POST /api/quota/probe、POST /api/quota/reset-credit/use 整條轉 Rust",
}

type quotaPollers struct {
	codex  *rq.CodexDeps
	claude *rq.ClaudeDeps
	grok   *rq.GrokDeps
}

func (c *core) quotaPollers() (quotaPollers, bool) { return quotaPollers{}, false }

func wireMiscState(c *core) error {
	if err := miscreads.Configure(miscreads.Runtime{
		Judge: &miscreads.Judge{Config: c.hosts.cfg, Keys: judgeKeys{c}, Store: c.store},
		Mem:   c.misc.mem,
		Models: &miscreads.Models{
			Cache: c.run.modelsCache, Lister: c.run.models, Refresher: c.run.modelsRefresh, Prefs: c.run.kindPrefs,
			BotHost: c.botHost,
			HasRole: func(ctx context.Context, bot string) (bool, error) {
				role, err := supstore.RoleOfBot(ctx, c.store, bot)
				return role != nil, err
			},
		},
		Known: c.hostKnown,
	}); err != nil {
		return err
	}
	c.onShutdown = append(c.onShutdown, miscreads.Reset)

	rt := quotaapi.Runtime{
		Known:    c.hostKnown,
		Snapshot: heldBotsSnapshot{c}.SnapshotWithHeldBots,
		Snooze:   resetsnooze.Store{FS: c.rt.LocalFS, Dir: c.shadowRoot},
		Now:      c.rt.Clock.Now,
		Hosts:    c.pollableHosts,
		Background: func(name string, fn func(context.Context)) {
			c.rt.BgTasks.Go(c.lifetime(), name, fn)
		},
	}
	if c.rt.Mode != ports.ModeLive {
		c.sealQuotaActions(&rt)
	} else if p, ok := c.quotaPollers(); ok && c.run.agy != nil && c.hostSvc.muse != nil {
		rt.Refreshers = []quotaapi.Refresher{
			{Kind: "codex", Run: p.codex.RefreshCodex},
			{Kind: "claude", Run: p.claude.RefreshClaude},
			{Kind: "grok", Run: p.grok.RefreshGrok},
			{Kind: "agy", Run: c.run.agy.RefreshAgy},
			{Kind: "muse", Run: c.hostSvc.muse.RefreshMuse},
		}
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
		return func(context.Context, string) (bool, error) { return false, c.deny.refuse(kind + " 額度探測") }
	}
	for _, kind := range qm.KINDS {
		rt.Refreshers = append(rt.Refreshers, quotaapi.Refresher{Kind: kind, Run: refresh(kind)})
	}
	rt.Probe = func(context.Context, string, *string) (string, qm.Quota, error) {
		return "", qm.Quota{}, c.deny.refuse("claude /usage 探測")
	}
	rt.Redeem = c.quotaRedeem(refresh("codex"))
	rt.Redeem.Home = func(context.Context, string, string) (*string, error) {
		return nil, c.deny.refuse("讀 codex 身分的家目錄")
	}
	rt.Redeem.Consume = func(context.Context, string, *string, string, map[string]any) (any, error) {
		return nil, c.deny.refuse("兌換 codex 額度重置券")
	}
}
