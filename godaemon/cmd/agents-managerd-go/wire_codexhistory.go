package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
)

const codexHistoryClientVersion = "0.3.3"

func wireCodexHistory(c *core) error {
	if c.lcRun.peers == nil || c.lcObs.roots == nil {
		return errors.New("lifecycle_codexhistory 要排在 lifecycle_run、lifecycle_observe 之後")
	}
	hook := codexrollout.NewHistoryHook(&codexrollout.AppServerSource{Spawner: c.outbound.stdio, ClientVersion: codexHistoryClientVersion})
	host := codexrollout.NewHistoryHost(codexHistoryEnv{c}, hook)
	c.lcRun.peers.CodexHistory = func() codexrollout.CodexHistoryHost { return host }
	c.lcSend.peers.CodexHistory = codexDeliveryHistory{host}
	return nil
}

type codexHistoryEnv struct{ c *core }

var _ codexrollout.HistoryEnv = codexHistoryEnv{}

func (e codexHistoryEnv) CodexHistoryEnabled(context.Context) bool {
	cfg, err := e.c.hosts.cfg.Get()
	if err != nil {
		slog.Warn("settings unreadable; codex structured history stays off", "error", err)
		return false
	}
	return cfg.CodexHistory.Enabled
}

func (e codexHistoryEnv) BotHost(ctx context.Context, botID string) (host string, err error) {
	err = e.c.store.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	return host, err
}

func (e codexHistoryEnv) CodexHome(ctx context.Context, bot db.Bot) (string, bool) {
	return e.c.lcObs.roots.CodexHome(ctx, bot)
}

func (e codexHistoryEnv) CachedToolPath(ctx context.Context, host, tool string) (string, bool) {
	return e.c.runnerTools().CachedPath(ctx, host, tool)
}

type codexDeliveryHistory struct {
	host codexrollout.CodexHistoryHost
}

var _ delivery.CodexHistory = codexDeliveryHistory{}

type codexDeliveryMark struct {
	mark codexrollout.Mark
	conn codexrollout.HistoryConn
}

func (m *codexDeliveryMark) Close() error {
	if m.conn == nil {
		return nil
	}
	conn := m.conn
	m.conn = nil
	return conn.Close()
}

func (h codexDeliveryHistory) Mark(ctx context.Context, bot db.Bot, run db.Run) (any, bool) {
	mark, ok := codexrollout.MarkBaseline(ctx, h.host, bot, run)
	if !ok {
		return nil, false
	}
	return &codexDeliveryMark{mark: *mark}, true
}

func (h codexDeliveryHistory) Landed(ctx context.Context, mark any, text string) bool {
	m, ok := mark.(*codexDeliveryMark)
	return ok && codexrollout.PromptLanded(ctx, h.host, m.mark, &m.conn, text)
}
