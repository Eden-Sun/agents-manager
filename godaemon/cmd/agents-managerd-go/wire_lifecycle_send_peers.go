package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/nativeprompt"
	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/delivertext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/loginprompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/observed"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorowned"
)

const nativePromptTTLSecs = 300

var pendingSendPeers = map[string]string{
	"ArmStall":       "life L4：arm_stall／resend 還沒有 Go 實作",
	"AgyImagesBegin": "life L8：agy 圖片收集",
	"AgyDialog":      "life L9：agyscreen 沒有 blocking_dialog；未接時 agy 一律當成有對話框，不送、late proof 也不升級",
	"ResumeGate":     "life：go/2545 的 internal/lifecycle/resumegate 沒進 go/stage1；未接時 CLI bot 的送出一律回「尚未接上」、佇列每輪延後",
	"CodexNotices":   "life：Rust codex_notice 還沒有 Go 實作",
	"CodexHistory":   "cut：codexrollout 的歷史來源要起 codex app-server，影子模式不起；未接時只看 rollout 與畫面",
	"Attachments":    "life（prompt 套件）：prompt.Attachment 只有 ID、AgentPath，綁附件與組送出文字要的 Name、Mime、Size、Path 帶不過來；補欄位後包 runwire.StartingSends",
	"AttachTx":       "life（prompt 套件）：同 Attachments",
}

func (w lifecycleSendWiring) gaps() []string {
	var out []string
	for _, name := range w.send.Missing() {
		owner := pendingSendPeers[name]
		if owner == "" {
			owner = "沒有登記在 pendingSendPeers"
		}
		out = append(out, "peers."+name+" 尚未接上（"+owner+"）")
	}
	return out
}

func (c *core) bindSendPeers() {
	p := &c.lcSend.peers
	run, flags, native := c.lcRun, apiSendNowFlags{c}, sendNative{c}
	p.Stop, p.StartBot = run.stop, run.start.StartBot
	p.NoteRunGone, p.IdentityConfigDir = run.start.NoteRunGone, run.start.IdentityConfigDir
	p.ScheduleReconcileSettle = func(id ports.RunID, stuck string) {
		run.stop.Settler().Schedule(id, runstate.Settle{Kind: runstate.SettleReconcile, Stuck: stuck})
	}
	p.GrokPretrust = func(ctx context.Context, bot db.Bot, host, cwd string) []string {
		return run.peers.StartPreflight().Pretrust(ctx, bot, host, cwd)
	}
	p.UnwatchRunPane = c.unwatchRunPane
	p.RunIfCurrent = c.hosts.auth.RunIfCurrent
	p.Observed = sendObserver{c}
	p.CollectHooks = func(ctx context.Context, bot ports.BotID) (bool, error) {
		return c.lcPoll.spool.CollectLocked(ctx, sendHeldGuard{bot})
	}
	p.AgyLastWrite = c.agyLastWrite
	p.AgyModelUnlisted = func(ctx context.Context, bot db.Bot, host, model string) bool {
		_, unlisted := start.AgyModelUnlisted(ctx, sendModels{c}, bot, host, model)
		return unlisted
	}
	p.Models = sendModels{c}
	p.RelayQueueDenial = func(ctx context.Context, turn ports.TurnID) (*string, error) {
		d := c.api.relay.deps
		if d == nil {
			return nil, unwiredTurn("relay queue denial")
		}
		return d.QueueDenial(ctx, turn)
	}
	p.ObserveCodexScreen = func(ctx context.Context, run db.Run, screen string) {
		c.prompts.codexMigration.ObserveScreen(ctx, run, screen)
	}
	p.OwnsBot = func(ctx context.Context, bot db.Bot) (owns bool, err error) {
		err = c.store.Read(func(q db.CoreConn) error {
			owned, err := supervisorowned.Load(ctx, q)
			if err == nil {
				owns = owned.Owns(bot)
			}
			return err
		})
		return owns, err
	}
	p.ReplyCompose = func(text string, replyJSON *string) string {
		return delivertext.Candidates(text, nil, replyJSON)[0]
	}
	p.APINativePromptTTL, p.APINativePrompt = native.promptTTL, native.prompt
	p.CodexInstantInterrupt = func(ctx context.Context) bool { on, _ := flags.SendNowFlags(ctx); return on }
	p.AgySendNowSteer = func(ctx context.Context) bool { _, on := flags.SendNowFlags(ctx); return on }
	p.Quota.BillingIdentity = supervisorQuota{c: c}.BillingIdentity
	p.Quota.HostTarget = c.sendHostTarget
	p.Quota.QuotaBaseForHost = func(ctx context.Context, host ports.HostID, kind string, identity *string) string {
		return supervisorQuota{c: c, ids: c.run.peers.quotaIDs}.QuotaBaseForHost(ctx, host, kind, identity)
	}
	p.Quota.RestoreLimitHit = func(_ context.Context, host ports.HostID, base string, hit quota.LimitHit) bool {
		return c.run.quotaStore.RestoreLimitHit(host, base, hit)
	}
	p.Quota.LimitClearedSince = func(ctx context.Context, bot db.Bot, since time.Time) (cleared bool, err error) {
		err = c.store.Read(func(q db.CoreConn) (err error) {
			cleared, err = rq.LimitClearedSince(ctx, q, c.run.quotaStore, c.run.peers.quotaIDs, bot, since)
			return err
		})
		return cleared, err
	}
	run.peers.ComposeReply = p.ReplyCompose
}

