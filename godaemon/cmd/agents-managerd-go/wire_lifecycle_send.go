package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lateproof"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/sendwire"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type lifecycleSendWiring struct {
	send     *sendwire.Wiring
	late     *lateproof.Service
	keepWarm prompt.KeepWarm
	peers    sendwire.Ext
}

func wireLifecycleSend(c *core) error {
	w, err := sendwire.Build(sendwire.Env{
		RT: &c.rt, Store: c.store, BootID: c.state.BootID(), Events: c.bus, Holds: c.holds, Late: c.lcSend.late,
		KeepWarm: func() prompt.KeepWarm { return c.lcSend.keepWarm },
		Ext:      func() sendwire.Ext { return c.lcSend.peers },
	})
	if err != nil {
		return err
	}
	c.lcSend.send, c.lcSend.late = w, w.Late
	if c.lcSend.keepWarm == nil {
		c.lcSend.keepWarm = w.KeepWarm
	}
	c.events.in.Nudge = sendNudge{w}
	c.events.in.Queue = sendQueueFlush{w}
	for _, s := range w.RecoverSteps() {
		if s.Order == sendwire.RearmQueueOrder {
			c.recover = append(c.recover, step{order: s.Order, name: s.Name, run: s.Run})
		}
	}
	return nil
}

type sendNudge struct{ w *sendwire.Wiring }

func (n sendNudge) PokeResumeNudge(bot string) { n.w.Nudger.Poke(bot) }

type sendQueueFlush struct{ w *sendwire.Wiring }

func (q sendQueueFlush) FlushQueued(bot ports.BotID) { q.w.Queue.ScheduleFlushQueued(bot) }

func (sendQueueFlush) DeferredLive(ports.BotID) {}
