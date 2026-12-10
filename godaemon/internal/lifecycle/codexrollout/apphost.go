package codexrollout

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type AppHistoryHost struct {
	DB      *db.CoreStore
	Hook    *HistoryHook
	On      func(ctx context.Context) bool
	Home    func(ctx context.Context, bot db.Bot) (string, bool)
	Program func(ctx context.Context) (string, bool)
}

var _ CodexHistoryHost = AppHistoryHost{}

func (h AppHistoryHost) Enabled(ctx context.Context) bool { return h.On != nil && h.On(ctx) }

func (h AppHistoryHost) Source() HistorySource {
	if h.Hook == nil {
		return nil
	}
	return h.Hook.Get()
}

func (h AppHistoryHost) BotHost(ctx context.Context, botID string) (string, bool) {
	var host string
	err := h.DB.Read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	return host, err == nil
}

func (h AppHistoryHost) CodexHome(ctx context.Context, bot db.Bot) (string, bool) {
	if h.Home == nil {
		return "", false
	}
	return h.Home(ctx, bot)
}

func (h AppHistoryHost) CodexProgram(ctx context.Context) string {
	if h.Program != nil {
		if p, ok := h.Program(ctx); ok {
			return p
		}
	}
	return "codex"
}
