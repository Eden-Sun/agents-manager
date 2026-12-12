package quota

import (
	"context"
	"errors"
	"time"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	SupersededRetryAfter = 5 * time.Second
	SupersededRetryLimit = 3
)

func IsSuperseded(err error) bool {
	return errors.Is(err, tools.ErrSuperseded) || errors.Is(err, qm.ErrStaleFence)
}

func sleepOrDefault(sleep func(context.Context, time.Duration) error) func(context.Context, time.Duration) error {
	if sleep != nil {
		return sleep
	}
	return sleepCtx
}

func retrySuperseded[T any](ctx context.Context, sleep func(context.Context, time.Duration) error, probe func() (T, error)) (T, error) {
	for retries := 0; ; retries++ {
		v, err := probe()
		if err == nil || !IsSuperseded(err) || retries >= SupersededRetryLimit {
			return v, err
		}
		if serr := sleep(ctx, SupersededRetryAfter); serr != nil {
			return v, serr
		}
	}
}
