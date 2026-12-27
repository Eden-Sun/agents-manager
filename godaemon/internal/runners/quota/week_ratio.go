package quota

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func RunWeekRatioTicker(ctx context.Context, clock ports.Clock, every time.Duration, refresh func(context.Context) error) {
	for {
		if err := refresh(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("quota week ratio: the estimate could not be refreshed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-clock.After(every):
		}
	}
}
