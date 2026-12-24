package upstreamupdate

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestARefreshWaitsForThePeriodicTickInsteadOfRunningBesideIt(t *testing.T) {
	e := newRunnerEnv(t)
	var asked atomic.Int32
	auto := e.r.AutoKinds
	e.r.AutoKinds = func(ctx context.Context) []string {
		asked.Add(1)
		return auto(ctx)
	}
	inTick, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	installed := e.live.InstalledVersion
	e.live.InstalledVersion = func(ctx context.Context, host, kind string) (string, error) {
		once.Do(func() {
			close(inTick)
			<-release
		})
		return installed(ctx, host, kind)
	}
	e.r.Live = e.live
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		e.r.TickAndAutoInstall(context.Background())
	}()
	<-inTick
	go func() {
		defer wg.Done()
		e.r.RefreshNow(context.Background())
	}()
	time.Sleep(100 * time.Millisecond)
	got := asked.Load()
	close(release)
	wg.Wait()
	if got != 1 {
		t.Fatalf("the refresh started while the periodic tick was still running (%d passes began)", got)
	}
	if asked.Load() != 2 {
		t.Fatalf("the refresh runs after the tick: %d", asked.Load())
	}
}
