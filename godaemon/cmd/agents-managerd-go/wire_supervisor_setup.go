package main

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/personadoc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/supwire"
)

type supervisorLifecycle struct{ c *core }

func supervisorSetup(c *core) supwire.SetupPorts {
	return supwire.SetupPorts{
		Config:       c.hosts.project,
		Read:         c.hosts.cfg.Get,
		Shell:        c.hosts.tools.ShellIdentities,
		Lifecycle:    func() supwire.BotLifecycle { return supervisorLifecycle{c} },
		ResponderDoc: personadoc.Responder(),
		Port:         int(c.opts.port),
	}
}

func supervisorUnwired(name string) error {
	return &ports.LcError{Kind: ports.LcUnavailable, Message: fmt.Sprintf("%v: %s", supwire.ErrUnwired, name), Body: map[string]any{
		"error": "unavailable", "reason": "not_wired", "what": name, "retryable": false,
	}}
}

func (l supervisorLifecycle) StartBot(ctx context.Context, botID string) error {
	s := l.c.lcRun.start
	if s == nil {
		return supervisorUnwired("start service")
	}
	_, err := s.StartBot(ctx, ports.BotID(botID))
	return err
}

func (l supervisorLifecycle) StopBot(ctx context.Context, botID string) error {
	s := l.c.lcRun.stop
	if s == nil {
		return supervisorUnwired("stop service")
	}
	_, err := s.StopBot(ctx, ports.BotID(botID))
	return err
}

func (l supervisorLifecycle) PromptControlPlane(ctx context.Context, botID, text, requestID, sender string) error {
	w := l.c.lcSend.send
	if w == nil || w.Orchestrator == nil {
		return supervisorUnwired("prompt orchestrator")
	}
	_, err := w.Orchestrator.PromptControlPlane(ctx, botID, text, requestID, &sender)
	return err
}
