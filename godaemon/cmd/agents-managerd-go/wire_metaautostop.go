package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/metaautostop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func wireMetaAutostop(c *core) error {
	service, err := metaautostop.New(metaautostop.Deps{
		Store:  c.store,
		Config: c.rt.ConfigReader,
		Clock:  c.rt.Clock,
		Stop: func(ctx context.Context, botID ports.BotID) error {
			_, err := c.lcRun.stop.StopBot(ctx, botID)
			return err
		},
	})
	if err != nil {
		return err
	}
	c.loops = append(c.loops, loop{name: metaautostop.LoopName, restartable: true, run: service.Run})
	return nil
}
