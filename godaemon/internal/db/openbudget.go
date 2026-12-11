package db

import (
	"context"
	"sync/atomic"
	"time"
)

var openBudget atomic.Int64

func init() { openBudget.Store(int64(openTimeout)) }

func SetOpenBudget(d time.Duration) { openBudget.Store(int64(d)) }

func openContext() (context.Context, context.CancelFunc) {
	if d := time.Duration(openBudget.Load()); d > 0 {
		return context.WithTimeout(context.Background(), d)
	}
	return context.WithCancel(context.Background())
}
