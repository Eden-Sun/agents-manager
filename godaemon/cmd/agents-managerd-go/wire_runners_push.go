package main

import (
	"context"
	"runtime/debug"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	rwire "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/webpush"
)

const stepExtraNotifiers = 190

type runnersPush struct{ c *core }

var (
	_ rwire.QuotaPusher      = runnersPush{}
	_ rwire.QuotaPushClearer = runnersPush{}
	_ rwire.ExpiryPusher     = runnersPush{}
	_ rwire.ExpiryClearer    = runnersPush{}
	_ rwire.KickPusher       = runnersPush{}
	_ runaux.PushSink        = runnersPush{}
)

func (p runnersPush) service() *webpush.Service { return p.c.misc.push }

func (p runnersPush) SpawnQuotaPush(ctx context.Context, host, base string, bucket, until *string, quotaKey string) {
	p.service().SpawnQuotaPush(ctx, host, base, bucket, until, quotaKey)
}

func (p runnersPush) SpawnLoginExpiryPush(ctx context.Context, host, account, stage string, expiresAtMS int64) {
	p.service().SpawnLoginExpiryPush(ctx, host, account, stage, expiresAtMS)
}

func (p runnersPush) SpawnAgyKickstartPush(ctx context.Context, title, body, tag string) {
	p.service().SpawnAgyKickstartPush(ctx, title, body, tag)
}

func (p runnersPush) SettingEnabled(ctx context.Context, key string) bool {
	return p.service().SettingEnabled(ctx, key)
}

func (p runnersPush) SendPlain(ctx context.Context, payload map[string]any) {
	p.service().SendPlain(ctx, payload)
}

func (p runnersPush) ClearQuota(quotaKey string) { p.service().AuthQuota().ClearQuota(quotaKey) }

func (p runnersPush) ClearLoginExpiry(host, account string) {
	p.service().AuthQuota().ClearLoginExpiry(host, account)
}

func (p runnersPush) clearAuth(host, kind, identity string) {
	p.service().AuthQuota().ClearAuth(host, kind, identity)
}

func buildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" && s.Value != "" {
			return s.Value[:min(len(s.Value), 9)]
		}
	}
	return "unknown"
}

type heldBotsSnapshot struct{ c *core }

func (s heldBotsSnapshot) recentlyHeld(bot string) bool {
	w := s.c.lcSend.send
	return w != nil && w.Queue != nil && w.Queue.RecentlyHeld(bot)
}

func (s heldBotsSnapshot) SnapshotWithHeldBots(ctx context.Context) map[string]any {
	c := s.c
	snap := c.run.quotaStore.Snapshot(c.hosts.auth.Names())
	byKey := map[string][]any{}
	for _, bot := range rq.HeldCodexBots(ctx, c.store, s.recentlyHeld) {
		var host string
		err := c.store.Read(func(q db.CoreConn) (err error) {
			host, err = db.BotHost(ctx, q, bot.ID)
			return err
		})
		if err != nil {
			continue
		}
		base := qm.QuotaBaseForHost(c.run.peers.quotaIDs, host, "codex", bot.Identity)
		key := qm.QuotaKey(host, base)
		byKey[key] = append(byKey[key], bot.Name)
	}
	kinds, _ := snap["kinds"].(map[string]any)
	for key, names := range byKey {
		if cell, ok := kinds[key].(map[string]any); ok {
			cell["held_bots"] = names
		}
	}
	return snap
}

type claudeKeys struct{ c *core }

func (k claudeKeys) ClaudeKeyFile(context.Context) string {
	cfg, err := k.c.hosts.cfg.Get()
	if err != nil {
		return ""
	}
	return cfg.ClaudeAPI.KeyFile
}

func (k claudeKeys) ReadKey(ctx context.Context, path string) (string, error) {
	if k.c.rt.Mode != ports.ModeLive {
		return "", k.c.deny.refuse("讀 API 金鑰")
	}
	return keyfile.Store{Files: k.c.rt.LocalFS, Config: k.c.rt.ConfigReader}.ReadKey(ctx, path)
}

type sealedModelsAPI struct{ deny *denyPort }

func (a sealedModelsAPI) ModelsPage(context.Context, string, *string) (any, error) {
	return nil, a.deny.refuse("Anthropic Models API")
}

func (c *core) claudeModelsAPI() runaux.ClaudeModelsAPI {
	if c.rt.Mode != ports.ModeLive {
		return sealedModelsAPI{c.deny}
	}
	return anthropic.ModelsClient{HTTP: apibotcore.NewLiveHTTP()}
}

func wireRunnersPush(c *core) {
	c.schedules.peers.Push = func() (*webpush.Service, ports.Mode) { return c.misc.push, c.pushSender().PortMode() }
	push := runnersPush{c}
	scan := &runaux.NewModelsScanner{
		Files:     c.rt.LocalFS,
		DataDir:   c.shadowRoot,
		Hosts:     runaux.AuthorityHostTable{Auth: c.hosts.auth, Hosts: c.hosts.auth, Entries: c.hosts.auth},
		Models:    c.run.models,
		ClaudeAPI: c.claudeModelsAPI(),
		Keys:      claudeKeys{c},
		Push:      push,
	}
	c.recover = append(c.recover, step{order: stepExtraNotifiers, name: "webpush extra notifiers", run: func(context.Context) error {
		webpush.WireExtraNotifiers(c.lifetime(), push.service(), buildRevision(), supervisorinbox.SetInboxObserver)
		return nil
	}})
	c.loops = append(c.loops,
		loop{name: webpush.IncidentLoopName, run: func(ctx context.Context) { webpush.NewIncidentLoop(push.service(), c.bus).Run(ctx) }},
		loop{name: webpush.MainLoopName, run: func(ctx context.Context) { webpush.NewMainLoop(push.service(), c.bus).Run(ctx) }},
		loop{name: webpush.NewModelsLoopName, restartable: true, run: func(ctx context.Context) {
			(&webpush.NewModelsLoop{Svc: push.service(), Scan: scan}).Run(ctx)
		}},
		loop{name: webpush.ResetCreditLoopName, restartable: true, run: func(ctx context.Context) {
			(&webpush.ResetCreditLoop{Svc: push.service(), Snapshot: heldBotsSnapshot{c}}).Run(ctx)
		}},
	)
}
