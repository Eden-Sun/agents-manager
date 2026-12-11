package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hookinbox"
)

type apiWiring struct {
	hookInbox hookinbox.Inbox
}

func wireAPI(c *core) error {
	c.api = apiWiring{hookInbox: hookinbox.Inbox{DB: c.store, Clock: c.rt.Clock}}
	return nil
}
