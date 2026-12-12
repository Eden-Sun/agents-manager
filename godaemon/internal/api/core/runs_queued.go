package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type QueuedSender interface {
	SendQueuedNow(ctx context.Context, bot ports.BotID, expectRun *ports.RunID) error
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/send-queued-now", Group, deps.UserOnly, ready(sendQueuedNow))
}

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

func sendQueuedNow(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var b struct {
		_           struct{} `serde:"SendQueuedNowIn"`
		ExpectRunID *string  `json:"expect_run_id"`
	}
	if !decodeOptionalJSON(w, r, &b) {
		return
	}
	if err := rt.Queued.SendQueuedNow(r.Context(), r.PathValue("id"), b.ExpectRunID); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true})
}
