package main

import (
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lateproof"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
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
	if p := c.lcRun.peers; p != nil {
		p.Queue = func() *queue.Service { return c.lcSend.send.Queue }
		p.Prompt = func() *prompt.Orchestrator { return c.lcSend.send.Orchestrator }
		p.Prompts = func() *prompt.Prompts { return c.lcSend.send.Prompts }
		p.Nudger = func() *prompt.Nudger { return c.lcSend.send.Nudger }
	}
	if c.lcRun.stop != nil {
		c.lcSend.peers.Stop = c.lcRun.stop
	}
	if c.lcRun.start != nil {
		c.lcSend.peers.StartBot = c.lcRun.start.StartBot
	}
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

func (q sendQueueFlush) DeferredLive(bot ports.BotID) {
	if q.w.NoteGap(sendwire.GapDeferredLive) == 1 {
		slog.Warn("go-p3 送達接線：deferred live 尚未移植，閒置後不會補套延後的設定（#2545）", "bot", bot)
	}
}

func (w lifecycleSendWiring) gaps() []string {
	out := []string{sendwire.GapDeferredLive + "：Go 還沒有 deferred live（#2545）"}
	for _, name := range w.send.Missing() {
		out = append(out, "peers."+name+" 尚未接上")
	}
	return out
}
