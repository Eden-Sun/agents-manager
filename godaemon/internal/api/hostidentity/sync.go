package hostidentity

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

type syncBody struct {
	Names  []string `json:"names"`
	DryRun bool     `json:"dry_run,default"`
}

func (rt *Runtime) syncPlan(ctx context.Context, r *http.Request, p auth.Principal) (map[string]any, error) {
	if p.Kind != auth.User {
		return nil, forbidden("user_only")
	}
	return rt.Sync.Plan(ctx, r.PathValue("name"))
}

func (rt *Runtime) applySync(ctx context.Context, r *http.Request, p auth.Principal) (map[string]any, error) {
	if p.Kind != auth.User {
		return nil, forbidden("user_only")
	}
	var b syncBody
	if err := decodeBody(r, &b); err != nil {
		return nil, err
	}
	return rt.Sync.Apply(ctx, r.PathValue("name"), b.Names, b.DryRun)
}
