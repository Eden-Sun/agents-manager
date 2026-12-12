package claudeapi

import (
	"context"
	"errors"
	"testing"
	"time"
)

type lagCtx struct {
	context.Context
	deadline time.Time
}

func (c lagCtx) Deadline() (time.Time, bool) { return c.deadline, true }

func (c lagCtx) Err() error { return nil }

func TestACallCutShortAtItsDeadlineIsATimeoutNotANetworkError(t *testing.T) {
	call := lagCtx{Context: context.Background(), deadline: time.Now().Add(-time.Millisecond)}
	got := transportError(context.Background(), call, errors.New("read: connection reset"))
	if got.Kind != KindTimeout {
		t.Fatalf("kind = %v, want timeout for a call cut short by its deadline", got.Kind)
	}
}
