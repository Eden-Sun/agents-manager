package responder

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const DaemonSender = "daemon"

type BotRecord = store.BotRecord

type BotLookup interface {
	BotByID(ctx context.Context, id string) (BotRecord, bool, error)
}

func forbidden(reason, message string) error {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{
		"error":   "forbidden",
		"reason":  reason,
		"message": message,
	}}
}
