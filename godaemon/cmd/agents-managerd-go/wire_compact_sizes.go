package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/compaction"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type compactSizes struct{ c *core }

func (s compactSizes) SettleAfter(ctx context.Context, bot string, after int64) error {
	return compaction.SettleAfter(ctx, s.c.store, s.c.lcPoll.messages.EmitMessageAdded, ports.BotID(bot), after,
		compaction.SinceWindow(s.c.rt.Clock, compaction.RolloutSizeWindow))
}
