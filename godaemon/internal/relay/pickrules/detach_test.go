package pickrules

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestShadowWorkBeyondTheLimitIsDroppedNotQueued(t *testing.T) {
	release := make(chan struct{})
	var ran atomic.Int32
	for range maxInflight + 3 {
		Detach(context.Background(), func(context.Context) {
			ran.Add(1)
			<-release
		})
	}
	close(release)
	Wait()
	if got := ran.Load(); got != maxInflight {
		t.Fatal(got)
	}
	Detach(context.Background(), func(context.Context) { ran.Add(1) })
	Wait()
	if got := ran.Load(); got != maxInflight+1 {
		t.Fatal("the slots are not returned", got)
	}
}
