package quota

import (
	"context"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func runPeriodic(ctx context.Context, clock ports.Clock, every, firstDelay time.Duration, tick func(context.Context)) {
	delay := firstDelay
	for {
		if err := clock.Sleep(ctx, delay); err != nil {
			return
		}
		tick(ctx)
		delay = every
	}
}
