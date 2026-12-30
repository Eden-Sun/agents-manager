package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agylive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/lineage"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/bgjobsobs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/groklive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/livesweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/promptcache"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type livesweepWiring struct {
	jobs     *bgjobsobs.Deps
	observer *livesweep.Observer
}

type liveIO struct{ c *core }

func (l liveIO) read(ctx context.Context, botID string, session *string, paneID string, source ports.PaneReadSource, lines uint32) (string, bool) {
	r := l.c.rt.RunPaneReader
	if r == nil {
		return "", false
	}
	var sess *ports.SessionID
	if session != nil {
		v := ports.SessionID(*session)
		sess = &v
	}
	text, err := r.ReadRunPane(ctx, ports.BotID(botID), sess, paneID, source, lines)
	if err != nil || text == nil {
		return "", false
	}
	return *text, true
}

func (l liveIO) readForRun(ctx context.Context, runID, paneID string, source ports.PaneReadSource, lines uint32) (string, bool) {
	var run *db.Run
	if err := l.c.store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	}); err != nil || run == nil || run.PaneID == nil || *run.PaneID != paneID {
		return "", false
	}
	return l.read(ctx, run.BotID, run.HerdrSession, paneID, source, lines)
}

func (l liveIO) ReadVisible(ctx context.Context, run db.Run, lines uint32) (string, bool) {
	return l.read(ctx, run.BotID, run.HerdrSession, *run.PaneID, ports.PaneReadVisible, lines)
}

func (l liveIO) LockBot(ctx context.Context, botID string) (func(), error) {
	if l.c.rt.BotLock == nil {
		return nil, ports.NewPortError(ports.PortUnavailable, "bot lock is not wired")
	}
	g, err := l.c.rt.BotLock.LockBot(ctx, ports.BotID(botID))
	if err != nil {
		return nil, err
	}
	return g.Unlock, nil
}

