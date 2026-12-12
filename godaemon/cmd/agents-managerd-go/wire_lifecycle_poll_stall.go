package main

import (
	"context"
	"errors"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lateproof"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func init() {
	delete(pendingTurnInputs, "Watchdogs")
	delete(pendingSendPeers, "ArmStall")
}

func (c *core) wirePollStall(state poller.StoreState) {
	w := &c.lcPoll
	w.stall = poller.NewStallWatch(poller.StallDeps{
		DB: c.store, Clock: c.rt.Clock, Locks: c.rt.BotLock, Tasks: c.rt.BgTasks, Gens: c.state.StallTimers,
		State: state, Parser: c.rt.CaptureParser, Fallback: w.fallback, Host: pollStallHost{c},
	})
	c.lcSend.peers.ArmStall = w.stall.ArmStall
	c.lcTurn.in.Watchdogs = pollWatchdogs{StallWatch: w.stall, progress: w.progress}
	c.events.in.Stall = w.stall
}

type pollWatchdogs struct {
	*poller.StallWatch
	progress *poller.Service
}

var _ lateproof.Watchdogs = pollWatchdogs{}

func (w pollWatchdogs) ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	w.progress.ArmProgress(ctx, run, bot, turn)
}

type pollStallHost struct{ c *core }

var _ poller.StallHost = pollStallHost{}

type pollStallPane interface {
	delivery.Typist
	PaneRead(ctx context.Context, pane, source string, lines uint32) (prompt.PaneRead, error)
}

var errPollStallClient = errors.New("the delivery client cannot re-deliver a lost prompt")

func (h pollStallHost) StallClient(ctx context.Context, run db.Run) (poller.StallClient, error) {
	services := h.c.lcSend.send.Delivery
	pane, err := services.Host.PaneFor(ctx, run)
	if err != nil {
		return nil, err
	}
	typist, ok := pane.(pollStallPane)
	if !ok {
		return nil, errPollStallClient
	}
	return pollStallClient{pollStallPane: typist, h: h}, nil
}

func (h pollStallHost) MayType(what string) error {
	if h.c.rt.Mode == ports.ModeLive {
		return nil
	}
	return h.c.deny.refuse(what)
}

func (h pollStallHost) HasHookActivity(ctx context.Context, bot ports.BotID, since string, turn ports.TurnID) bool {
	return lateproof.HasHookActivity(ctx, h.c.store, bot, since, turn)
}

func (h pollStallHost) ArmLateProof(run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	h.c.lcTurn.lateProof.Arm(run, bot, turn)
}

func (h pollStallHost) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	h.c.lcPoll.messages.EmitMessageAdded(ctx, bot, m)
}

func (h pollStallHost) EmitTurn(ctx context.Context, turn ports.TurnID) {
	h.c.lcPoll.messages.EmitTurn(ctx, turn)
}

type pollStallClient struct {
	pollStallPane
	h pollStallHost
}

func (p pollStallClient) Read(ctx context.Context, pane, source string, lines uint32) (string, error) {
	r, err := p.PaneRead(ctx, pane, source, lines)
	return r.Text, err
}

func (p pollStallClient) DismissCodexCompletion(ctx context.Context, pane, kind, screen, text string) (bool, error) {
	return p.h.c.lcSend.send.Delivery.DismissCodexCompletion(ctx, p.pollStallPane, pane, kind, screen, text)
}

func (p pollStallClient) Redeliver(ctx context.Context, run db.Run, bot db.Bot, text string) (poller.Redelivered, error) {
	if err := p.h.MayType("stall resend"); err != nil {
		return poller.Redelivered{Kind: poller.RedeliveredNotAttempted, Reason: "typing_not_allowed"}, nil
	}
	d, err := p.h.c.lcSend.send.Delivery.DeliverPrompt(ctx, p.pollStallPane, run, bot, text, true, true)
	if err != nil {
		return poller.Redelivered{}, err
	}
	out := poller.Redelivered{Reason: d.Reason, Retry: d.Retry}
	switch d.Kind {
	case delivery.Submitted, delivery.Handed:
		out.Kind = poller.RedeliveredSent
	case delivery.Unverified:
		out.Kind = poller.RedeliveredUnverified
	case delivery.NotAttempted:
		out.Kind = poller.RedeliveredNotAttempted
	case delivery.Unproven, delivery.DeliveredNone:
		out.Kind = poller.RedeliveredUnproven
	}
	return out, nil
}
