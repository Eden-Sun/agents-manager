package recheck

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type emits struct {
	mu   sync.Mutex
	bots []string
}

func (e *emits) EmitBotStatus(_ context.Context, bot string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.bots = append(e.bots, bot)
}

func TestComposerWarningsMarkClearAndRetain(t *testing.T) {
	t.Parallel()
	w := NewComposerWarnings()
	if !w.MarkComposerWarning("r1") || w.MarkComposerWarning("r1") || !w.ComposerWarning("r1") {
		t.Fatal("mark reports only the first insert")
	}
	w.MarkComposerWarning("r2")
	w.Retain([]string{"r2", "r3"})
	if w.ComposerWarning("r1") || !w.ComposerWarning("r2") {
		t.Fatal("retain keeps only active runs")
	}
	if !w.Clear("r2") || w.Clear("r2") || w.ComposerWarning("r2") {
		t.Fatal("clear reports only an existing warning")
	}
}

func TestADeliveryClearsTheWarningOfItsRunAndEmitsOnce(t *testing.T) {
	t.Parallel()
	store, _ := testdb.ShadowStore(t, seed+flight)
	w, e := NewComposerWarnings(), &emits{}
	w.ClearAfterDelivery(context.Background(), store, e, "t1")
	if len(e.bots) != 0 {
		t.Fatal("no warning, no emit")
	}
	w.MarkComposerWarning("r")
	w.MarkComposerWarning("other")
	w.ClearAfterDelivery(context.Background(), store, e, "missing")
	w.ClearAfterDelivery(context.Background(), store, e, "t1")
	w.ClearAfterDelivery(context.Background(), store, e, "t1")
	if !slices.Equal(e.bots, []string{"b"}) || w.ComposerWarning("r") || !w.ComposerWarning("other") {
		t.Fatalf("emits %v", e.bots)
	}
}

var (
	_ interface {
		MarkComposerWarning(run ports.RunID) bool
	} = (*ComposerWarnings)(nil)
	_ interface{ ComposerWarning(runID string) bool } = (*ComposerWarnings)(nil)
)
