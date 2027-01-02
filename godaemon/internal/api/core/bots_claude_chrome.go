package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

const (
	chromeUserOnly = "claude_chrome_user_only"
	sharedBotSQL   = "SELECT CAST(EXISTS(SELECT 1 FROM shared_bots WHERE bot_id=?) AS TEXT)"
)

func init() {
	deps.RouteWrite(http.MethodPut, "/api/bots/{id}/claude-in-chrome", group, deps.UserOnly, serve(claudeChromeRoute))
}

type claudeChromeIn struct {
	_       struct{} `serde:"ClaudeChrome"`
	Enabled bool     `json:"enabled"`
}

func claudeChromeRoute(ctx context.Context, rt *Runtime, r *http.Request) (map[string]any, error) {
	if !patchWired(rt) {
		return nil, notWired("bots")
	}
	p := principalOf(ctx)
	if p.Kind != auth.User {
		return nil, forbidden("user_only")
	}
	var in claudeChromeIn
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	bot, err := mustBot(ctx, rt.Store, id)
	if err != nil {
		return nil, err
	}
	if bot.Kind != "claude" {
		return nil, conflict("unsupported_kind", map[string]any{"kind": bot.Kind, "message": "Claude in Chrome 只支援 claude bot"})
	}
	if bot.ManagedBy != "user" {
		return nil, conflict("child_bot", map[string]any{"bot_id": id, "message": "子 agent 不能單獨開啟 Claude in Chrome"})
	}
	if in.Enabled {
		if err := refuseSharedChrome(ctx, rt, id); err != nil {
			return nil, err
		}
	}
	return patchBot(ctx, rt, id, p, &botPatch{chrome: &in.Enabled})
}

func sharedChromeRefusal(extra map[string]any) error {
	extra["message"] = "分享給外部的 bot 不能使用你登入的 Chrome"
	return conflict("shared_bot", extra)
}

func refuseSharedChrome(ctx context.Context, rt *Runtime, id string) error {
	shared, found, err := queryOne(ctx, rt.Store, sharedBotSQL, id)
	if err != nil {
		return up(err)
	}
	if !found || shared.String != "0" {
		return sharedChromeRefusal(map[string]any{"bot_id": id})
	}
	return nil
}
