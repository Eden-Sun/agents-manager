package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	cliUpdateRecoveryStep   = "cli-update recover"
	updateChainRecoveryStep = "update-chain recover"
)

func wireHostUpdateRecovery(c *core) {
	if c.rt.Mode != ports.ModeLive {
		return
	}
	w := &c.hostUp
	c.recover = append(c.recover,
		step{order: 130, name: cliUpdateRecoveryStep, run: func(context.Context) error {
			w.updates.RecoverAtStartup(w.runner)
			return nil
		}},
		step{order: 140, name: updateChainRecoveryStep, run: func(context.Context) error {
			w.chain.RecoverAtStartup()
			return nil
		}},
	)
}