func (l liveIO) emit(ctx context.Context, kind string, payload map[string]any) {
	if l.c.rt.EventSink == nil {
		return
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	var bot *ports.BotID
	if id, ok := payload["bot_id"].(string); ok {
		b := ports.BotID(id)
		bot = &b
	}
	_, _ = l.c.rt.EventSink.Emit(ctx, ports.EventEnvelope{Kind: kind, BotID: bot, PayloadJSON: string(body)})
}

func (l liveIO) emitStatus(ctx context.Context, botID string) {
	if l.c.rt.EventSink != nil {
		_ = l.c.rt.EventSink.BotStatusChanged(ctx, ports.BotID(botID))
	}
}

type liveClaude struct {
	claudelive.Store
	io liveIO
}

func (d liveClaude) LockBot(ctx context.Context, botID string) (func(), error) {
	return d.io.LockBot(ctx, botID)
}

func (d liveClaude) FreshVisible(ctx context.Context, run db.Run) (string, bool) {
	if run.PaneID == nil {
		return "", false
	}
	return d.io.ReadVisible(ctx, run, 80)
}

type liveGrok struct {
	groklive.Store
	io liveIO
}

func (d liveGrok) LockBot(ctx context.Context, botID string) (func(), error) {
	return d.io.LockBot(ctx, botID)
}

func (d liveGrok) ReadVisible(ctx context.Context, runID, paneID string, lines uint32) (string, bool) {
	return d.io.readForRun(ctx, runID, paneID, ports.PaneReadVisible, lines)
}

type liveAgy struct {
	agylive.Store
	io liveIO
}

func (d liveAgy) LockBot(ctx context.Context, botID string) (func(), error) {
	return d.io.LockBot(ctx, botID)
}

func (d liveAgy) Read(ctx context.Context, runID, paneID, source string, lines uint32) (string, bool) {
	return d.io.readForRun(ctx, runID, paneID, ports.PaneReadSource(source), lines)
}

func (c *core) residentServices(ctx context.Context, run db.Run, pane string) uint32 {
	return lcaux.Services(ctx, lcaux.ServicesDeps{Store: c.store, Herdr: c.rt.HerdrPort, HostRun: c.rt.HostRuntime, HostExec: c.rt.HostExec}, run, pane)
}

func (c *core) bindLivesweep() {
	in := &c.events.in
	if in.ObserveRunScreen == nil {
		in.ObserveRunScreen = c.observeRunScreen
	}
	if in.RetainRunState == nil {
		in.RetainRunState = c.retainRunState
	}
}

func (c *core) observeRunScreen(ctx context.Context, run db.Run, kind, screen string) {
	c.livesweep.observer.Observe(ctx, run, kind, screen)
	if run.PaneID == nil {
		return
	}
	switch kinds.Harness(kind) {
	case "claude":
		c.api.suggest.observer.ObserveSweep(ctx, run, screen, sweepStyled{c, run}, *run.PaneID)
		if kind == "claude" {
			c.refreshClaudeColdCost(ctx, run)
		}
	case "codex":
		c.syncCodexRuntime(ctx, run, *run.PaneID, screen)
		c.refreshCodexCache(ctx, run, *run.PaneID)
	}
}

type sweepStyled struct {
	c   *core
	run db.Run
}

func (s sweepStyled) ReadStyled(ctx context.Context, pane, source string, lines uint32) (string, error) {
	text, err := rtSlots{s.c}.ReadStyledRunPane(ctx, s.run.BotID, s.run.HerdrSession, pane, ports.PaneReadSource(source), lines)
	if err != nil {
		return "", err
	}
	if text == nil {
		return "", errors.New("run 的 pane 讀不到畫面")
	}
	return *text, nil
}

func (c *core) syncCodexRuntime(ctx context.Context, run db.Run, pane, screen string) {
	rt, io := c.run.probes.live, liveIO{c}
	if !rt.HintMovesRuntime(ctx, run.ID, screen) {
		return
	}
	unlock, err := io.LockBot(ctx, run.BotID)
	if err != nil {
		return
	}
	defer unlock()
	if id, ok := (groklive.Store{DB: c.store}).ActiveRunID(ctx, run.BotID); !ok || id != run.ID {
		return
	}
	if text, ok := io.readForRun(ctx, run.ID, pane, ports.PaneReadVisible, 60); ok {
		rt.CorrectRuntimeFromScreen(ctx, run.ID, text)
	}
}

func (c *core) refreshCodexCache(ctx context.Context, run db.Run, pane string) {
	host, err := c.botHost(ctx, run.BotID)
	if err != nil {
		return
	}
	if host != "local" {
		if c.rt.Mode != ports.ModeLive {
			return
		}
		c.lcTurn.ledger.PromptCache().SpawnRemoteOnce(ctx, c.rt.BgTasks, run.ID, func(ctx context.Context) { c.refreshCodexCacheNow(ctx, run, pane) })
		return
	}
	c.refreshCodexCacheNow(ctx, run, pane)
}

func (c *core) refreshCodexCacheNow(ctx context.Context, run db.Run, pane string) {
	if bound, ok := (pollFallback{c}).BindIdleCodexSession(ctx, run); ok {
		run = bound
	}
	session, resumed := run.NativeSessionID, false
	if session == nil || strings.TrimSpace(*session) == "" {
		got, bound, reachable := codexLive{c}.session(ctx, run, pane)
		if !bound && reachable {
			got, resumed = run.UnconfirmedResume()
			bound = resumed
		}
		if !bound {
			return
		}
		session = &got
	}
	codex := c.run.pollers.codex
	var fence *ports.HostFence
	if codex != nil {
		if host, err := c.botHost(ctx, run.BotID); err == nil {
			fence, _ = codex.Fence(ctx, host)
		}
	}
	promptcache.Refresher{
		Store: c.lcTurn.ledger.PromptCache(), BotHost: c.botHost, Rollouts: c.rt.Transcripts, Files: c.rt.LocalFS,
		Lineage: lineage.TokenWriter{RW: c.conn}, Sizes: compactSizes{c: c}, Events: c.rt.EventSink, Resumed: resumed,
	}.RefreshCodex(ctx, run.ID, run.BotID, session)
	if fence == nil {
		return
	}
	if reading, ok := c.lcTurn.ledger.PromptCache().TakeRateLimits(run.ID); ok {
		codex.StoreRollout(ctx, *fence, run.ID, reading)
	}
	c.refreshColdCost(ctx, codex, *fence, run)
}

func (c *core) refreshColdCost(ctx context.Context, codex *rq.CodexDeps, fence ports.HostFence, run db.Run) {
	cache := c.lcTurn.ledger.PromptCache()
	model := cache.CodexModel(run.ID)
	if run.RuntimeModel != nil && strings.TrimSpace(*run.RuntimeModel) != "" {
		model = strings.TrimSpace(*run.RuntimeModel)
	}
	rate, ok := codex.LearnCold(ctx, fence, run.ID, model, cache.TakeColdCalls(run.ID))
	if !ok || !cache.SetColdRate(run.ID, rate) {
		return
	}
	if err := c.rt.EventSink.BotStatusChanged(ctx, ports.BotID(run.BotID)); err != nil {
		slog.Warn("codex cold cache cost: could not send bot_status", "bot", run.BotID, "error", err)
	}
}

func (c *core) refreshClaudeColdCost(ctx context.Context, run db.Run) {
	store, ids := c.run.quotaStore, c.run.peers.quotaIDs
	if store == nil || ids == nil || run.StatusJSON == nil {
		return
	}
	var bot *db.Bot
	err := c.store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
		return err
	})
	if err != nil || bot == nil || bot.Model != nil && muse.IsMetaClaudeBot(bot.Kind, *bot.Model) {
		return
	}
	host, err := c.botHost(ctx, run.BotID)
	if err != nil {
		return
	}
	key := qm.QuotaKey(host, qm.QuotaBaseForHost(ids, host, "claude", rq.IdentityForRun(*bot, &run)))
	cache := c.lcTurn.ledger.PromptCache()
	for _, call := range cache.TakeColdCalls(run.ID) {
		store.AddColdSample(key, qm.ColdSample(call))
	}
	model, recache := promptcache.ColdSubject(*run.StatusJSON)
	var rate *promptcache.ColdRate
	if learned, ok := store.ColdRate(key, model); ok {
		converted := promptcache.ColdRate(learned)
		rate = &converted
	}
	if !cache.SetStatuslineColdRate(run.ID, rate, recache) {
		return
	}
	if err := c.rt.EventSink.BotStatusChanged(ctx, ports.BotID(run.BotID)); err != nil {
		slog.Warn("claude cold cache cost: could not send bot_status", "bot", run.BotID, "error", err)
	}
}