func (c *core) bindTurnInputs() {
	in, w := &c.lcTurn.in, c.lcSend.send
	in.Start, in.Stop, in.Interrupts = c.lcRun.start, c.lcRun.stop, c.lcRun.stop
	in.Prompts, in.Slash, in.Locked = w.Orchestrator, w.Slash, lockedSender{w}
	in.Limits, in.AuthPush = turnLimits{c}, turnAuthPush{c}
	c.events.in.Nudge = sendNudge{w}
	c.events.in.Queue = sendQueueFlush{w: w, ctx: c.lifetime()}
}

type sendHeldGuard struct{ bot ports.BotID }

func (g sendHeldGuard) BotID() ports.BotID { return g.bot }

func (sendHeldGuard) Held() bool { return true }

func (sendHeldGuard) Unlock() {}

type turnLimits struct{ c *core }

var _ turnclose.LimitClearer = turnLimits{}

func (l turnLimits) ClearLimitHitForBot(ctx context.Context, bot db.Bot) error {
	d, err := l.c.run.limits.deps()
	if err != nil {
		return err
	}
	return rq.ClearLimitHitForBot(ctx, d, bot)
}

type turnAuthPush struct{ c *core }

var _ loginprompt.AuthPush = turnAuthPush{}

func (p turnAuthPush) SpawnAuthPush(ctx context.Context, host, kind, identity string) {
	p.c.misc.push.SpawnAuthPush(ctx, host, kind, identity)
}

func (p turnAuthPush) ClearAuthPush(host, kind, identity string) {
	p.c.misc.push.AuthQuota().ClearAuth(host, kind, identity)
}

func (p turnAuthPush) ClearAuthPushAllKinds(host, identity string) {
	p.c.misc.push.AuthQuota().ClearAuthAllKinds(host, identity)
}

type lockedSender struct{ w *sendwire.Wiring }

var _ turnports.LockedSender = lockedSender{}

func (l lockedSender) PromptExpectRunLocked(ctx context.Context, guard ports.BotLockGuard, bot, text, crid, run string) (ports.PromptOut, error) {
	return l.w.Orchestrator.PromptExpectRunLocked(ctx, guard, bot, text, crid, run)
}

func (l lockedSender) CompactLocked(ctx context.Context, guard ports.BotLockGuard, bot string, run *string) (prompt.LoginOut, error) {
	return l.w.Slash.CompactLocked(ctx, guard, bot, run)
}

func (c *core) unwatchRunPane(ctx context.Context, host ports.HostID, run db.Run) {
	if run.PaneID == nil {
		return
	}
	session, ok, err := c.hosts.sessions.SessionForRun(ctx, run)
	if err != nil || !ok {
		slog.Warn("cannot tell the session of an exited run; its pane watcher is left in place", "run", run.ID, "error", err)
		return
	}
	key := events.PaneKey{Host: host, Session: session, Pane: *run.PaneID}
	c.events.registry.Unwatch(key)
	c.events.registry.ForgetPaneState(key)
}

func (c *core) sendHostTarget(_ context.Context, host ports.HostID) (string, bool) {
	if host == hosts.LocalHost {
		return host, true
	}
	cfg, ok := c.remoteHostCfg(host)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%s:%d/%s", cfg.SSH, cfg.SSHPort, cfg.HerdrSession), true
}

type sendObserver struct{ c *core }

var _ sendwire.ClaudeObserver = sendObserver{}

func (o sendObserver) ClaudeWorkingReport(ctx context.Context, run db.Run) (observed.Report, error) {
	return o.c.lcObs.hooks.ClaudeWorkingReport(ctx, run)
}

