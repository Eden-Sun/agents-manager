package ports

import (
	"context"
	"time"
)

type execBudgetKey struct{}

func WithExecBudget(ctx context.Context, budget time.Duration) context.Context {
	return context.WithValue(ctx, execBudgetKey{}, budget)
}

func ExecBudget(ctx context.Context) (time.Duration, bool) {
	d, ok := ctx.Value(execBudgetKey{}).(time.Duration)
	return d, ok && d > 0
}

type execTermGraceKey struct{}

func WithExecTermGrace(ctx context.Context, grace time.Duration) context.Context {
	return context.WithValue(ctx, execTermGraceKey{}, grace)
}

func ExecTermGrace(ctx context.Context) (time.Duration, bool) {
	d, ok := ctx.Value(execTermGraceKey{}).(time.Duration)
	return d, ok && d > 0
}
