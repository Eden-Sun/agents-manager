package core

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	_ Stopper      = (*stop.Service)(nil)
	_ Abandoner    = (*stop.Service)(nil)
	_ Withdrawer   = (*start.Service)(nil)
	_ QueuedSender = QueuedNow{}
)

type spyQueue struct {
	panes queue.QueuedPane
	bot   ports.BotID
	run   *ports.RunID
}

func (s *spyQueue) SendQueuedNow(_ context.Context, panes queue.QueuedPane, bot ports.BotID, run *ports.RunID) error {
	s.panes, s.bot, s.run = panes, bot, run
	return nil
}

type somePanes struct{ queue.QueuedPane }

func TestQueuedNowHandsTheQueueItsPanes(t *testing.T) {
	spy := &spyQueue{}
	panes := somePanes{}
	run := "r1"
	if err := (QueuedNow{Queue: spy, Panes: panes}).SendQueuedNow(context.Background(), "b", &run); err != nil {
		t.Fatal(err)
	}
	if spy.panes != panes || spy.bot != "b" || spy.run != &run {
		t.Fatalf("%+v", spy)
	}
}
