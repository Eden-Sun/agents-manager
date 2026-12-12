package main

import "github.com/Eden-Sun/agents-manager/godaemon/internal/api/c4"

func wireBotMessages(c *core) {
	c4.ConfigureMessagesStore(c.store)
	c.onShutdown = append(c.onShutdown, c4.ResetMessagesStore)
}
