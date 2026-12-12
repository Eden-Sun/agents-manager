package supapi

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type CLI interface {
	Status(ctx context.Context) map[string]any
	Refresh(ctx context.Context) []map[string]any
}

func init() {
	deps.RouteGroup("/api/supervisor/cli", group, deps.UserAndBot, serve(getCLI))
	deps.RouteWrite(http.MethodPost, "/api/supervisor/cli", group, deps.UserAndBot, serve(postCLIRefresh))
}

func getCLI(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.CLI == nil {
		return nil, notWired("cli")
	}
	return rt.CLI.Status(ctx), nil
}

func postCLIRefresh(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.CLI == nil {
		return nil, notWired("cli")
	}
	refresh := rt.CLI.Refresh(ctx)
	out := rt.CLI.Status(ctx)
	out["refresh"] = refresh
	return out, nil
}
