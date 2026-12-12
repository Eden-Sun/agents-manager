package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

type ConfigForks struct {
	Config func() (config.Config, error)
}

var _ start.ForkSources = ConfigForks{}

func (f ConfigForks) ForkFrom(_ context.Context, bot ports.BotID) (*string, error) {
	cfg, err := f.Config()
	if err != nil {
		return nil, err
	}
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			if b.ID != nil && *b.ID == bot {
				return b.ForkFrom, nil
			}
		}
	}
	return nil, nil
}

type AgentNaming struct{}

var _ start.NamingPolicy = AgentNaming{}

func (AgentNaming) AgentName(projectLabel string, bot ports.BotID) string {
	return reconcile.AgentName(projectLabel, bot)
}

type ConfigFlags struct {
	Config func() (config.Config, error)
}

var _ start.Flags = ConfigFlags{}

func (f ConfigFlags) StartFlags(context.Context) (start.StartFlags, error) {
	cfg, err := f.Config()
	if err != nil {
		return start.StartFlags{}, err
	}
	return start.StartFlags{
		CodexInstantInterrupt: cfg.Codex.InstantInterrupt,
		AgySendNowSteer:       cfg.Agy.SendNowSteer,
		ClaudeExcludeDynamic:  cfg.Claude.ExcludeDynamicSystemPrompt,
	}, nil
}
