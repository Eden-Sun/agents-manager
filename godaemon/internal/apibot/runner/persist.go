package runner

import (
	"context"
	"time"
)

const persistBudget = 10 * time.Second

func persistContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), persistBudget)
}
