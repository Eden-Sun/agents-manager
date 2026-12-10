package codexrollout

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
)

type HistoryEnv interface {
	CodexHistoryEnabled(ctx context.Context) bool
	BotHost(ctx context.Context, botID string) (string, error)
	CodexHome(ctx context.Context, bot db.Bot) (string, bool)
	CachedToolPath(ctx context.Context, host, tool string) (string, bool)
}

type historyHost struct {
	env  HistoryEnv
	hook *HistoryHook
}

func NewHistoryHost(env HistoryEnv, hook *HistoryHook) CodexHistoryHost {
	return historyHost{env: env, hook: hook}
}

func (h historyHost) Enabled(ctx context.Context) bool { return h.env.CodexHistoryEnabled(ctx) }

func (h historyHost) Source() HistorySource {
	if h.hook == nil {
		return nil
	}
	return h.hook.Get()
}

func (h historyHost) BotHost(ctx context.Context, botID string) (string, bool) {
	host, err := h.env.BotHost(ctx, botID)
	return host, err == nil
}

func (h historyHost) CodexHome(ctx context.Context, bot db.Bot) (string, bool) {
	return h.env.CodexHome(ctx, bot)
}

func (h historyHost) CodexProgram(ctx context.Context) string {
	if p, ok := h.env.CachedToolPath(ctx, hostexec.LocalHost, "codex"); ok {
		return p
	}
	return "codex"
}
