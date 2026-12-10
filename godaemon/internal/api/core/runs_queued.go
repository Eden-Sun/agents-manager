package core

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type queuedSendNow interface {
	SendQueuedNow(ctx context.Context, panes queue.QueuedPane, bot ports.BotID, expectRun *ports.RunID) error
}

var _ queuedSendNow = (*queue.Service)(nil)

type QueuedNow struct {
	Queue queuedSendNow
	Panes queue.QueuedPane
}

func (q QueuedNow) SendQueuedNow(ctx context.Context, bot ports.BotID, expectRun *ports.RunID) error {
	return q.Queue.SendQueuedNow(ctx, q.Panes, bot, expectRun)
}
