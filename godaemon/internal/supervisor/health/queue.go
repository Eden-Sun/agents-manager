package health

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

type InboxWriter func(ctx context.Context, eventKey, kind string, botID *string, payload map[string]any) error

func StoreInbox(s *db.CoreStore) InboxWriter {
	return func(ctx context.Context, eventKey, kind string, botID *string, payload map[string]any) error {
		_, _, err := supervisorinbox.PushInbox(ctx, s, eventKey, kind, nil, botID, nil, payload)
		return err
	}
}

func snapshotBotID(snapshot map[string]any) *string {
	sup, ok := snapshot["supervisor"].(map[string]any)
	if !ok {
		return nil
	}
	id, ok := sup["bot_id"].(string)
	if !ok {
		return nil
	}
	return &id
}

func QueueHealthChange(ctx context.Context, write InboxWriter, d *Debounce, snapshot map[string]any, severity, supervisorStatus string) (bool, error) {
	if !d.Observe(severity, supervisorStatus) {
		return false, nil
	}
	key, ok := d.PendingEventKey()
	if !ok {
		return false, nil
	}
	if err := write(ctx, key, "health_changed", snapshotBotID(snapshot), snapshot); err != nil {
		slog.Warn("health_changed inbox write failed; retrying next tick", "error", err, "supervisor", supervisorStatus)
		return false, err
	}
	d.Acknowledge()
	status, _ := snapshot["status"].(string)
	slog.Info("supervisor health changed", "status", status, "supervisor", supervisorStatus)
	return true, nil
}
