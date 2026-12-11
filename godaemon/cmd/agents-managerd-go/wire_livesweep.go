package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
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
		AgyLive: &agylive.Live{Compactions: statusline.NewCompactions(), Banners: agylive.NewBanners()},
		Jobs: &bgjobsobs.Deps{
			Counts: c.bgCounts,
			Services: func(ctx context.Context, run db.Run, pane string) uint32 {
				return lcaux.Services(ctx, lcaux.ServicesDeps{Store: c.store, Herdr: c.rt.HerdrPort, HostRun: c.rt.HostRuntime, HostExec: c.rt.HostExec}, run, pane)
			},
			Reconcile:     func(_ string, screen uint32) uint32 { return screen },
			EmitBotStatus: io.emitStatus,
		},
	}
	return nil
}
