package claudeapi

import (
	"context"
	"time"
)

const PersistBudget = 10 * time.Second

func PersistContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), PersistBudget)
}
