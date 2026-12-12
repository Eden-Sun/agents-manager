package main

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	stepRearmRelay = 120
	rearmRelayStep = "relay-watch rearm local host"
)

func wireLifecycleRelayWatch(c *core) error {
	watch := c.api.relay.watch
	if watch == nil {
		return errors.New("relay-watch：c.api.relay.watch 還沒建")
	}
	rearm := func(_ context.Context, host string) { watch.RearmHost(c.lifetime(), host) }
	c.hosts.conns.peers.RearmRelay = rearm
	c.recover = append(c.recover, step{order: stepRearmRelay, name: rearmRelayStep, run: func(ctx context.Context) error {
		rearm(ctx, hosts.LocalHost)
		return nil
	}})
	return nil
}
