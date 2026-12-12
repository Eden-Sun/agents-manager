package main

import (
	"context"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expectreq"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

func (c *core) apiBotPromptPorts() apicore.BotPromptPorts {
	return apicore.BotPromptPorts{
		Starter:   apiMemberStarter{c},
		Claims:    c.api.relay.cluster,
		Intercept: apiIntercept{c},
		Requests:  &expectreq.Store{DB: c.store, Locks: c.run.relayLocks},
		APICap:    c.apibot.apiCap,
		APIStart:  c.apibot.apiStart,
		APIPrompt: c.apibot.apiPrompt,
	}
}

type apiMemberStarter struct{ c *core }

var _ apicore.MemberStarter = apiMemberStarter{}

func (a apiMemberStarter) RouteGap(string) string {
	if err := a.c.apiBotStartGate(); err != nil {
		return err.Error()
	}
	return ""
}

func (a apiMemberStarter) StartBot(ctx context.Context, bot ports.BotID) (ports.RunID, error) {
	return a.c.lcRun.start.StartBot(ctx, bot)
}

type apiIntercept struct{ c *core }

var _ apicore.Interceptor = apiIntercept{}

func (a apiIntercept) Intercept(ctx context.Context, in responder.Incoming) (map[string]any, error) {
	return responder.Intercept(ctx, a.c.store, a.c.apiEmit, in)
}

var _ apicore.ClusterClaimer = (*apiRelayCluster)(nil)

func (a *apiRelayCluster) MemberIdle(ctx context.Context, botID string) bool {
	return a.ready() == nil && a.deps.MemberIdle(ctx, botID)
}
