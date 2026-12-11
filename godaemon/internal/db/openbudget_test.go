package db

import (
	"testing"
	"time"
)

func TestOpenContextHonoursTheOpenBudget(t *testing.T) {
	saved := time.Duration(openBudget.Load())
	t.Cleanup(func() { SetOpenBudget(saved) })
	SetOpenBudget(openTimeout)
	ctx, cancel := openContext()
	deadline, ok := ctx.Deadline()
	cancel()
	if !ok || time.Until(deadline) > openTimeout {
		t.Fatalf("the formal open budget keeps its %s deadline", openTimeout)
	}
	SetOpenBudget(0)
	ctx, cancel = openContext()
	defer cancel()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("a zero open budget opens without a deadline")
	}
}
