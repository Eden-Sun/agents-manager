package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type SystemMessages struct {
	B    *Base
	Mode ports.Mode
}

var _ ports.SystemMessageWriter = SystemMessages{}

func (w SystemMessages) PortMode() ports.Mode { return w.Mode }

func (w SystemMessages) AppendSystemMessage(ctx context.Context, bot ports.BotID, content string) error {
	return w.AppendSystemMessageIdempotent(ctx, bot, content, nil)
}

func (w SystemMessages) AppendSystemMessageIdempotent(ctx context.Context, bot ports.BotID, content string, key *string) error {
	svc, err := use(w.B.Peers.Messages)
	if err != nil {
		return unavailable(err)
	}
	conv, err := db.EnsureConversationID(ctx, w.B.Store, bot)
	if err != nil {
		return unavailable(err)
	}
	if key != nil {
		_, err = svc.InsertIdempotent(ctx, conv, "system", content, "system", *key)
	} else {
		_, err = svc.Insert(ctx, messages.NewMessage{ConversationID: conv, Role: "system", Content: content, Source: "system"})
	}
	if err != nil {
		return unavailable(err)
	}
	return nil
}

func unavailable(err error) error {
	return ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
}