func (o sendObserver) IdleReceiptState(ctx context.Context, q db.CoreConn, run db.Run) (observed.Report, error) {
	rt, err := o.c.lcObs.hooks.runtime()
	if err != nil {
		return observed.ReportUnknown, err
	}
	return rt.tracker.IdleReceiptState(ctx, q, run)
}

func (c *core) agyLastWrite(ctx context.Context, run db.Run, _ string) (int64, bool) {
	if run.NativeSessionID == nil || !transcript.AgyValidSessionID(*run.NativeSessionID) {
		return 0, false
	}
	rt, err := c.lcObs.hooks.runtime()
	if err != nil {
		return 0, false
	}
	bot := transcript.BotRow{ID: run.BotID, Kind: "agy"}
	row := transcript.RunRow{ID: run.ID, BotID: run.BotID, RuntimeIdentity: run.RuntimeIdentity}
	if run.RuntimeIdentity == nil {
		var full *db.Bot
		if err := c.store.Read(func(q db.CoreConn) (err error) {
			full, err = db.Fetch[db.Bot](ctx, q, run.BotID)
			return err
		}); err != nil {
			return 0, false
		}
		if full != nil {
			bot.Identity = full.Identity
		}
	}
	site, ok, err := rt.transcript.H.SiteFor(ctx, bot, row)
	if err != nil || !ok {
		return 0, false
	}
	home, ok, err := rt.transcript.H.AgyHome(ctx, bot, row)
	if err != nil || !ok {
		return 0, false
	}
	recorded := ""
	if run.TranscriptPath != nil {
		recorded = *run.TranscriptPath
	}
	at, ok := transcript.AgyMtimes(ctx, site, home, recorded, []string{*run.NativeSessionID})[*run.NativeSessionID]
	return at.UnixMilli(), ok
}

type sendModels struct{ c *core }

func (m sendModels) Get(key string) (map[string]any, bool) {
	if cache := m.c.run.modelsCache; cache != nil {
		return cache.Get(key)
	}
	return nil, false
}

func (m sendModels) ModelsList(ctx context.Context, host, kind string, identity *string, refresh bool) (map[string]any, error) {
	list, err := m.c.lcRun.launcher.Models(ctx, host, kind, identity, refresh)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return nil, err
	}
	out, _ := v.(map[string]any)
	return out, nil
}

type sendNative struct{ c *core }

func (n sendNative) promptTTL(ctx context.Context, bot ports.BotID, text, crid string, ttlSecs int64, attachments []string, replyJSON *string) (ports.PromptOut, error) {
	c := n.c
	p, err := apibotrt.NewPrompter(c.apibot.native, apibotrt.PromptDeps{
		Maintenance: c.rt.Maintenance, Attachments: nativeAttachments{runwire.StartingSends{Store: c.store}},
		Compose: c.lcSend.peers.ReplyCompose, Spawner: c.apibot.prod, Publish: c.lcSend.send.Prompts.PublishPromptMessage,
	})
	if err != nil {
		return ports.PromptOut{}, err
	}
	return nativeprompt.PromptAPI{Prompter: p}.APINativePromptTTL(ctx, bot, text, crid, ttlSecs, attachments, replyJSON)
}

func (n sendNative) prompt(ctx context.Context, bot ports.BotID, text, crid string) error {
	_, err := n.promptTTL(ctx, bot, text, crid, nativePromptTTLSecs, nil, nil)
	return err
}

type nativeAttachments struct{ s runwire.StartingSends }

var _ apibotrt.PromptAttachments = nativeAttachments{}

func (a nativeAttachments) Resolve(ctx context.Context, bot string, ids []string) ([]apibotrt.PromptAttachment, error) {
	files, err := a.s.ResolveAttachments(ctx, bot, ids)
	if err != nil {
		return nil, err
	}
	out := make([]apibotrt.PromptAttachment, len(files))
	for i, f := range files {
		out[i] = apibotrt.PromptAttachment{ID: f.ID, Name: f.Name, MIME: f.Mime, Size: f.Size, Path: f.Path}
	}
	return out, nil
}

func (a nativeAttachments) BindTx(ctx context.Context, q db.CoreConn, messageID string, items []apibotrt.PromptAttachment) error {
	files := make([]start.Attachment, len(items))
	for i, f := range items {
		files[i] = start.Attachment{ID: f.ID, Name: f.Name, Mime: f.MIME, Size: f.Size, Path: f.Path}
	}
	return a.s.BindAttachmentsTx(ctx, q, messageID, files)
}
