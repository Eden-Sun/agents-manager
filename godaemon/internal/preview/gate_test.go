package preview

import (
	"testing"
	"time"
)

func TestASlowHostScanDoesNotHoldUpOtherPreviewOperations(t *testing.T) {
	r := newRig(t)
	slow := r.runningBot("alfa")
	other := r.runningBot("bravo")
	r.start(other, StartReq{})
	r.fake.scanEntered = make(chan struct{})
	r.fake.scanRelease = make(chan struct{})
	got := make(chan error, 1)
	go func() {
		_, err := r.svc.Get(r.ctx, slow)
		got <- err
	}()
	select {
	case <-r.fake.scanEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the panel never reached the host scan")
	}
	stopped := make(chan struct{})
	go func() {
		r.svc.StopForBot(r.ctx, other)
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		close(r.fake.scanRelease)
		t.Fatal("stopping another bot's preview waited for the slow host scan")
	}
	close(r.fake.scanRelease)
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	if r.get(other)["status"] != "off" {
		t.Fatal("the other bot's preview was not stopped")
	}
}
