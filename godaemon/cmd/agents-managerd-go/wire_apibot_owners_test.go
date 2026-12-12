package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	apibotcore "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	apibotrt "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runtime"
)

func TestAPIBotOwnersStillSettlingAtShutdownLandBeforeShutdownReturns(t *testing.T) {
	c := shadowCore(t, nil)
	release := make(chan struct{})
	var joined atomic.Bool
	_, err := c.apibot.runtime.Install(apibotrt.RunSpec{
		Key: apibotrt.FullKey{BotID: "b", RunID: "r", TurnID: "t"},
		Task: func(context.Context) (apibotcore.TurnOutcome, error) {
			<-release
			return apibotcore.TurnCompleted(), nil
		},
		OnJoined: func(apibotrt.Completion) *apibotrt.Finalized {
			time.Sleep(200 * time.Millisecond)
			joined.Store(true)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	close(release)
	c.shutdown(nil)
	if !joined.Load() {
		t.Fatal("關機時 API bot 的 own 還沒落帳，關機就回來了")
	}
}
