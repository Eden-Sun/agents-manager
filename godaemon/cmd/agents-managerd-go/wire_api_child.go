package main

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type apiChildAuth struct{ relay *relay.Deps }

var _ auth.ChildAuthenticator = apiChildAuth{}

func (a apiChildAuth) ChildAuthWired() bool {
	return a.relay != nil && a.relay.Herdr != nil && a.relay.ChildAuthProblem() == ""
}

func (a apiChildAuth) AuthenticateChild(ctx context.Context, spawnID, token string) (string, string, int) {
	p, status := a.relay.AuthenticateChild(ctx, spawnID, token)
	if p == nil {
		if status == 0 {
			status = http.StatusServiceUnavailable
		}
		return "", "", status
	}
	return p.ChildID, p.ParentID, 0
}
