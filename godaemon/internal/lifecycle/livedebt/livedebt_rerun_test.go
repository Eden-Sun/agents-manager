package livedebt

import (
	"context"
	"sync"
	"testing"
	"time"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type pausedStatus struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (p *pausedStatus) EmitBotStatus(context.Context, ports.BotID) {
	p.once.Do(func() {
		close(p.entered)
		<-p.release
	})
}

func TestADebtLeftWhileTheRetryWorkerFinishesIsStillRetried(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "CREATE TRIGGER fail_second BEFORE INSERT ON live_apply_debts WHEN NEW.target_rev = 'second' BEGIN SELECT RAISE(ABORT,'store down'); END;")
	st := &pausedStatus{entered: make(chan struct{}), release: make(chan struct{})}
	s, err := New(Deps{Store: e.store, Clock: &sleeps{Clock: apibotcore.NewLiveClock(), limit: 10}, Tasks: e.tasks, Status: st, Fast: true})
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.memory["r"] = debt("r", "base", "first")
	s.mu.Unlock()
	s.scheduleRetry(testCtx, "r")
	select {
	case <-st.entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the retry worker never committed the first debt")
	}
	second := debt("r", "base", "second")
	model := "second-model"
	second.RuntimeModel = &model
	if _, ok := s.PersistAndCommit(testCtx, second); ok {
		t.Fatal("the second debt's store must fail while its trigger is in place")
	}
	e.raw(t, "DROP TRIGGER fail_second")
	close(st.release)
	e.tasks.Wait()
	if s.Pending("r") {
		t.Fatal("a debt queued while the worker was finishing was left with no worker to retry it")
	}
	if got := e.text(t, "SELECT runtime_model FROM runs WHERE id='r'"); got != model {
		t.Fatalf("the newer debt must reach the run row, got %q", got)
	}
}