func (c *core) codexRunUp(next func(string, string)) func(string, string) {
	if next == nil {
		return nil
	}
	return func(botID, runID string) {
		c.rt.BgTasks.Go(c.lifetime(), "codex rollout at run start", func(context.Context) { c.readCodexRollout(c.lifetime(), runID) })
		next(botID, runID)
	}
}

func (c *core) readCodexRollout(ctx context.Context, runID string) {
	var run *db.Run
	err := c.store.Read(func(q db.CoreConn) (err error) {
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	})
	if err != nil || run == nil || run.PaneID == nil {
		return
	}
	if _, resuming := run.UnconfirmedResume(); run.NativeSessionID == nil && !resuming {
		return
	}
	c.refreshCodexCache(ctx, *run, *run.PaneID)
}

func (c *core) retainRunState(ctx context.Context, active []string) {
	c.livesweep.observer.Retain(ctx, active)
	c.api.suggest.store.RetainRuns(active)
	c.lcObs.compacting.RetainRuns(active)
	c.lcObs.agyCompactions.RetainRuns(active)
	c.lcTurn.ledger.RetainRuns(active)
	c.lcSend.send.RetainRuns(active)
	c.lcPoll.agyBusy.RetainRuns(active)
	c.prompts.retainRuns(active)
	c.api.recheck.warnings.Retain(active)
}

func wireLivesweep(c *core) error {
	if c.store == nil {
		return errors.New("livesweep needs the core store")
	}
	io := liveIO{c: c}
	c.livesweep.observer = &livesweep.Observer{
		Claude:  liveClaude{claudelive.Store{DB: c.store, Emit: io.emit, EmitStat: io.emitStatus}, io},
		Grok:    liveGrok{groklive.Store{DB: c.store, Emit: io.emit, EmitStat: io.emitStatus}, io},
		Agy:     liveAgy{agylive.Store{DB: c.store, Emit: io.emit, EmitStat: io.emitStatus}, io},
		Bases:   c.claudeLive,
		AgyLive: &agylive.Live{Compactions: c.lcObs.agyCompactions, Banners: agylive.NewBanners()},
		Jobs:    c.livesweep.jobs,
	}
	c.livesweep.observer.Jobs.MuseShells = c.museShells
	return nil
}
