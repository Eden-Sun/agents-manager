package core

import (
	"context"
	"time"
)

const defaultSettleTimeout = 30 * time.Second

var (
	settleTimeout = defaultSettleTimeout
	settleContext = settle
)

func settle(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	settled := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		out, cancel := context.WithDeadline(settled, deadline)
		return out, cancel, nil
	}
	out, cancel := context.WithTimeout(settled, settleTimeout)
	return out, cancel, nil
}
