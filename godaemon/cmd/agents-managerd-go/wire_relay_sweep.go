package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type relaySweepInputs struct {
	RefreshBackground func(ctx context.Context, run db.Run, kind string) bool
	APIBots           relay.APIBots
}

var pendingRelaySweepInputs = map[string]string{
	"RefreshBackground": "life：background_jobs::refresh 的 Go 實作指派 c.lcRun.peers.RefreshBackgroundJobs；未接前 child_done 那一段不跑",
	"APIBots":           "cut：relay.APIBots 的總額上限、native start、native prompt 換掉 wire_api_relay.go 的 apiRelayAPIBots；未接前送給 API bot 的請求維持 pending",
}

func (c *core) relaySweepInputs() relaySweepInputs {
	in := relaySweepInputs{RefreshBackground: c.lcRun.peers.RefreshBackgroundJobs}
	if bots := c.api.relay.deps.APIBots; bots != nil {
		if _, placeholder := bots.(apiRelayAPIBots); !placeholder {
			in.APIBots = bots
		}
	}
	return in
}

func wireRelaySweep(c *core) error {
	d := c.api.relay.deps
	if d == nil || c.lcRun.peers == nil {
		return fmt.Errorf("%w: relay.Deps or lcRun.peers", relay.ErrNotWired)
	}
	if problems := pendingProblems(c.relaySweepInputs(), "relaySweep.in", "pendingRelaySweepInputs", pendingRelaySweepInputs); len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n  "))
	}
	d.Prompter = relaySweepPrompter{c: c, next: d.Prompter}
	d.Turns = relaySweepTurns{c: c, next: d.Turns}
	c.lcRun.peers.SweepChildDone = c.sweepChildDone
	return nil
}

func (c *core) sweepChildDone(ctx context.Context) {
	d := c.api.relay.deps
	if c.lcRun.peers.RefreshBackgroundJobs == nil {
		slog.Warn("child done sweep skipped", "error", fmt.Errorf("%w: background jobs refresh", relay.ErrNotWired))
	} else {
		d.ChildDoneSweep(ctx)
	}
	d.Sweep(ctx)
	d.DeputySweep(ctx)
	c.projects.sweepReminders(ctx)
}

func (c *core) relaySendGate(ctx context.Context, bot string, attachments bool) error {
	err := apiPrompts{c}.gate(ctx, bot, promptShape{attachments: attachments, queueIfBusy: true})
	var lc *ports.LcError
	if errors.As(err, &lc) && lc.Kind == ports.LcUnavailable && lc.Body["reason"] == "not_wired" {
		return fmt.Errorf("%w: %v", relay.ErrNotWired, lc.Body["what"])
	}
	return err
}

type relaySweepPrompter struct {
	c    *core
	next relay.Prompter
}

var _ relay.Prompter = relaySweepPrompter{}

func (p relaySweepPrompter) PromptQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, src relay.RelaySrc) (ports.PromptOut, error) {
	if err := p.c.relaySendGate(ctx, bot, len(attachments) > 0); err != nil {
		return ports.PromptOut{}, err
	}
	return p.next.PromptQueueIfBusy(ctx, bot, text, crid, attachments, src)
}

type relaySweepTurns struct {
	c    *core
	next relay.Queueable
}

var _ relay.Queueable = relaySweepTurns{}

func (t relaySweepTurns) PromptRelayedQueueable(ctx context.Context, bot ports.BotID, text, crid string, from *string, class ports.QueueClass) (ports.PromptOut, error) {
	if err := t.c.relaySendGate(ctx, string(bot), false); err != nil {
		return ports.PromptOut{}, err
	}
	return t.next.PromptRelayedQueueable(ctx, bot, text, crid, from, class)
}
