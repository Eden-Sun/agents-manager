package main

import "context"

const (
	stepLocalSpoolReplay = 187
	localSpoolReplayStep = "hook spool replay local host"
)

func (c *core) addLocalSpoolReplay() {
	c.recover = append(c.recover, step{order: stepLocalSpoolReplay, name: localSpoolReplayStep, run: func(ctx context.Context) error {
		c.lcPoll.spool.ReplayHost(ctx, "local")
		return ctx.Err()
	}})
}
