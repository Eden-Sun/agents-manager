package main

import (
	"context"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
)

type apiSessions struct{ c *core }

var _ apicore.APISessions = apiSessions{}

func (a apiSessions) FreshTarget(ctx context.Context, bot string) (apibotrt.FreshAvailability, apibotrt.FreshTarget, error) {
	if a.c.apibot.native == nil {
		return apibotrt.FreshUnavailable, apibotrt.FreshTarget{}, apiPortMissing("apibot.native")
	}
	availability, target := a.c.apibot.native.FreshTarget(ctx, bot)
	return availability, target, nil
}

func (a apiSessions) ExplicitRetire(ctx context.Context, bot string, target apibotrt.FreshTarget) error {
	if a.c.apibot.native == nil {
		return apiPortMissing("apibot.native")
	}
	if err := (apiStops{a.c}).gate(ctx, bot); err != nil {
		return err
	}
	return a.c.apibot.native.ExplicitRetire(ctx, bot, target)
}
