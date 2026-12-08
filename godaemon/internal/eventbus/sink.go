package eventbus

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Sink struct {
	Bus       *Bus
	BotStatus func(ctx context.Context, bot ports.BotID) error
}

var _ ports.EventSink = (*Sink)(nil)

func (s *Sink) PortMode() ports.Mode { return ports.ModeLive }

func (s *Sink) Emit(ctx context.Context, event ports.EventEnvelope) (ports.EventSeq, error) {
	if err := ctx.Err(); err != nil {
		return 0, ports.NewPortErrorCause(ports.PortUnavailable, err.Error(), err)
	}
	v, err := decodeJSON([]byte(event.PayloadJSON))
	if err != nil {
		return 0, ports.NewPortErrorCause(ports.PortInvalidInput, "event payload is not JSON: "+err.Error(), err)
	}
	if _, ok := v.(map[string]any); !ok {
		return 0, ports.NewPortError(ports.PortInvalidInput, "event payload must be a JSON object")
	}
	return s.Bus.publish(event.Kind, v), nil
}

func (s *Sink) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	if s.BotStatus == nil {
		return ports.NewPortError(ports.PortUnavailable, "bot status projection is not wired")
	}
	return s.BotStatus(ctx, bot)
}

func (s *Sink) CurrentSeq() ports.EventSeq { return s.Bus.CurrentSeq() }
