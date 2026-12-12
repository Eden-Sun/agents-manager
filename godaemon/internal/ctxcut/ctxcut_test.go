package ctxcut

import (
	"context"
	"testing"
	"time"
)

type lagging struct {
	context.Context
	deadline time.Time
}

func (c lagging) Deadline() (time.Time, bool) { return c.deadline, true }

func (c lagging) Err() error { return nil }

func TestAContextWhoseDeadlinePassedIsDoneEvenBeforeItsTimerFires(t *testing.T) {
	ctx := lagging{Context: context.Background(), deadline: time.Now().Add(-time.Millisecond)}
	if err := Err(ctx); err != context.DeadlineExceeded {
		t.Fatalf("Err = %v, want DeadlineExceeded", err)
	}
}

func TestAContextWithTimeLeftIsNotDone(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	if err := Err(ctx); err != nil {
		t.Fatalf("Err = %v, want nil", err)
	}
}

func TestACanceledContextReportsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Err(ctx); err != context.Canceled {
		t.Fatalf("Err = %v, want Canceled", err)
	}
}
