package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/bgstuck"
)

type bgStuckPrompt struct{ c *core }

func (p bgStuckPrompt) PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, relay prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	w := p.c.lcSend.send
	if w == nil || w.Orchestrator == nil {
		return ports.PromptOut{}, ports.NewPortError(ports.PortUnavailable, "background stuck notice: prompt.Orchestrator is not wired")
	}
	return w.Orchestrator.PromptFromAPIQueueIfBusy(ctx, bot, text, crid, attachments, relay, sendNow, clearDraft)
}

type bgStuckStatus struct{ io liveIO }

func (s bgStuckStatus) EmitBotStatus(ctx context.Context, bot ports.BotID) {
	s.io.emitStatus(ctx, string(bot))
}

func bgStuckDeps(c *core) bgstuck.Deps {
	return bgstuck.Deps{Store: c.store, Jobs: c.bgCounts, Status: bgStuckStatus{liveIO{c}}, Prompt: bgStuckPrompt{c}, Clock: c.rt.Clock}
}

func wireBackgroundStuck(c *core) {
	c.loops = append(c.loops, loop{name: bgstuck.LoopName, restartable: true, run: func(ctx context.Context) {
		bgstuck.Run(ctx, bgStuckDeps(c))
	}})
}
