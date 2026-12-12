package runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

func TestAnOwnerStillSettlingAtShutdownFinishesBeforeTheShutdownWaitReturns(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	release := make(chan struct{})
	var joined atomic.Bool
	g.install(RunSpec{
		Task: func(context.Context) (core.TurnOutcome, error) {
			<-release
			return core.TurnCompleted(), nil
		},
		OnJoined: func(Completion) *Finalized {
			time.Sleep(50 * time.Millisecond)
			joined.Store(true)
			return nil
		},
	})
	g.shutdown()
	close(release)
	g.rt.WaitOwners()
	if !joined.Load() {
		t.Fatal("關機等待在 own 還沒把結果落帳前就回來了")
	}
}
