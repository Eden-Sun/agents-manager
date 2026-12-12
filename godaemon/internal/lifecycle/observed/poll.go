package observed

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type pollToken struct {
	stamp  stamp
	client Client
}

func (t *Tracker) BeginPoll(ctx context.Context, run db.Run, turn ports.TurnID) any {
	st, ok := t.Begin(ctx, run, turn).(stamp)
	if !ok {
		return nil
	}
	client, err := t.d.Host.ClientFor(ctx, run)
	if err != nil {
		return nil
	}
	return pollToken{stamp: st, client: client}
}

func (t *Tracker) ObservePoll(ctx context.Context, token any, turn ports.TurnID, kind, text string) error {
	p, ok := token.(pollToken)
	if !ok {
		return nil
	}
	return t.Observe(ctx, p.client, p.stamp, turn, kind, text)
}
