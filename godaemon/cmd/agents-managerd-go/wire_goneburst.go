package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/goneburst"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *core) newGoneBurst() *goneburst.Burst {
	clock := c.rt.Clock
	store := goneburst.Store{DB: c.store, Emit: func(ctx context.Context, kind string, payload map[string]any) {
		if err := c.bus.Emit(ctx, kind, payload); err != nil {
			slog.Warn("gone burst event was not published", "kind", kind, "error", err)
		}
	}}
	return goneburst.New(goneburst.Deps{
		Who: store.Who, Spans: store.Spans, Push: store.Push,
		Now: clock.Now, Age: goneburst.AgeFrom(clock.Now), CmpTS: goneburst.CmpTS,
		Spawn:   func(name string, fn func(context.Context)) { c.state.Background.Go(c.lifetime(), name, fn) },
		Sleep:   func(ctx context.Context, d time.Duration) bool { return clock.Sleep(ctx, d) == nil },
		DataDir: c.rt.RuntimeMeta.DataDir(),
	})
}

func goneBurstAfterExit(b *goneburst.Burst) func(ports.RunID, string, queue.ExitProof) {
	return func(run ports.RunID, reason string, proof queue.ExitProof) {
		b.AfterExit(run, reason, &goneburst.ExitProof{FromStopping: proof.FromStopping, At: proof.At})
	}
}
