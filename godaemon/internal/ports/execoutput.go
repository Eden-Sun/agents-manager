package ports

import "context"

type execOutputKey struct{}

func WithExecOutputLimit(ctx context.Context, limit int64) context.Context {
	return context.WithValue(ctx, execOutputKey{}, limit)
}

func ExecOutputLimit(ctx context.Context) (int64, bool) {
	n, ok := ctx.Value(execOutputKey{}).(int64)
	return n, ok && n > 0
}
