package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/spoolreplay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *core) wireSpoolFoldStuck(r *spoolreplay.Replayer) {
	r.OnFoldStuck(func(key string, v *ports.SpoolFoldStuck) {
		c.sup.w.Incidents.SetSpoolFoldStuck(key, v)
	})
}
