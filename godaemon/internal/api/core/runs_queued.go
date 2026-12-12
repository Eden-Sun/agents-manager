package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type QueuedSender interface {
	SendQueuedNow(ctx context.Context, bot ports.BotID, expectRun *ports.RunID) error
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

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/send-queued-now", Group, deps.UserOnly, ready(sendQueuedNow))
}

func sendQueuedNow(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var expect *string
	if _, ok := optionalBody(r, map[string]axumjson.Field{"expect_run_id": {Dst: &expect}}); !ok {
		deps.Proxy(w, r)
		return
	}
	if err := rt.Queued.SendQueuedNow(r.Context(), r.PathValue("id"), expect); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true})
}
