package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

func init() {
	read("/api/state", getState)
}

func getState(ctx context.Context, rt *Runtime, _ *http.Request) (map[string]any, error) {
	if rt.Views == nil {
		return nil, notWired("state")
	}
	p := principalOf(ctx)
	switch p.Kind {
	case auth.User:
		state, err := rt.Views.StateJSON(ctx)
		if err != nil {
			return nil, err
		}
		hb, err := rt.Views.HostBaseline(ctx)
		if err != nil {
			return nil, err
		}
		state["host_baseline_orphan_sync_keys"] = nonNilStrings(hb.OrphanSyncKeys)
		sync := map[string]any{}
		for k, v := range hb.Sync {
			sync[k] = v
		}
		state["host_baseline_sync"] = sync
		return state, nil
	case auth.Bot, auth.Child:
		if id, ok := p.CallerBot(); ok {
			return rt.Views.ViewForBot(ctx, id)
		}
	case auth.Service, auth.Unauthenticated:
	}
	return nil, forbidden("user_only")
}
