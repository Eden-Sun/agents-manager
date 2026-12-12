package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexreset"
)

func wireCodexReset(c *core) error {
	service, err := codexreset.New(c.lifetime(), codexreset.Deps{
		HTTP: c.outbound.http, FS: c.rt.LocalFS, Clock: c.rt.Clock, Emit: c.apiEmit, DataDir: c.rt.RuntimeMeta.DataDir(),
	})
	if err != nil {
		return err
	}
	c.api.state.CodexReset = func(context.Context) any { return service.View() }
	c.loops = append(c.loops, loop{name: codexreset.LoopName, restartable: true, run: service.Run})
	return nil
}
