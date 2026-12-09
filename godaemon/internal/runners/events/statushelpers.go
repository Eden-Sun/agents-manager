package events

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
)

func messageName(ev herdr.Event) string {
	return messages.NormalizeEventName(ev.Event)
}

func decodeData(ev herdr.Event) map[string]any {
	var data map[string]any
	if err := json.Unmarshal(ev.Data, &data); err != nil || data == nil {
		return map[string]any{}
	}
	return data
}

func resyncPane(ctx context.Context, client Client, key PaneKey, hooks PaneHooks) {
	info, err := client.PaneGet(key.Pane)
	if err != nil {
		slog.Debug("could not re-read a pane's status after resubscribing", "pane_id", key.Pane, "error", err)
		return
	}
	if info == nil {
		return
	}
	ev, ok := agentStatusEvent(key.Pane, info)
	if !ok {
		return
	}
	hooks.Status(ctx, key.Host, key.Session, ev)
}

func (s *StatusPath) react(ctx context.Context, host, session string, run db.Run, prev, status string) {
}
