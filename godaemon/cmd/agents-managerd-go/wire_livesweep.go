package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agylive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/bgjobsobs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/groklive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/livesweep"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type livesweepWiring struct {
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

var sweepGaps = map[string]string{
	"prompt_suggestion::retain_runs":           "promptsuggestion.Store 還沒有 core 實例（#2519），沒有帳可清",
	"codex_model_migration::retain_runs":       "codexmigration.Tracker 還沒有 core 實例（#2529）",
	"blocked_reason::retain_runs":              "blocked_reason 尚無 Go 實作（#2529）",
	"tui_prompts::retain_survey_runs":          "surveydismiss.Dismisser 還沒有 core 實例（#2518）",
	"recheck_status::retain_composer_warnings": "recheck.ComposerWarnings 還沒有 core 實例（#2529）",
	"prompt_suggestion::observe_sweep":         "要 StyledPaneReader（#2525）與 promptsuggestion.Observer（#2519）",
	"codex_live::sync_runtime":                 "codex_live 尚無 Go 實作（#2519）",
	"prompt_cache::refresh_codex":              "promptcache.Refresher 還沒接 lineage 與 bot 主機來源，缺 native_session_id 時的 agent_get 補值也要一起（#2519）",
}

func (c *core) bindLivesweep() {
	in := &c.events.in
	if in.ObserveRunScreen == nil {
		in.ObserveRunScreen = func(ctx context.Context, run db.Run, kind, screen string) {
			c.livesweep.observer.Observe(ctx, run, kind, screen)
		}
	}
	if in.RetainRunState == nil {
		in.RetainRunState = c.retainRunState
	}
}

func (c *core) retainRunState(ctx context.Context, active []string) {
	c.livesweep.observer.Retain(ctx, active)
	c.lcObs.compacting.RetainRuns(active)
	c.lcTurn.ledger.RetainRuns(active)
	c.run.promptCache.RetainRuns(active)
	c.lcSend.send.RetainRuns(active)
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
		Jobs: &bgjobsobs.Deps{
			Counts:        c.bgCounts,
			Services:      c.residentServices,
			Reconcile:     c.lcObs.hookJobs.Reconcile,
			RetainHooks:   c.lcObs.hookJobs.RetainRuns,
			EmitBotStatus: io.emitStatus,
		},
	}
	return nil
}
