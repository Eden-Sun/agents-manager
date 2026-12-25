package main

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type lifecycleSendWiring struct {
	send  *sendwire.Wiring
	peers sendwire.Ext
}

func wireLifecycleSend(c *core) error {
	shared := c.lcTurn.shared()
	w, err := sendwire.Build(sendwire.Env{
		RT: &c.rt, Store: c.store, BootID: c.state.BootID(), Events: c.bus, Holds: c.holds,
		Late: shared.Late, KeepWarm: shared.KeepWarm, Config: c.rt.ConfigReader, Ext: func() sendwire.Ext { return c.lcSend.peers },
	})
	if err != nil {
		return err
	}
	c.lcSend.send = w
	c.store.OnRunUp(func(bot string) {
		if c.lcRun.start != nil {
			c.lcRun.start.ClearStartPause(bot)
		}
		w.Queue.ScheduleFlushQueued(bot)
	})
	p := c.lcRun.peers
	p.Queue = func() *queue.Service { return c.lcSend.send.Queue }
	p.Prompt = func() *prompt.Orchestrator { return c.lcSend.send.Orchestrator }
	p.Prompts = func() *prompt.Prompts { return c.lcSend.send.Prompts }
	p.Nudger = func() *prompt.Nudger { return c.lcSend.send.Nudger }
	c.bindSendPeers()
	c.bindTurnInputs()
	if err := c.bindSendRest(); err != nil {
		return err
	}
	for _, s := range w.RecoverSteps() {
		c.recover = append(c.recover, step{order: s.Order, name: s.Name, run: s.Run})
	}
	return nil
}

type sendNudge struct{ w *sendwire.Wiring }

func (n sendNudge) PokeResumeNudge(bot string) { n.w.Nudger.Poke(bot) }

type sendQueueFlush struct {
	w   *sendwire.Wiring
	ctx context.Context
}

func (q sendQueueFlush) FlushQueued(bot ports.BotID) { q.w.Queue.ScheduleFlushQueued(bot) }

func (q sendQueueFlush) DeferredLive(bot ports.BotID) { q.w.Deferred.Schedule(q.ctx, bot) }
